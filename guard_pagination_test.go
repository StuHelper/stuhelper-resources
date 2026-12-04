package resources_test

import (
	"errors"
	"fmt"
	"testing"

	r "github.com/StuHelper/stuhelper-resources"
)

func TestGuardResourceCursorsBoundDepthAndReadScope(t *testing.T) {
	h := uiResourceFixture(t)
	if _, err := h.db.ExecContext(h.ctx, `UPDATE resources.list_cursor_key SET key=key WHERE false`); err == nil {
		t.Fatal("resources runtime role can update list cursor key")
	}
	for i := range 102 {
		id := fmt.Sprintf("guard-directory-%03d", i)
		_, err := h.s.PutDirectory(h.ctx, manager, id, id, r.DirectoryWrite{SchoolID: "school", CourseID: "course", Names: r.Names{"zh-CN": id}, Enabled: true})
		must(t, err)
	}
	first := h.publish(t, h.draft(t, "guard-first", "public"))
	h.publish(t, h.draft(t, "guard-second", "public"))
	filter := r.Filter{SchoolID: "school", CourseID: "course", Limit: 1}
	page, err := h.s.List(h.ctx, reader, filter, false, false)
	must(t, err)
	if page.NextCursor == "" || len(page.Items) != 1 || page.NextCursor == page.Items[0].ID {
		t.Fatalf("public resources page item count = %d, nonempty cursor = %v", len(page.Items), page.NextCursor != "")
	}
	filter.After = first.ID
	if _, err = h.s.List(h.ctx, reader, filter, false, false); !errors.Is(err, r.ErrInput) {
		t.Errorf("raw resource ID = %v, want invalid input", err)
	}
	filter.After = page.NextCursor
	other := reader
	other.Subject += "-different"
	if _, err = h.s.List(h.ctx, other, filter, false, false); !errors.Is(err, r.ErrInput) {
		t.Errorf("resource cursor crossed accounts: %v", err)
	}
	next := ""
	for i := range 100 {
		out, err := h.s.Directories(h.ctx, reader, "school", "course", "", 1, next)
		must(t, err)
		if len(out.Items) != 1 || out.Items[0].ID != fmt.Sprintf("guard-directory-%03d", i) || (out.NextCursor == "") != (i == 99) {
			t.Fatalf("directories page %d item count = %d, nonempty cursor = %v", i+1, len(out.Items), out.NextCursor != "")
		}
		if i == 0 {
			if _, err := h.s.Directories(h.ctx, reader, "school", "course", "", 1, "!"+out.NextCursor); !errors.Is(err, r.ErrInput) {
				t.Errorf("modified directory cursor = %v, want invalid input", err)
			}
			if _, err := h.s.Directories(h.ctx, reader, "school", "another-course", "", 1, out.NextCursor); !errors.Is(err, r.ErrInput) {
				t.Errorf("directory cursor crossed filters: %v", err)
			}
			if _, err := h.s.Directories(h.ctx, reader, "school", "course", "", 1, page.NextCursor); !errors.Is(err, r.ErrInput) {
				t.Errorf("resources cursor accepted for directories: %v", err)
			}
		}
		next = out.NextCursor
	}
}
