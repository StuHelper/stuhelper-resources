package resources_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	r "github.com/StuHelper/stuhelper-resources"
	aq "github.com/StuHelper/stuhelper-resources/accountquery"
	"github.com/StuHelper/stuhelper-resources/httpapi"
	"github.com/StuHelper/stuhelper-resources/sdk"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"
)

func (h *fixture) billing(t *testing.T, id, typ, subject string, data any) error {
	t.Helper()
	raw, e := json.Marshal(data)
	must(t, e)
	return h.s.Consume(h.ctx, r.Envelope{DataContentType: "application/json", SpecVersion: "1.0", ID: id, Source: "billing", Type: typ, Subject: subject, Time: h.clock.Now(), Data: raw})
}
func (h *fixture) purchase(t *testing.T, id, order string, rev int, refund bool) {
	t.Helper()
	typ := "billing.resource-unlock.paid.v1"
	if refund {
		typ = "billing.resource-unlock.refunded.v1"
	}
	must(t, h.billing(t, fmt.Sprintf("%s-%d", order, rev), typ, order, map[string]any{"order_id": order, "owner": reader, "resource_id": id, "revision": rev}))
}
func TestEntitlementSourcesCoverageExpiryRefundAndEligibility(t *testing.T) {
	h := newFixture(t)
	item := h.publish(t, h.draft(t, "rights", "restricted"))
	decision := func(p r.Principal, id, want string) {
		t.Helper()
		got, e := h.s.UnlockEligibility(h.ctx, p, id)
		must(t, e)
		if got.Reason != want || got.Eligible != (want == "eligible") {
			t.Fatal(got, want)
		}
	}
	download := func(ok bool) {
		t.Helper()
		_, e := h.s.Download(h.ctx, reader, item.ID, &bytes.Buffer{})
		if ok {
			must(t, e)
		} else if !errors.Is(e, r.ErrDenied) {
			t.Fatal(e)
		}
	}
	decision(reader, item.ID, "eligible")
	decision(manager, item.ID, "already_accessible")
	decision(r.Principal{}, item.ID, "unauthenticated")
	decision(reader, "absent", "not_found")
	h.auth.set(reader.Key()+":purchase", true)
	decision(reader, item.ID, "requirements_missing")
	h.auth.set(reader.Key()+":purchase", false)
	public := h.publish(t, h.draft(t, "free", "public"))
	decision(reader, public.ID, "already_accessible")
	h.auth.set(reader.Key()+":download.public", true)
	decision(reader, public.ID, "not_purchasable")
	h.auth.set(reader.Key()+":download.public", false)
	c, e := h.s.PutCoverage(h.ctx, global, "plan", "coverage", r.Coverage{PlanID: "plan", Rules: []r.CoverageRule{{SchoolID: "school", CategoryID: item.Current.Metadata.CategoryID}}})
	must(t, e)
	_, e = h.s.PutCoverage(h.ctx, reader, "plan", "unauthorized", c)
	if !errors.Is(e, r.ErrDenied) {
		t.Fatal(e)
	}
	m := r.Membership{Owner: reader, PlanID: "plan", ValidFrom: h.clock.Now(), ValidUntil: h.clock.Now().Add(time.Hour), Revision: 2}
	must(t, h.billing(t, "membership-2", "billing.membership.changed.v1", "member", m))
	download(true)
	decision(reader, item.ID, "already_accessible")
	c.Rules = []r.CoverageRule{}
	c, e = h.s.PutCoverage(h.ctx, global, "plan", "remove-coverage", c)
	must(t, e)
	download(false)
	c.Rules = []r.CoverageRule{{SchoolID: "school"}}
	_, e = h.s.PutCoverage(h.ctx, global, "plan", "restore-coverage", c)
	must(t, e)
	download(true)
	m.Revision = 1
	m.ValidUntil = h.clock.Now()
	must(t, h.billing(t, "membership-old", "billing.membership.changed.v1", "member", m))
	download(true)
	grant, e := h.s.PutGrant(h.ctx, manager, item.ID, "direct", "direct", r.GrantWrite{SubjectKey: reader.Key()})
	must(t, e)
	h.purchase(t, item.ID, "order", 1, false)
	h.purchase(t, item.ID, "order", 1, false)
	download(true)
	h.purchase(t, item.ID, "order", 2, true)
	download(true)
	_, e = h.s.PutGrant(h.ctx, manager, item.ID, "direct", "revoke", r.GrantWrite{SubjectKey: reader.Key(), Revision: grant.Revision, Revoked: true})
	must(t, e)
	download(true)
	h.clock.Add(time.Hour)
	download(false)
	// Old paid revision cannot resurrect a refunded source, even with a new event ID.
	must(t, h.billing(t, "old-paid", "billing.resource-unlock.paid.v1", "order", map[string]any{"order_id": "order", "owner": reader, "resource_id": item.ID, "revision": 1}))
	download(false)
	h.purchase(t, item.ID, "second-order", 1, false)
	download(true)
	h.auth.set(reader.Key()+":download.restricted", true)
	download(false)
	h.auth.set(reader.Key()+":download.restricted", false)
	download(true)
	rows, e := h.repo.ReadAccount(h.ctx, aq.Selection{Query: aq.Query{Value: reader.Key(), Limit: 100}, Scopes: []aq.Scope{{School: "school", Group: "*", Module: "resources"}}})
	must(t, e)
	found := false
	for _, row := range rows {
		if row.ID == "resources:unlock:second-order" && row.Current {
			found = true
		}
	}
	if !found {
		t.Fatal(rows)
	}
	var count int
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.outbox_events WHERE topic='resources.entitlement.granted.v1'`).Scan(&count))
	if count != 2 {
		t.Fatal(count)
	}
}
func TestEntitlementRejectedAtomicInboxAndValidation(t *testing.T) {
	h := newFixture(t)
	for _, state := range []string{"unlisted", "blocked"} {
		item := h.publish(t, h.draft(t, state, "restricted"))
		_, e := h.s.SetState(h.ctx, manager, item.ID, state, r.StateChange{Revision: item.Revision, State: state})
		must(t, e)
		h.purchase(t, item.ID, state, 1, false)
		d, e := h.s.UnlockEligibility(h.ctx, reader, item.ID)
		must(t, e)
		if d.Reason != "resource_unavailable" {
			t.Fatal(d)
		}
	}
	var count int
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.outbox_events WHERE topic='resources.entitlement.rejected.v1'`).Scan(&count))
	if count != 2 {
		t.Fatal(count)
	}
	item := h.publish(t, h.draft(t, "atomic", "restricted"))
	data := map[string]any{"order_id": "atomic", "owner": reader, "resource_id": item.ID, "revision": 1}
	must(t, h.admin.QueryRow(context.Background(), `SELECT current_user`).Scan(new(string)))
	// Force outbox failure through a transaction-scoped database constraint.
	_, e := h.admin.Exec(context.Background(), `ALTER TABLE resources.outbox_events ADD CONSTRAINT reject_entitlement CHECK(topic<>'resources.entitlement.granted.v1')`)
	must(t, e)
	if h.billing(t, "atomic-event", "billing.resource-unlock.paid.v1", "atomic", data) == nil {
		t.Fatal("expected rollback")
	}
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.inbox_receipts WHERE aggregate_key='billing:purchase:atomic'`).Scan(&count))
	if count != 0 {
		t.Fatal("inbox committed")
	}
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.purchases WHERE id='atomic'`).Scan(&count))
	if count != 0 {
		t.Fatal("purchase committed")
	}
	_, e = h.admin.Exec(context.Background(), `ALTER TABLE resources.outbox_events DROP CONSTRAINT reject_entitlement`)
	must(t, e)
	must(t, h.billing(t, "atomic-event", "billing.resource-unlock.paid.v1", "atomic", data))
	data["unexpected"] = "rejected"
	if !errors.Is(h.billing(t, "bad", "billing.resource-unlock.paid.v1", "atomic", data), r.ErrInput) {
		t.Fatal("unknown field accepted")
	}
}

