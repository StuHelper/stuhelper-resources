package resources_test

import (
	"errors"
	"slices"
	"testing"

	r "github.com/StuHelper/stuhelper-resources"
)

func TestVisibleResourceIDsFollowCurrentDiscoveryAndSchool(t *testing.T) {
	h := newFixture(t)
	draft := h.draft(t, "favorite-draft", "public")
	item := h.publish(t, h.draft(t, "favorite-visible", "public"))
	ids := []string{draft.ID, item.ID, "unknown"}
	assertVisible := func(who r.Principal, school string, want ...string) {
		t.Helper()
		got, err := h.s.VisibleResourceIDs(h.ctx, who, school, ids)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("visible IDs: got %v, want %v, error %v", got, want, err)
		}
	}
	assertVisible(reader, "school", item.ID)
	assertVisible(reader, "other-school")
	h.auth.set(reader.Key()+":discover", true)
	assertVisible(reader, "school")
	h.auth.set(reader.Key()+":discover", false)

	_, err := h.s.SetState(h.ctx, manager, item.ID, "unlist-favorite", r.StateChange{
		Revision: item.Revision, State: "unlisted", Reason: "Review requested",
	})
	must(t, err)
	assertVisible(reader, "school")
	assertVisible(uploader, "school")

	if _, err := h.s.VisibleResourceIDs(h.ctx, r.Principal{}, "school", ids); !errors.Is(err, r.ErrUnauthenticated) {
		t.Fatal(err)
	}
	if _, err := h.s.VisibleResourceIDs(h.ctx, reader, "school", make([]string, 101)); !errors.Is(err, r.ErrInput) {
		t.Fatal(err)
	}
}
