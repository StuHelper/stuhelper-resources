package resources_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	resources "github.com/StuHelper/stuhelper-resources"
	a "github.com/StuHelper/stuhelper-resources/auditquery"
	"github.com/StuHelper/stuhelper-resources/httpapi"
)

func TestAuditWritesPreserveObjectAndAction(t *testing.T) {
	h := newFixture(t)
	draft := h.draft(t, "audit-object", "public")
	q := a.Request{Scopes: []a.Scope{{School: "*", Group: "*", Module: "resources"}}, Target: draft.ID, Action: "resources.upload.v1", Until: h.clock.Now().Add(time.Second), Limit: 10}
	page, e := h.repo.ReadAudit(h.ctx, q)
	must(t, e)
	// The fixture creates a draft and confirms its file: both operations own the same object.
	if len(page.Records) != 2 || page.Records[0].Reason != "" || page.Records[0].Result != "success" {
		t.Fatal(page)
	}
	item := h.publish(t, draft)
	_, e = h.s.SetState(h.ctx, manager, item.ID, "audit-unlist", resources.StateChange{Revision: item.Revision, State: "unlisted"})
	must(t, e)
	q.Action = "resources.manage.v1"
	q.Until = h.clock.Now().Add(time.Second)
	page, e = h.repo.ReadAudit(h.ctx, q)
	must(t, e)
	if len(page.Records) != 1 || page.Records[0].Reason != "" || page.Records[0].Result != "success" {
		t.Fatal(page)
	}
	var exposed int
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.outbox_events WHERE payload ? 'Reason'`).Scan(&exposed))
	if exposed != 0 {
		t.Fatal("audit reason entered outbox", exposed)
	}
}

func TestHTTPAdminOperationsWithoutReasonStillAudit(t *testing.T) {
	h := newFixture(t)
	rawHandler, err := httpapi.New(h.s, authenticator{})
	must(t, err)
	handler := contractValidatingHandler(t, rawHandler)

	item := h.publish(t, h.draft(t, "admin-visibility", "public"))
	draft := h.draft(t, "admin-decision", "public")
	pending, err := h.s.Submit(h.ctx, uploader, draft.ID, "admin-decision-submit", resources.Command{Revision: draft.Revision})
	must(t, err)

	tests := []struct {
		name, target, permission string
		wantStatus               int
		body                     map[string]any
	}{
		{"state", item.ID, "manage", http.StatusOK, map[string]any{"revision": item.Revision, "state": "unlisted"}},
		{"decisions", pending.ID, "moderation.execute", http.StatusAccepted, map[string]any{
			"id": "admin-reject", "revision": pending.Revision, "version_id": pending.Proposal.ID, "action": "reject",
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			send := func(expected int) {
				t.Helper()
				payload, err := json.Marshal(tc.body)
				must(t, err)
				req := httptest.NewRequest(http.MethodPost, "/api/v1/resources/items/"+tc.target+"/"+tc.name, bytes.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer global")
				req.Header.Set("Idempotency-Key", "admin-command")
				got := httptest.NewRecorder()
				handler.ServeHTTP(got, req)
				if got.Code != expected {
					t.Fatalf("status = %d, want %d: %s", got.Code, expected, got.Body.String())
				}
			}
			tc.body["reason"] = "removed operator field"
			send(http.StatusBadRequest)
			delete(tc.body, "reason")
			send(tc.wantStatus)
			send(tc.wantStatus)
			h.auth.set(tc.permission, true)
			send(http.StatusForbidden)
			h.auth.set(tc.permission, false)

			action := "resources." + tc.permission + ".v1"
			page, err := h.repo.ReadAudit(h.ctx, a.Request{
				Scopes: []a.Scope{{School: "school", Group: "*", Module: "resources"}},
				Actor:  global.Key(), Target: tc.target, Action: action, Until: h.clock.Now().Add(time.Second), Limit: 10,
			})
			must(t, err)
			if len(page.Records) != 1 {
				t.Fatalf("audit records = %+v", page.Records)
			}
			got := page.Records[0]
			if got.Actor != global.Key() || got.Target != tc.target || got.Action != action || !got.CreatedAt.Equal(h.clock.Now()) || got.Reason != "" || got.Result != "success" {
				t.Fatalf("audit record = %+v", got)
			}
		})
	}
}
