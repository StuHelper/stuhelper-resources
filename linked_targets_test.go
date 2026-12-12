package resources_test

import (
	"testing"

	r "github.com/StuHelper/stuhelper-resources"
)

func TestVisibleLinkedTargetsBatchesAndRechecksEntitlements(t *testing.T) {
	h := newFixture(t)
	repo := &countingRepository{Repository: h.repo}
	var err error
	h.s, err = r.New(repo, r.Dependencies{Authority: h.auth, Catalog: h.catalog, Files: h.files, Moderation: h.moderation}, h.cfg)
	must(t, err)
	a := h.publish(t, h.draft(t, "public-a", "public")).ID
	b := h.publish(t, h.draft(t, "public-b", "public")).ID
	c := h.publish(t, h.draft(t, "restricted", "restricted")).ID
	ids := []string{a, b, c, a, "missing"}
	check := func(school string, want ...string) {
		t.Helper()
		repo.txs.Store(0)
		got, err := h.s.VisibleLinkedTargets(h.ctx, reader, school, ids)
		must(t, err)
		if len(got) != len(want) || repo.txs.Load() != 1 {
			t.Fatalf("visible=%v want=%v txs=%d", got, want, repo.txs.Load())
		}
		for _, id := range want {
			if !got[id] {
				t.Fatalf("missing %q", id)
			}
		}
	}
	check("school", a, b)
	check("other")
	h.purchase(t, c, "linked-order", 1, false)
	check("school", a, b, c)
	h.auth.set("discover", true)
	check("school")
}