func TestFourAccessSourceCombinations(t *testing.T) {
	h := newFixture(t)
	for mask := 0; mask < 16; mask++ {
		t.Run(fmt.Sprint(mask), func(t *testing.T) {
			item := h.publish(t, h.draft(t, fmt.Sprintf("combination-%d", mask), "restricted"))
			if mask&2 != 0 {
				_, e := h.s.PutGrant(h.ctx, manager, item.ID, fmt.Sprintf("grant-%d", mask), fmt.Sprintf("grant-key-%d", mask), r.GrantWrite{SubjectKey: reader.Key()})
				must(t, e)
			}
			if mask&4 != 0 {
				plan := fmt.Sprintf("plan-%d", mask)
				_, e := h.s.PutCoverage(h.ctx, global, plan, plan, r.Coverage{PlanID: plan, Rules: []r.CoverageRule{{SchoolID: "school"}}})
				must(t, e)
				must(t, h.billing(t, plan, "billing.membership.changed.v1", plan, r.Membership{Owner: reader, PlanID: plan, ValidFrom: h.clock.Now(), ValidUntil: h.clock.Now().Add(time.Minute), Revision: 1}))
			}
			if mask&8 != 0 {
				h.purchase(t, item.ID, fmt.Sprintf("order-%d", mask), 1, false)
			}
			s, e := r.New(h.repo, r.Dependencies{Authority: discoveryAuthority{func(ctx context.Context, p r.Principal, action, scope string) error {
				if p == reader && action == "manage" && scope == "school" && mask&1 != 0 {
					return nil
				}
				return h.auth.Check(ctx, p, action, scope)
			}}, Catalog: h.catalog, Files: h.files, Moderation: h.moderation}, h.cfg)
			must(t, e)
			_, e = s.Download(h.ctx, reader, item.ID, &bytes.Buffer{})
			if mask != 0 {
				must(t, e)
				d, e := s.UnlockEligibility(h.ctx, reader, item.ID)
				must(t, e)
				if d.Eligible {
					t.Fatal("would charge an authorized reader")
				}
			} else if !errors.Is(e, r.ErrDenied) {
				t.Fatal(e)
			}
			h.clock.Add(2 * time.Minute)
		})
	}
}

