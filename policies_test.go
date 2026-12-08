package resources_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/StuHelper/stuhelper-platform/policy"
	resources "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/httpapi"
)

type stubResourcesPolicyRepo struct {
	policy.Repository
	values map[policy.Target]json.RawMessage
	err    error
}

func (r *stubResourcesPolicyRepo) Effective(_ context.Context, target policy.Target) (policy.Persisted, error) {
	if r.err != nil {
		return policy.Persisted{}, r.err
	}
	if v, ok := r.values[target]; ok {
		return policy.Persisted{Target: target, Revision: policy.Revision{Revision: 1, Value: v}}, nil
	}
	return policy.Persisted{}, policy.ErrNotFound
}

func TestResourcesPolicyDescriptorsAndDynamicLimits(t *testing.T) {
	reg := policy.NewRegistry()
	descs := resources.PolicyDescriptors()
	if len(descs) != 3 {
		t.Fatalf("expected 3 resource policy descriptors, got %d", len(descs))
	}
	for _, d := range descs {
		if err := reg.Register(d); err != nil {
			t.Fatalf("register %s: %v", d.Key, err)
		}
	}
	repo := &stubResourcesPolicyRepo{values: map[policy.Target]json.RawMessage{
		{Key: resources.PolicyBundleMaxFiles}: json.RawMessage(`25`),
		{Key: resources.PolicyBundleMaxBytes}: json.RawMessage(`52428800`), // 50 MiB
	}}
	store := policy.NewStore(reg, repo, time.Minute)
	h := newFixture(t)
	cfg := h.cfg
	cfg.MaxFileSize = 10 << 20
	cfg.MaxPackageFiles = 10
	cfg.MaxPackageBytes = 20 << 20
	cfg.UploadPolicyLimits.MaxFileSize = 10 << 20
	cfg.UploadPolicyLimits.MaxPackageFiles = 100
	cfg.UploadPolicyLimits.MaxPackageBytes = 100 << 20
	svc, err := resources.New(h.repo, resources.Dependencies{
		Authority: h.auth, Catalog: h.catalog, Files: h.files, Moderation: h.moderation, Policies: store,
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Unified policy is authoritative over legacy UploadPolicy when raised within deployment ceilings.
	caps, err := svc.CurrentCapabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if caps.MaxPackageFiles != 25 || caps.MaxPackageBytes != 52428800 {
		t.Fatalf("expected dynamic bundle limits 25 / 50MiB, got %d / %d", caps.MaxPackageFiles, caps.MaxPackageBytes)
	}

	// Raising max_tags_per_item to 50 allows 21 tags at the HTTP boundary.
	repo.values[policy.Target{Key: resources.PolicyMaxTagsPerItem}] = json.RawMessage(`50`)
	store.Invalidate("")
	author := uploader
	auth := &toggleResourceAuth{principal: author}
	handler, err := httpapi.New(svc, auth)
	if err != nil {
		t.Fatal(err)
	}
	tags21 := make([]string, 21)
	for i := range tags21 {
		tags21[i] = fmt.Sprintf("tag-%02d", i+1)
	}
	draftMeta := metadata("public")
	draftMeta.Tags = tags21
	rawDraft, err := json.Marshal(resources.DraftWrite{Metadata: draftMeta})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/resources", bytes.NewReader(rawDraft))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "create-21-tags-http")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST 21 tags HTTP status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created resources.Resource
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	// Attach a file to the draft, then lower max_tags_per_item to 2 and verify both Submit and SetFiles(Submit:true) reject it.
	addFile := func(verID, name string) string {
		f := resources.File{VersionID: verID, Filename: name, ContentType: "application/pdf", Size: 60, SHA256: strings.Repeat("b", 64)}
		h.files.mu.Lock()
		h.files.items[verID] = resources.FileEvidence{File: f, Owner: author, Module: "resources", SchoolID: "school", State: "awaiting_approval", Access: "public"}
		h.files.mu.Unlock()
		return verID
	}
	fileVer := addFile("file-tags-1", "notes.pdf")
	attached, err := svc.SetFiles(t.Context(), author, created.ID, "attach-21-tags", resources.FileSet{
		Revision: created.Revision, MediaVersionIDs: []string{fileVer},
	})
	if err != nil {
		t.Fatalf("SetFiles draft: %v", err)
	}
	repo.values[policy.Target{Key: resources.PolicyMaxTagsPerItem}] = json.RawMessage(`2`)
	store.Invalidate("")
	if _, err := svc.Submit(t.Context(), author, created.ID, "submit-over-limit", resources.Command{Revision: attached.Revision}); !errors.Is(err, resources.ErrInput) {
		t.Fatalf("Submit over lowered tag limit = %v, want ErrInput", err)
	}
	fileVer2 := addFile("file-tags-2", "notes2.pdf")
	if _, err := svc.SetFiles(t.Context(), author, created.ID, "replace-submit-over-limit", resources.FileSet{
		Revision: attached.Revision, MediaVersionIDs: []string{fileVer2}, Submit: true,
	}); !errors.Is(err, resources.ErrInput) {
		t.Fatalf("SetFiles(Submit:true) over lowered tag limit = %v, want ErrInput", err)
	}

	// Owner draft detail view must stay strictly no-store with no ETag.
	ownerGet := httptest.NewRequest(http.MethodGet, "/api/v1/resources/items/"+created.ID, nil)
	ownerRec := httptest.NewRecorder()
	handler.ServeHTTP(ownerRec, ownerGet)
	if ownerRec.Code != http.StatusOK || ownerRec.Header().Get("Cache-Control") != "no-store" || ownerRec.Header().Get("ETag") != "" {
		t.Fatalf("owner draft detail cached: code=%d header=%v", ownerRec.Code, ownerRec.Header())
	}

	// Publish two resources and create an unpublished author revision on the first to verify list no-store and explicit package precheck.
	repo.values[policy.Target{Key: resources.PolicyMaxTagsPerItem}] = json.RawMessage(`20`)
	repo.values[policy.Target{Key: resources.PolicyBundleMaxFiles}] = json.RawMessage(`2`)
	store.Invalidate("")
	cfgPkg := h.cfg
	cfgPkg.MaxFileSize = 10 << 20
	cfgPkg.MaxPackageFiles = 1
	cfgPkg.MaxPackageParts = 1
	cfgPkg.MaxPackageBytes = 20 << 20
	cfgPkg.UploadPolicyLimits.MaxFileSize = 10 << 20
	cfgPkg.UploadPolicyLimits.MaxPackageFiles = 10
	cfgPkg.UploadPolicyLimits.MaxPackageParts = 1
	cfgPkg.UploadPolicyLimits.MaxPackageBytes = 100 << 20
	pkgSvc, err := resources.New(h.repo, resources.Dependencies{
		Authority: h.auth, Catalog: h.catalog, Files: h.files, Moderation: h.moderation, Policies: store,
	}, cfgPkg)
	if err != nil {
		t.Fatal(err)
	}
	r1 := h.publish(t, h.draft(t, "pkg-r1", "public"))
	r2 := h.publish(t, h.draft(t, "pkg-r2", "public"))
	// Explicit 2-resource package must succeed under unified bundle_max_files=2 even when legacy MaxPackageFiles=1, MaxPackageParts=1.
	if _, err := pkgSvc.CreatePackage(t.Context(), resources.Principal{Issuer: "urn:test", Subject: "reader-pkg"}, "pkg-2-ids", resources.PackageRequest{
		ResourceIDs: []string{r1.ID, r2.ID},
	}); err != nil {
		t.Fatalf("CreatePackage(2 explicit IDs) with unified limit=2 failed: %v", err)
	}
	// Create an unpublished author proposal on published r1; author list view containing that proposal must stay no-store with no ETag.
	if _, err := pkgSvc.UpdateDraft(t.Context(), uploader, r1.ID, "proposal-r1", resources.DraftWrite{
		Revision: r1.Revision,
		Metadata: metadata("public"),
	}); err != nil {
		t.Fatalf("UpdateDraft proposal: %v", err)
	}
	pkgHandler, err := httpapi.New(pkgSvc, &toggleResourceAuth{principal: uploader})
	if err != nil {
		t.Fatal(err)
	}
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/resources?school_id=school", nil)
	listRec := httptest.NewRecorder()
	pkgHandler.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || listRec.Header().Get("Cache-Control") != "no-store" || listRec.Header().Get("ETag") != "" {
		t.Fatalf("list with author proposal must be no-store without ETag: code=%d header=%v", listRec.Code, listRec.Header())
	}

	// Store outage fails closed.
	repo.err = errors.New("db down")
	store.Invalidate("")
	if _, err := svc.CurrentCapabilities(t.Context()); !errors.Is(err, resources.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable on policy outage, got %v", err)
	}
}

type toggleResourceAuth struct {
	principal resources.Principal
	denied    bool
}

func (a *toggleResourceAuth) Authenticate(*http.Request) (resources.Principal, error) {
	if a.denied {
		return resources.Principal{}, resources.ErrUnauthenticated
	}
	return a.principal, nil
}

func TestResourcesConditionalETagChecksLiveAuthFirst(t *testing.T) {
	h := newFixture(t)
	auth := &toggleResourceAuth{principal: resources.Principal{Issuer: "urn:test", Subject: "student-etag"}}
	handler, err := httpapi.New(h.s, auth)
	if err != nil {
		t.Fatal(err)
	}

	get := func(inm string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/resources/categories", nil)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	first := get("")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || tag == "" || first.Header().Get("Cache-Control") != "private, no-cache" || first.Header().Get("Vary") == "" {
		t.Fatalf("first read: code=%d header=%v body=%s", first.Code, first.Header(), first.Body.String())
	}
	second := get(tag)
	if second.Code != http.StatusNotModified || second.Body.Len() != 0 || second.Header().Get("ETag") != tag {
		t.Fatalf("conditional 304: code=%d header=%v body=%s", second.Code, second.Header(), second.Body.String())
	}

	// Revoking authentication must return 401 no-store with no ETag even with matching ETag or '*'.
	auth.denied = true
	for _, inm := range []string{tag, "*"} {
		denied := get(inm)
		if denied.Code != http.StatusUnauthorized || denied.Header().Get("Cache-Control") != "no-store" || denied.Header().Get("ETag") != "" {
			t.Fatalf("revoked read (%s): code=%d header=%v", inm, denied.Code, denied.Header())
		}
	}
}
