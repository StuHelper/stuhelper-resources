package resources_test

import (
	"context"
	"encoding/json"
	"errors"
	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/httpapi"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func (c *catalog) ReferenceNames(_ context.Context, ids []string) (r.References, error) {
	out := r.References{Items: []r.Reference{}, MissingIDs: []string{}}
	for _, id := range ids {
		out.Items = append(out.Items, r.Reference{ID: id, Kind: "course", Name: "Name of " + id, CanonicalID: id})
	}
	return out, nil
}
func TestOwnResourceNamesRequireUploadOwnershipAndKeepContentPrivate(t *testing.T) {
	h := newFixture(t)
	item := h.publish(t, h.draft(t, "refs", "restricted"))
	h.auth.set("discover", true)
	h.auth.set("upload", true)
	handler, e := httpapi.New(h.s, authenticator{})
	must(t, e)
	call := func(path, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", token)
		req.Header.Set("X-User-ID", "uploader")
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("%s: %d %s", path, out.Code, out.Body.String())
		}
		return out
	}
	path := "/api/v1/resources/me/references?ids=school,course"
	call(path, "", 401)
	call(path, "Bearer reader", 404)
	out := call(path, "Bearer owner", 200)
	if strings.Contains(out.Body.String(), "description") || strings.Contains(out.Body.String(), "file") {
		t.Fatal("content leaked", out.Body.String())
	}
	call("/api/v1/resources/items/"+item.ID, "Bearer reader", 403)
	call("/api/v1/resources/me/references?ids=course,unknown", "Bearer owner", 404)
	call("/api/v1/resources/me/references?ids="+strings.Repeat("course,", 100)+"course", "Bearer owner", 400)
	// A login-only complaint never grants catalog association ownership.
	_, e = h.s.CreateRequest(h.ctx, reader, item.ID, "complaint", r.Request{Kind: "complaint", Category: "copyright", Reason: "Evidence", Contact: "Contact", Evidence: []string{"Proof"}})
	must(t, e)
	call(path, "Bearer reader", 404)
}
func TestComplaintReceiptsOmitTargetBeforeAndAfterAdmissionChanges(t *testing.T) {
	h := newFixture(t)
	item := h.publish(t, h.draft(t, "titles", "restricted"))
	in := r.Request{Kind: "complaint", Category: "copyright", Reason: "Evidence", Contact: "Contact", Evidence: []string{"Proof"}}
	assertReceipt := func(got r.RequestReceipt) {
		t.Helper()
		if got.ID == "" || got.Category != "copyright" || got.ResourceTitle != "" || got.ResourceID != "" {
			t.Fatalf("complaint receipt exposes target metadata: %+v", got)
		}
	}
	admitted, err := h.s.CreateRequest(h.ctx, reader, item.ID, "with", in)
	must(t, err)
	assertReceipt(admitted)
	h.auth.set("discover", true)
	unadmitted, err := h.s.CreateRequest(h.ctx, reader, item.ID, "without", in)
	must(t, err)
	assertReceipt(unadmitted)
	retry, err := h.s.CreateRequest(h.ctx, reader, item.ID, "with", in)
	must(t, err)
	assertReceipt(retry)
	if retry.ID != admitted.ID {
		t.Fatal("retry created a different receipt", retry.ID)
	}
	h.drain(t)
	status, err := h.s.RequestStatus(h.ctx, reader, admitted.ID)
	must(t, err)
	assertReceipt(status)
	if status.TaskID == "" {
		t.Fatal("missing case receipt after delivery")
	}
	if _, err := h.s.RequestStatus(h.ctx, uploader, admitted.ID); !errors.Is(err, r.ErrNotFound) {
		t.Fatal("foreign receipt disclosed", err)
	}
	page, err := h.s.Requests(h.ctx, reader, 100, "")
	must(t, err)
	if len(page.Items) != 2 {
		t.Fatal(page)
	}
	for _, receipt := range page.Items {
		assertReceipt(receipt)
	}
	raw, err := json.Marshal(page)
	must(t, err)
	for _, key := range []string{"resource_title", "resource_id", "description", "file", "evidence", "Contact"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatal("receipt exposes content", key)
		}
	}
}

func TestAccessibleRequestReceiptsRequireOwnershipAndCurrentPermission(t *testing.T) {
	h := newFixture(t)
	item := h.publish(t, h.draft(t, "notified-receipts", "restricted"))
	complaint, err := h.s.CreateRequest(h.ctx, reader, item.ID, "private-complaint", r.Request{
		Kind: "complaint", Category: "copyright", Reason: "Example", Contact: "Example", Evidence: []string{"Example"},
	})
	must(t, err)
	withdrawal, err := h.s.CreateRequest(h.ctx, uploader, item.ID, "own-removal", r.Request{Kind: "withdrawal", Reason: "Remove this resource"})
	must(t, err)
	ids := []string{withdrawal.ID, "missing", complaint.ID, complaint.ID}
	got, err := h.s.AccessibleRequestReceipts(h.ctx, reader, ids)
	must(t, err)
	if !slices.Equal(got, []string{complaint.ID}) {
		t.Fatalf("wrong reader receipt references: %v", got)
	}
	got, err = h.s.AccessibleRequestReceipts(h.ctx, uploader, ids)
	must(t, err)
	if !slices.Equal(got, []string{withdrawal.ID}) {
		t.Fatalf("content owner received a foreign receipt: %v", got)
	}
	h.auth.set(reader.Key()+":request", true)
	got, err = h.s.AccessibleRequestReceipts(h.ctx, reader, ids)
	must(t, err)
	if len(got) != 0 {
		t.Fatal("permission withdrawal left the receipt link visible", got)
	}
}