func TestConcurrentBillingDeliveryAndEventSchemas(t *testing.T) {
	h := newFixture(t)
	item := h.publish(t, h.draft(t, "concurrent-billing", "restricted"))
	payload := map[string]any{"order_id": "concurrent", "owner": reader, "resource_id": item.ID, "revision": 1}
	raw, e := json.Marshal(payload)
	must(t, e)
	event := r.Envelope{DataContentType: "application/json", SpecVersion: "1.0", ID: "concurrent-event", Source: "billing", Type: "billing.resource-unlock.paid.v1", Subject: "concurrent", Time: h.clock.Now(), Data: raw}
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Go(func() { errs <- h.s.Consume(h.ctx, event) })
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		must(t, e)
	}
	var count int
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.purchases WHERE id='concurrent'`).Scan(&count))
	if count != 1 {
		t.Fatal(count)
	}
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.outbox_events WHERE topic='resources.entitlement.granted.v1'`).Scan(&count))
	if count != 1 {
		t.Fatal(count)
	}
	events := listPendingResourcesOutbox(t, h.repo)
	events = append(events, event)
	for _, event := range events {
		if event.Type != "resources.entitlement.granted.v1" && event.Type != "billing.resource-unlock.paid.v1" {
			continue
		}
		raw, e := os.ReadFile("contracts/" + event.Type + ".schema.json")
		must(t, e)
		var doc any
		must(t, json.Unmarshal(raw, &doc))
		compiler := jsonschema.NewCompiler()
		must(t, compiler.AddResource("urn:event", doc))
		schema, e := compiler.Compile("urn:event")
		must(t, e)
		raw, e = json.Marshal(event)
		must(t, e)
		var value any
		must(t, json.Unmarshal(raw, &value))
		must(t, schema.Validate(value))
	}
}

