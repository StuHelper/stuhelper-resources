package resources_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	r "github.com/StuHelper/stuhelper-resources"
)

func TestUploadPurposeMappingIsScopedRevisionedAndAudited(t *testing.T) {
	h := newFixture(t)
	legacy := r.UploadProfile{SchoolID: "school", Access: "restricted", Purpose: "original"}
	alternate := r.UploadProfile{SchoolID: "school", Access: "restricted", Purpose: "alternate"}
	public := r.UploadProfile{SchoolID: "school", Access: "public", Purpose: "public"}
	foreign := r.UploadProfile{SchoolID: "foreign", Access: "restricted", Purpose: "foreign"}
	cfg := h.cfg
	cfg.UploadProfiles = []r.UploadProfile{public, legacy, foreign}
	cfg.UploadPurposeAlternates = []r.UploadProfile{alternate}
	deps := r.Dependencies{Authority: h.auth, Catalog: h.catalog, Files: h.files, Moderation: h.moderation}
	first, err := r.New(h.repo, deps, cfg)
	must(t, err)
	second, err := r.New(h.repo, deps, cfg)
	must(t, err)
	list, err := first.ListUploadPurposes(h.ctx, manager)
	must(t, err)
	if len(list.Items) != 2 || len(list.Items[0].Candidates) != 1 ||
		!slices.Equal(list.Items[1].Candidates, []string{"original", "alternate"}) {
		t.Fatalf("authorized candidates = %+v", list)
	}
	for _, target := range []string{"foreign", "public", "unknown"} {
		if _, err = first.SetUploadPurpose(h.ctx, manager, "school", "restricted", "invalid", r.UploadPurposeUpdate{Purpose: target}); !errors.Is(err, r.ErrInput) {
			t.Fatalf("invalid candidate %s returned %v", target, err)
		}
	}
	if _, err = first.SetUploadPurpose(h.ctx, manager, "foreign", "restricted", "cross-school", r.UploadPurposeUpdate{Purpose: foreign.Purpose}); !errors.Is(err, r.ErrDenied) {
		t.Fatalf("cross-school change returned %v", err)
	}
	change := r.UploadPurposeUpdate{Purpose: alternate.Purpose}
	out, err := first.SetUploadPurpose(h.ctx, manager, "school", "restricted", "first-key", change)
	must(t, err)
	replay, err := second.SetUploadPurpose(h.ctx, manager, "school", "restricted", "first-key", change)
	must(t, err)
	if out.Revision != 1 || out.Purpose != alternate.Purpose || out.Revision != replay.Revision || out.Purpose != replay.Purpose {
		t.Fatalf("write and replay differ: %+v %+v", out, replay)
	}
	if _, err = second.SetUploadPurpose(h.ctx, manager, "school", "restricted", "stale", change); !errors.Is(err, r.ErrConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	if _, err = second.SetUploadPurpose(h.ctx, manager, "school", "restricted", "first-key", r.UploadPurposeUpdate{Purpose: legacy.Purpose}); !errors.Is(err, r.ErrConflict) {
		t.Fatalf("changed replay: %v", err)
	}
	profiles, err := second.CurrentCapabilities(h.ctx)
	must(t, err)
	if profiles.UploadProfiles[1] != alternate {
		t.Fatalf("public upload choice still points to the old purpose: %+v", profiles.UploadProfiles)
	}
	if err := second.CheckUploadPurpose(h.ctx, legacy); !errors.Is(err, r.ErrDenied) {
		t.Fatalf("previous purpose still permits fresh admission: %v", err)
	}
	must(t, second.CheckUploadPurpose(h.ctx, alternate))
	var audits, events int
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.audit WHERE audit_action='resources.upload-purpose.manage.v1'`).Scan(&audits))
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.outbox_events WHERE topic='resources.upload-purpose.manage.v1' AND revision=1`).Scan(&events))
	if audits != 1 || events != 1 {
		t.Fatalf("expected one audited publication, got %d audit rows and %d events", audits, events)
	}
	h.auth.set("upload-purpose.manage", true)
	if _, err = second.SetUploadPurpose(h.ctx, manager, "school", "restricted", "first-key", change); !errors.Is(err, r.ErrDenied) {
		t.Fatalf("revoked operator could read a replay: %v", err)
	}
}
