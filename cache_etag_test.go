package resources_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/httpapi"
)

type cacheTestAuth struct{}

func (cacheTestAuth) Authenticate(req *http.Request) (r.Principal, error) {
	return r.Principal{Issuer: req.Header.Get("X-Issuer"), Subject: req.Header.Get("X-Subject")}, nil
}

func TestCacheL3AndConditionalETagSingleMarshal(t *testing.T) {
	h := newFixture(t)
	handler, err := httpapi.New(h.s, cacheTestAuth{})
	must(t, err)

	req := func(method, target, etag string) *httptest.ResponseRecorder {
		httpReq := httptest.NewRequest(method, target, nil)
		httpReq.Header.Set("X-Issuer", reader.Issuer)
		httpReq.Header.Set("X-Subject", reader.Subject)
		if etag != "" {
			httpReq.Header.Set("If-None-Match", etag)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httpReq)
		return rec
	}

	// 1. First read returns 200 OK with private, no-cache and strong ETag.
	r1 := req(http.MethodGet, "/api/v1/resources/categories?limit=25", "")
	if r1.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", r1.Code, r1.Body.String())
	}
	if cc := r1.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("Cache-Control=%q, want private, no-cache", cc)
	}
	etag1 := r1.Header().Get("ETag")
	if etag1 == "" {
		t.Fatal("missing ETag")
	}

	// 2. Second read with matching If-None-Match returns 304 Not Modified with empty body.
	r2 := req(http.MethodGet, "/api/v1/resources/categories?limit=25", etag1)
	if r2.Code != http.StatusNotModified || r2.Body.Len() != 0 {
		t.Fatalf("expected 304 empty body, got status=%d len=%d", r2.Code, r2.Body.Len())
	}

	// 3. Updating categories invalidates L3 cache immediately; old ETag yields 200 with new ETag.
	_, err = h.s.PutCategory(h.ctx, global, "notes", "cache-inval-cat", r.CategoryWrite{
		Names:   r.Names{"zh-CN": "笔记"},
		Enabled: true,
		Order:   50,
	})
	must(t, err)

	r3 := req(http.MethodGet, "/api/v1/resources/categories?limit=25", etag1)
	if r3.Code != http.StatusOK {
		t.Fatalf("expected 200 after category mutation, got %d", r3.Code)
	}
	etag3 := r3.Header().Get("ETag")
	if etag3 == "" || etag3 == etag1 {
		t.Fatalf("expected new ETag after mutation, got %q (prev %q)", etag3, etag1)
	}

	// 4. Revoked authorization must still fail live (never bypassed by L3 cache).
	h.auth.set("discover", true)
	r4 := req(http.MethodGet, "/api/v1/resources/categories?limit=25", etag3)
	h.auth.set("discover", false)
	if r4.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when discover denied, got %d", r4.Code)
	}
}