func TestPurchaseAndDownloadConditionsAreIndependent(t *testing.T) {
	h := newFixture(t)
	item := h.publish(t, h.draft(t, "purchase-rules", "restricted"))
	for _, purchaseDenied := range []bool{false, true} {
		for _, downloadDenied := range []bool{false, true} {
			h.auth.set(reader.Key()+":purchase", purchaseDenied)
			h.auth.set(reader.Key()+":download.restricted", downloadDenied)
			d, err := h.s.UnlockEligibility(h.ctx, reader, item.ID)
			must(t, err)
			want := "eligible"
			if purchaseDenied {
				want = "requirements_missing"
			}
			if d.Reason != want || d.Eligible == purchaseDenied {
				t.Fatalf("purchase denied=%v download denied=%v: %+v", purchaseDenied, downloadDenied, d)
			}
			view, err := h.s.Get(h.ctx, reader, item.ID)
			must(t, err)
			if view.UnlockReason != want {
				t.Fatal(view)
			}
		}
	}
	h.purchase(t, item.ID, "independent", 1, false)
	// Purchase restrictions do not revoke existing rights; download restrictions pause delivery.
	for _, downloadDenied := range []bool{false, true} {
		h.auth.set(reader.Key()+":download.restricted", downloadDenied)
		_, err := h.s.Download(h.ctx, reader, item.ID, &bytes.Buffer{})
		if downloadDenied {
			if !errors.Is(err, r.ErrDenied) {
				t.Fatal(err)
			}
		} else {
			must(t, err)
		}
	}
	var n int
	must(t, h.db.QueryRow(context.Background(), "SELECT count(*) FROM resources.purchases WHERE id='independent' AND data->>'revoked'='false'").Scan(&n))
	if n != 1 {
		t.Fatal("qualification change removed purchase", n)
	}
}

func TestExistingRightsPreventPurchaseWhileDownloadEligibilityIsSuspended(t *testing.T) {
	for _, source := range []string{"grant", "membership", "purchase"} {
		t.Run(source, func(t *testing.T) {
			h := newFixture(t)
			item := h.publish(t, h.draft(t, source, "restricted"))
			now := h.clock.Now()
			switch source {
			case "grant":
				expires := now.Add(time.Hour)
				_, err := h.s.PutGrant(h.ctx, manager, item.ID, "grant", "grant", r.GrantWrite{SubjectKey: reader.Key(), ExpiresAt: &expires})
				must(t, err)
			case "membership":
				_, err := h.s.PutCoverage(h.ctx, global, "plan", "plan", r.Coverage{PlanID: "plan", Rules: []r.CoverageRule{{SchoolID: "school"}}})
				must(t, err)
				must(t, h.billing(t, "membership", "billing.membership.changed.v1", "member", r.Membership{
					Owner: reader, PlanID: "plan", ValidFrom: now, ValidUntil: now.Add(time.Hour), Revision: 1,
				}))
			case "purchase":
				h.purchase(t, item.ID, "order", 1, false)
			}

			h.auth.set(reader.Key()+":download.restricted", true)
			decision, err := h.s.UnlockEligibility(h.ctx, reader, item.ID)
			must(t, err)
			if decision.Eligible || !decision.HasAccess || decision.Reason != "already_entitled" {
				t.Fatalf("download suspension exposed another purchase: %+v", decision)
			}
			view, err := h.s.Get(h.ctx, reader, item.ID)
			must(t, err)
			if view.DownloadAllowed || view.UnlockReason != "already_entitled" || slices.Contains(view.AvailableMethods, "purchase") {
				t.Fatalf("detail advertised an unavailable action: %+v", view)
			}

			if source == "purchase" {
				h.purchase(t, item.ID, "order", 2, true)
			} else {
				h.clock.Add(time.Hour)
			}
			decision, err = h.s.UnlockEligibility(h.ctx, reader, item.ID)
			must(t, err)
			if !decision.Eligible || decision.HasAccess || decision.Reason != "eligible" {
				t.Fatalf("expired or refunded rights still blocked purchase: %+v", decision)
			}
		})
	}
}

