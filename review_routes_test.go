package resources_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/httpapi"
)

func TestReviewReferenceAndSafeFilePreview(t *testing.T) {
	h := newFixture(t)
	draft := h.draft(t, "review-links", "public")
	handler, err := httpapi.New(h.s, authenticator{})
	must(t, err)
	handler = contractValidatingHandler(t, handler)
	call := func(path, account string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if account != "" {
			req.Header.Set("Authorization", "Bearer "+account)
		}
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != status {
			t.Fatalf("%s (%s): got %d, want %d, body %s", path, account, resp.Code, status, resp.Body)
		}
		return resp
	}
	path := "/api/v1/resources/review/" + draft.Proposal.ID
	call(path+"/reference", "", http.StatusUnauthorized)
	call(path+"/reference", "reader", http.StatusNotFound)
	out := call(path+"/reference", "owner", http.StatusOK)
	var reference struct {
		ResourceID string `json:"resource_id"`
	}
	must(t, json.Unmarshal(out.Body.Bytes(), &reference))
	if reference.ResourceID != draft.ID {
		t.Fatalf("expected reference to %s, got %s", draft.ID, reference.ResourceID)
	}
	beforeDownload := h.files.downloads
	call(path+"/file?preview=1", "reader", http.StatusForbidden)
	if h.files.downloads != beforeDownload {
		t.Fatal("bytes were accessed before review authorization")
	}
	file := call(path+"/file?preview=1", "global", http.StatusOK)
	if file.Header().Get("Content-Type") != "application/pdf" ||
		!strings.HasPrefix(file.Header().Get("Content-Disposition"), "inline") ||
		!strings.Contains(file.Header().Get("Content-Security-Policy"), "sandbox") ||
		file.Header().Get("X-Content-Type-Options") != "nosniff" ||
		file.Body.Len() == 0 {
		t.Fatalf("invalid preview response: %v", file.Header())
	}
	attachment := call(path+"/file", "global", http.StatusOK)
	if attachment.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(attachment.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("invalid attachment response: %v", attachment.Header())
	}

	submitted, err := h.s.Submit(h.ctx, uploader, draft.ID, "review-link", r.Command{Revision: draft.Revision})
	must(t, err)
	_, err = h.s.WithdrawProposal(h.ctx, uploader, draft.ID, "withdraw-link", r.Command{Revision: submitted.Revision})
	must(t, err)
	call(path, "reader", http.StatusForbidden)
	stale := call(path, "global", http.StatusConflict)
	if !strings.Contains(stale.Body.String(), "resource_version_superseded") {
		t.Fatalf("wrong stale-version error: %s", stale.Body)
	}
	call(path+"/file?preview=1", "global", http.StatusConflict)
	call(path+"/reference", "owner", http.StatusOK)
}
