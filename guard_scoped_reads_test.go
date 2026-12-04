package resources_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/httpapi"
)

func TestGuardMixedResourceRoutesRetainProviderAdmission(t *testing.T) {
	h := newFixture(t)
	draft := h.draft(t, "guard-owner-draft", "public")
	published := h.publish(t, h.draft(t, "guard-scoped-publication", "public"))
	_, err := h.s.PutDirectory(h.ctx, global, "guard-directory", "guard-directory", r.DirectoryWrite{
		SchoolID: "school", CourseID: "course", Names: r.Names{"zh-CN": "资料目录"}, Enabled: true,
	})
	must(t, err)
	managerPackage, err := h.s.CreatePackage(h.ctx, global, "guard-manager-package", r.PackageRequest{ResourceIDs: []string{published.ID}})
	must(t, err)
	readerPackage, err := h.s.CreatePackage(h.ctx, reader, "guard-reader-package", r.PackageRequest{ResourceIDs: []string{published.ID}})
	must(t, err)

	// Simulate current school admission being absent. Previously authorized
	// package recipients must pass their rights check again before delivery.
	h.auth.set("discover", true)
	handler, err := httpapi.New(h.s, authenticator{})
	must(t, err)
	for _, tc := range []struct {
		name, path, principal string
		want                  int
	}{
		{"owner draft", "/items/" + draft.ID, "owner", http.StatusOK},
		{"manager draft", "/items/" + draft.ID, "global", http.StatusOK},
		{"community detail", "/items/" + published.ID, "reader", http.StatusForbidden},
		{"manager directory", "/directories?school_id=school&course_id=course", "global", http.StatusOK},
		{"community directory", "/directories?school_id=school&course_id=course", "reader", http.StatusForbidden},
		{"manager preview", "/items/" + published.ID + "/preview", "global", http.StatusOK},
		{"community preview", "/items/" + published.ID + "/preview", "reader", http.StatusForbidden},
		{"manager download", "/items/" + published.ID + "/download", "global", http.StatusOK},
		{"community download", "/items/" + published.ID + "/download", "reader", http.StatusForbidden},
		{"manager manifest", "/packages/" + managerPackage.ID, "global", http.StatusOK},
		{"owner package scope", "/packages/" + managerPackage.ID, "reader", http.StatusNotFound},
		{"owner manifest recheck", "/packages/" + readerPackage.ID, "reader", http.StatusForbidden},
		{"manager package bytes", "/packages/" + managerPackage.ID + "/parts/1", "global", http.StatusOK},
		{"owner package bytes recheck", "/packages/" + readerPackage.ID + "/parts/1", "reader", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/resources"+tc.path, nil)
			req.Header.Set("Authorization", "Bearer "+tc.principal)
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, req)
			if out.Code != tc.want {
				t.Fatalf("status = %d, want %d", out.Code, tc.want)
			}
		})
	}
}