func TestOwnEntitledResourceListRetainsUnlistedPurchasesAndHonorsRevocation(t *testing.T) {
	h := newFixture(t)
	for _, filter := range []r.Filter{{Limit: 10, State: "blocked"}, {Limit: 10, ProposalState: "draft"}, {Limit: 10, FailedOnly: true}} {
		if _, err := h.s.ListEntitled(h.ctx, reader, filter); !errors.Is(err, r.ErrInput) {
			t.Errorf("unsupported personal filter: %v", err)
		}
	}
	handler, err := httpapi.New(h.s, authenticator{})
	must(t, err)
	server := httptest.NewServer(handler)
	defer server.Close()
	client, err := sdk.NewClientWithResponses(server.URL)
	must(t, err)

	rPurchased := h.publish(t, h.draft(t, "ent-purchased", "restricted"))
	h.clock.Add(time.Minute)
	rGranted := h.publish(t, h.draft(t, "ent-granted", "restricted"))
	h.clock.Add(time.Minute)
	h.publish(t, h.draft(t, "ent-other", "restricted"))

	if _, err := h.s.ListEntitled(h.ctx, r.Principal{}, r.Filter{Limit: 10}); !errors.Is(err, r.ErrUnauthenticated) {
		t.Fatalf("expected 401, got %v", err)
	}
	emptyPage, err := h.s.ListEntitled(h.ctx, reader, r.Filter{Limit: 10})
	if err != nil || emptyPage.Total != 0 || len(emptyPage.Items) != 0 {
		t.Fatalf("expected empty entitled list, got %+v %v", emptyPage, err)
	}

	h.purchase(t, rPurchased.ID, "ent-order-1", 1, false)
	exp := h.clock.Now().Add(10 * time.Minute)
	grant, err := h.s.PutGrant(h.ctx, manager, rGranted.ID, "ent-grant-1", "ent-grant-key-1", r.GrantWrite{SubjectKey: reader.Key(), ExpiresAt: &exp})
	must(t, err)

	// Paginate via generated SDK with sort=newest.
	sortNewest := sdk.ListEntitledResourcesParamsSort("newest")
	limitOne := "1"
	resp1, err := client.ListEntitledResourcesWithResponse(h.ctx, &sdk.ListEntitledResourcesParams{Sort: &sortNewest, Limit: &limitOne}, func(_ context.Context, req *http.Request) error {
		req.Header.Set("Authorization", "Bearer reader")
		return nil
	})
	must(t, err)
	if resp1.StatusCode() != 200 || resp1.JSON200 == nil || resp1.JSON200.Total != 2 || len(resp1.JSON200.Items) != 1 || resp1.JSON200.Items[0].Id != rGranted.ID || resp1.JSON200.NextCursor == "" {
		t.Fatalf("SDK page 1: status=%d body=%s", resp1.StatusCode(), resp1.Body)
	}
	after := resp1.JSON200.NextCursor
	resp2, err := client.ListEntitledResourcesWithResponse(h.ctx, &sdk.ListEntitledResourcesParams{Sort: &sortNewest, Limit: &limitOne, After: &after}, func(_ context.Context, req *http.Request) error {
		req.Header.Set("Authorization", "Bearer reader")
		return nil
	})
	must(t, err)
	if resp2.StatusCode() != 200 || resp2.JSON200 == nil || resp2.JSON200.Total != 2 || len(resp2.JSON200.Items) != 1 || resp2.JSON200.Items[0].Id != rPurchased.ID || resp2.JSON200.NextCursor != "" {
		t.Fatalf("SDK page 2: status=%d body=%s", resp2.StatusCode(), resp2.Body)
	}

	// Ordinary unlisting retains purchased item in /me/entitlements (while hiding from public list), and excludes grant-only item.
	rPurchased, err = h.s.SetState(h.ctx, manager, rPurchased.ID, "unlist-purchased", r.StateChange{Revision: rPurchased.Revision, State: "unlisted"})
	must(t, err)
	_, err = h.s.SetState(h.ctx, manager, rGranted.ID, "unlist-granted", r.StateChange{Revision: rGranted.Revision, State: "unlisted"})
	must(t, err)

	publicPage, err := h.s.List(h.ctx, reader, r.Filter{SchoolID: "school", Limit: 10}, false, false)
	must(t, err)
	for _, item := range publicPage.Items {
		if item.ID == rPurchased.ID || item.ID == rGranted.ID {
			t.Fatalf("unlisted item leaked in public list: %s", item.ID)
		}
	}

	entitledAfterUnlist, err := h.s.ListEntitled(h.ctx, reader, r.Filter{Limit: 10})
	if err != nil || entitledAfterUnlist.Total != 1 || len(entitledAfterUnlist.Items) != 1 || entitledAfterUnlist.Items[0].ID != rPurchased.ID || !entitledAfterUnlist.Items[0].DownloadAllowed {
		t.Fatalf("unlisted purchased resource missing or not downloadable: %+v %v", entitledAfterUnlist, err)
	}

	// Pausing download.restricted keeps purchased item visible with DownloadAllowed=false; revoking discover blocks access.
	h.auth.set(reader.Key()+":download.restricted", true)
	pausedPage, err := h.s.ListEntitled(h.ctx, reader, r.Filter{Limit: 10})
	if err != nil || pausedPage.Total != 1 || len(pausedPage.Items) != 1 || pausedPage.Items[0].DownloadAllowed {
		t.Fatalf("paused download condition broke entitled list consistency: %+v %v", pausedPage, err)
	}
	h.auth.set(reader.Key()+":download.restricted", false)

	h.auth.set("discover", true)
	if _, err := h.s.ListEntitled(h.ctx, reader, r.Filter{SchoolID: "school", Limit: 10}); !errors.Is(err, r.ErrDenied) {
		t.Fatalf("expected discover denial with explicit school_id, got %v", err)
	}
	noAdmission, err := h.s.ListEntitled(h.ctx, reader, r.Filter{Limit: 10})
	if err != nil || noAdmission.Total != 0 || len(noAdmission.Items) != 0 {
		t.Fatalf("expected empty list without content admission, got %+v %v", noAdmission, err)
	}
	h.auth.set("discover", false)

	// Refunding purchase or blocking resource or expiring grant excludes items.
	_, err = h.s.SetState(h.ctx, manager, rPurchased.ID, "block-purchased", r.StateChange{Revision: rPurchased.Revision, State: "blocked"})
	must(t, err)
	afterBlock, err := h.s.ListEntitled(h.ctx, reader, r.Filter{Limit: 10})
	if err != nil || afterBlock.Total != 0 || len(afterBlock.Items) != 0 {
		t.Fatalf("blocked resource exposed in entitled list: %+v %v", afterBlock, err)
	}

	// Restore rGranted to published, verify grant expiry removes it.
	rGrantedCurr, err := h.s.Get(h.ctx, manager, rGranted.ID)
	must(t, err)
	_, err = h.s.SetState(h.ctx, manager, rGranted.ID, "republish-granted", r.StateChange{Revision: rGrantedCurr.Revision, State: "published"})
	must(t, err)
	withGrant, err := h.s.ListEntitled(h.ctx, reader, r.Filter{Limit: 10})
	if err != nil || withGrant.Total != 1 || withGrant.Items[0].ID != rGranted.ID {
		t.Fatalf("republished granted resource missing: %+v %v", withGrant, err)
	}
	h.clock.Add(15 * time.Minute)
	_ = grant
	expiredGrant, err := h.s.ListEntitled(h.ctx, reader, r.Filter{Limit: 10})
	if err != nil || expiredGrant.Total != 0 || len(expiredGrant.Items) != 0 {
		t.Fatalf("expired grant remained in entitled list: %+v %v", expiredGrant, err)
	}
}

