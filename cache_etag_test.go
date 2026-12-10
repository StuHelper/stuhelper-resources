package resources_test

import (
	"net/http"
	"net/http/httptest"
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
