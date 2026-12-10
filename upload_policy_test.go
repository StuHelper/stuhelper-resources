package resources_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	resources "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/auditquery"
	"github.com/StuHelper/stuhelper-resources/httpapi"
)

func TestHTTPUploadPolicyChecksGlobalPermission(t *testing.T) {
	h := newFixture(t)
	handler, err := httpapi.New(h.s, authenticator{})
	must(t, err)
	handler = contractValidatingHandler(t, handler)
	for _, tc := range []struct {
		token string
		want  int
	}{{"Bearer global", http.StatusOK}, {"Bearer reader", http.StatusForbidden}, {"", http.StatusUnauthorized}} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/resources/admin/policy", nil)
		request.Header.Set("Authorization", tc.token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, request)
		if rec.Code != tc.want {
			t.Errorf("GET status = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
		}
	}
}

func TestUploadPolicyIsRevisionedAuditedAndUsedByEveryInstance(t *testing.T) {
	h := newFixture(t)
	first := h.publish(t, h.draft(t, "policy-file-one", "public"))
	second := h.publish(t, h.draft(t, "policy-file-two", "public"))
	input := resources.PackageRequest{ResourceIDs: []string{first.ID, second.ID}}
	pkg, err := h.s.CreatePackage(h.ctx, reader, "before-policy", input)
	must(t, err)
	attached := h.draft(t, "policy-attached", "public")

	must(t, h.s.BootstrapUploadPolicy(h.ctx))
	old, err := h.s.GetUploadPolicy(h.ctx, global)
	must(t, err)
	if old.Revision != 1 || old.MaxFileSize != h.cfg.MaxFileSize {
		t.Fatalf("first revision should use configured settings: %+v", old)
	}

	cfg := h.cfg
	cfg.MaxFileSize = 90
	secondInstance, err := resources.New(h.repo, resources.Dependencies{
		Authority: h.auth, Catalog: h.catalog, Files: h.files, Moderation: h.moderation,
	}, cfg)
	must(t, err)
	must(t, secondInstance.BootstrapUploadPolicy(h.ctx))
	retained, err := secondInstance.GetUploadPolicy(h.ctx, global)
	must(t, err)
	if retained.Revision != 1 || retained.MaxFileSize != old.MaxFileSize {
		t.Fatalf("restart replaced policy: %+v", retained)
	}

	next := old.UploadPolicy
	next.MaxFileSize = 40
	next.MaxPackageBytes = 50
	next.MaxPackageFiles = 1
	next.MaxPackageParts = 1
	next.PackageTTLSeconds = 60
	if _, err = h.s.SetUploadPolicy(h.ctx, manager, "school", next); !errors.Is(err, resources.ErrDenied) {
		t.Fatalf("school operator could update global policy: %v", err)
	}
	invalid := next
	invalid.AllowedTypes = []string{"image/png"}
	if _, err = h.s.SetUploadPolicy(h.ctx, global, "invalid", invalid); !errors.Is(err, resources.ErrInput) {
		t.Fatalf("policy exceeded deployment MIME types: %v", err)
	}

	type outcome struct {
		key    string
		policy resources.UploadPolicy
		err    error
	}
	outcomes := make(chan outcome, 2)
	for i, svc := range []*resources.Service{h.s, secondInstance} {
		key := []string{"concurrent-first", "concurrent-second"}[i]
		go func() {
			policy, err := svc.SetUploadPolicy(h.ctx, global, key, next)
			outcomes <- outcome{key: key, policy: policy, err: err}
		}()
	}
	winner, loser := <-outcomes, <-outcomes
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || winner.policy.Revision != 2 || !errors.Is(loser.err, resources.ErrConflict) {
		t.Fatalf("optimistic update outcomes: %+v, %+v", winner, loser)
	}
	replay, err := h.s.SetUploadPolicy(h.ctx, global, winner.key, next)
	must(t, err)
	if replay.Revision != 2 {
		t.Fatalf("unexpected idempotent result: %+v", replay)
	}

	caps, err := secondInstance.CurrentCapabilities(h.ctx)
	must(t, err)
	if caps.MaxFileSize != next.MaxFileSize || caps.MaxPackageBytes != next.MaxPackageBytes || caps.MaxPackageFiles != next.MaxPackageFiles {
		t.Fatalf("stale public capabilities: %+v", caps)
	}
	if _, err = secondInstance.CreateDraft(h.ctx, uploader, "oversize-file", resources.DraftWrite{
		Metadata: metadata("public"), MediaVersionID: attached.Proposal.File.VersionID,
	}); !errors.Is(err, resources.ErrDenied) {
		t.Fatalf("new file ignored current policy: %v", err)
	}
	if _, err = secondInstance.SetFiles(h.ctx, uploader, attached.ID, "retain-existing", resources.FileSet{
		Revision: attached.Revision, MediaVersionIDs: []string{attached.Proposal.File.VersionID},
	}); err != nil {
		t.Fatalf("retained attachment stopped working: %v", err)
	}
	if _, err = secondInstance.CreatePackage(h.ctx, reader, "new-oversize-package", resources.PackageRequest{ResourceIDs: []string{first.ID}}); !errors.Is(err, resources.ErrCapacity) {
		t.Fatalf("new package ignored active part limit: %v", err)
	}
	replayedPkg, err := secondInstance.CreatePackage(h.ctx, reader, "before-policy", input)
	must(t, err)
	if replayedPkg.ID != pkg.ID || !replayedPkg.ExpiresAt.Equal(pkg.ExpiresAt) {
		t.Fatalf("package replay changed after setting update: %+v", replayedPkg)
	}

	page, err := h.repo.ReadAudit(h.ctx, auditquery.Request{
		Scopes: []auditquery.Scope{{School: "*", Group: "*", Module: "resources"}},
		Actor:  global.Key(), Action: "resources.policy.manage.v1", Target: "upload-policy",
		Until: h.clock.Now().Add(time.Second), Limit: 10,
	})
	must(t, err)
	if len(page.Records) != 1 || page.Records[0].Reason != "" {
		t.Fatalf("policy write audit: %+v", page.Records)
	}
	var history, events int
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.upload_policy_revisions`).Scan(&history))
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.outbox_events WHERE topic='resources.policy.manage.v1' AND revision=2`).Scan(&events))
	if history != 2 || events != 1 {
		t.Fatalf("policy history=%d outbox events=%d", history, events)
	}
}