type countedListRepository struct {
	r.Repository
	transactions int
}

func (c *countedListRepository) Transaction(ctx context.Context, read func(r.Transaction) error) error {
	c.transactions++
	return c.Repository.Transaction(ctx, read)
}
func TestListsLoadVersionsRightsAndInstructorClosuresInBatches(t *testing.T) {
	h := newFixture(t)
	for _, id := range []string{"first", "second", "third"} {
		item := h.publish(t, h.draft(t, "audit-"+id, "restricted"))
		h.purchase(t, item.ID, "order-"+id, 1, false)
	}
	_, e := h.admin.Exec(context.Background(), `UPDATE resources.versions SET data=jsonb_set(data,'{Version,verified_instructor}','true')`)
	must(t, e)
	repo := &countedListRepository{Repository: h.repo}
	svc, e := r.New(repo, r.Dependencies{Authority: h.auth, Catalog: h.catalog, Files: h.files, Moderation: h.moderation}, h.cfg)
	must(t, e)
	for _, entitled := range []bool{false, true} {
		t.Run(fmt.Sprintf("entitled=%t", entitled), func(t *testing.T) {
			repo.transactions = 0
			f := r.Filter{SchoolID: "school", Limit: 10}
			var page r.Page
			var err error
			if entitled {
				page, err = svc.ListEntitled(h.ctx, reader, f)
			} else {
				page, err = svc.List(h.ctx, reader, f, false, false)
			}
			must(t, err)
			if len(page.Items) != 3 || !page.Items[0].Current.VerifiedInstructor || !page.Items[0].DownloadAllowed {
				t.Fatal("missing instructor or purchase")
			}
			if repo.transactions > 2 {
				t.Fatalf("three records used %d transactions", repo.transactions)
			}
		})
	}
}