func TestResourceReadsRevalidatePublishedContentAndRejectStaleAccess(t *testing.T) {
	h := newFixture(t)
	item := h.publish(t, h.draft(t, "conditional-primary", "public"))
	handler, err := httpapi.New(h.s, authenticator{})
	must(t, err)
	get := func(path, actor, tag, variant string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/resources"+path, nil)
		if actor != "" {
			req.Header.Set("Authorization", "Bearer "+actor)
		}
		if tag != "" {
			req.Header.Set("If-None-Match", tag)
		}
		if variant != "" {
			req.Header.Set("X-StuHelper-Resource-Files", variant)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	const list = "?school_id=school"
	detail := "/items/" + item.ID
	pkg, err := h.s.CreatePackage(h.ctx, reader, "conditional-package", r.PackageRequest{ResourceIDs: []string{item.ID}})
	must(t, err)
	_, err = h.s.PutCoverage(h.ctx, global, "conditional-plan", "conditional-coverage", r.Coverage{PlanID: "conditional-plan", Rules: []r.CoverageRule{{SchoolID: "school"}}})
	must(t, err)
	paths := map[string]string{
		list:                       "reader",
		detail:                     "reader",
		"/counts?school_id=school": "reader",
		"/categories":              "reader",
		"/me/summary":              "owner",
		"/me?school_id=school":     "owner",
		"/directories?school_id=school&course_id=course":           "reader",
		"/directories?school_id=school&course_id=course&tree=true": "reader",
		"/capabilities":                             "reader",
		"/admin/policy":                             "global",
		"/admin/upload-purposes":                    "global",
		"/manage?school_id=school":                  "global",
		"/packages/" + pkg.ID:                       "reader",
		"/review/" + item.Current.ID + "/reference": "owner",
		"/me/references?ids=school,course":          "owner",
		"/coverage":                                 "global",
		"/coverage/conditional-plan":                "global",
		"/duplicates?school_id=school&course_id=course&sha256=" + item.Current.File.SHA256: "owner",
		"/me/entitlements": "reader",
	}
	tags := map[string]string{}
	for path, actor := range paths {
		first := get(path, actor, "", "")
		tag := first.Header().Get("ETag")
		if first.Code != 200 || first.Header().Get("Cache-Control") != "private, no-cache" || !strings.HasPrefix(tag, "\"") || !strings.Contains(first.Header().Get("Vary"), "X-StuHelper-Resource-Files") {
			t.Fatalf("%s: %d %v %s", path, first.Code, first.Header(), first.Body)
		}
		tags[path] = tag
		hit := get(path, actor, tag, "")
		if hit.Code != 304 || hit.Body.Len() != 0 || hit.Header().Get("ETag") != tag {
			t.Fatalf("%s: replay %d %v", path, hit.Code, hit.Header())
		}
		denied := get(path, "", tag, "")
		if denied.Code != 401 || denied.Header().Get("Cache-Control") != "no-store" || denied.Header().Get("ETag") != "" || denied.Header().Get("Content-Type") != "application/problem+json" {
			t.Fatalf("%s: rejected %d %v", path, denied.Code, denied.Header())
		}
	}
	receipt, err := h.s.CreateRequest(h.ctx, reader, item.ID, "conditional-complaint", r.Request{Kind: "complaint", Category: "copyright", Reason: "Evidence", Contact: "Contact", Evidence: []string{"Proof"}})
	must(t, err)
	for path, actor := range map[string]string{
		"/requests":                            "reader",
		"/requests/" + receipt.ID:              "reader",
		detail + "/grants":                     "global",
		"/review/" + item.Current.ID:           "global",
		"/review/" + item.Current.ID + "/file": "global",
		"/packages/" + pkg.ID + "/parts/1":     "reader",
	} {
		w := get(path, actor, "*", "")
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("ETag") != "" {
			t.Fatalf("sensitive or streamed response %s: %d %v", path, w.Code, w.Header())
		}
	}
	files := get("/capabilities", "reader", tags["/capabilities"], "1")
	if files.Code != 200 || files.Header().Get("ETag") == tags["/capabilities"] || !strings.Contains(files.Body.String(), "max_resource_files") {
		t.Fatalf("file variant %d %v %s", files.Code, files.Header(), files.Body)
	}
	h.publish(t, h.draft(t, "conditional-secondary", "public"))
	for _, path := range []string{list, "/counts?school_id=school", "/me/summary"} {
		changed := get(path, paths[path], tags[path], "")
		if changed.Code != 200 || changed.Header().Get("ETag") == "" || changed.Header().Get("ETag") == tags[path] {
			t.Fatalf("%s: changed %d %v", path, changed.Code, changed.Header())
		}
	}
	_, err = h.s.SetState(h.ctx, manager, item.ID, "conditional-block", r.StateChange{State: "blocked", Revision: item.Revision})
	must(t, err)
	for _, tag := range []string{tags[detail], "*"} {
		w := get(detail, "reader", tag, "")
		if w.Code != http.StatusNotFound || w.Header().Get("ETag") != "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("blocked resource returned %d %v", w.Code, w.Header())
		}
	}
}
