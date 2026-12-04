package resources_test

import (
	"errors"
	"testing"
	"time"

	r "github.com/StuHelper/stuhelper-resources"
)

func TestModerationApprovalWaitsForReplacementPublication(t *testing.T) {
	h := newFixture(t)
	published := h.publish(t, h.draft(t, "earlier-version", "public"))
	replacement, err := h.s.UpdateDraft(h.ctx, uploader, published.ID, "replace", r.DraftWrite{
		Revision: published.Revision, Metadata: metadata("public"), Submit: true,
	})
	must(t, err)
	h.drain(t)
	decision := r.Decision{ID: "replacement-approval", VersionID: replacement.Proposal.ID, Revision: replacement.Revision, Action: "publish", Reason: "Reviewed."}
	if _, err := h.s.ApplyContentDecision(h.ctx, manager, decision); !errors.Is(err, r.ErrPublicationPending) {
		t.Fatalf("moderation did not wait for media delivery: %v", err)
	}
	h.files.fail = true
	for i := 0; i < h.cfg.MaxAttempts; i++ {
		ok, err := h.s.ProcessOne(h.ctx, "worker")
		if !ok || !errors.Is(err, r.ErrUnavailable) {
			t.Fatalf("expected failed media delivery, got %t, %v", ok, err)
		}
		h.clock.Add(time.Hour)
	}
	old, err := h.s.Get(h.ctx, reader, published.ID)
	must(t, err)
	if old.Current == nil || old.Current.ID != published.Current.ID || !old.DownloadAllowed {
		t.Fatal("undelivered replacement changed the downloadable version")
	}
	h.auth.set(manager.Key()+":moderation.execute", true)
	if _, err := h.s.ApplyContentDecision(h.ctx, manager, decision); !errors.Is(err, r.ErrPublicationFailed) {
		t.Fatalf("known decision did not report durable publication failure after permission changed: %v", err)
	}
	owner, err := h.s.Get(h.ctx, uploader, published.ID)
	must(t, err)
	if owner.OperationState != "failed" {
		t.Fatalf("publication failure missing from owner's resource: %+v", owner)
	}
	if _, err := h.s.RetryPending(h.ctx, manager, owner.ID, "other-retry", r.Command{Revision: owner.Revision}); !errors.Is(err, r.ErrConflict) {
		t.Fatalf("local retry reopened a publication managed by moderation: %v", err)
	}
	decision.RetryGeneration = 1
	decision.RetryActor = reader
	if _, err := h.s.ApplyContentDecision(h.ctx, manager, decision); !errors.Is(err, r.ErrDenied) {
		t.Fatalf("unauthorized retry changed publication: %v", err)
	}
	decision.RetryActor = global
	if _, err := h.s.ApplyContentDecision(h.ctx, manager, decision); !errors.Is(err, r.ErrPublicationPending) {
		t.Fatalf("authorized retry did not reopen the same delivery: %v", err)
	}
	h.files.fail = false
	h.drain(t)
	_, err = h.s.ApplyContentDecision(h.ctx, manager, decision)
	must(t, err)
	current, err := h.s.Get(h.ctx, reader, published.ID)
	must(t, err)
	if current.Current == nil || current.Current.ID != replacement.Proposal.ID || !current.DownloadAllowed || h.files.writes != 2 {
		t.Fatalf("retry did not publish the replacement exactly once: current=%+v writes=%d", current, h.files.writes)
	}
}

func TestRejectedProposalRestoresOnlyThroughItsAppeal(t *testing.T) {
	h := newFixture(t)
	current := h.publish(t, h.draft(t, "original", "public"))
	replacement, err := h.s.UpdateDraft(h.ctx, uploader, current.ID, "replace-original", r.DraftWrite{
		Revision: current.Revision, Metadata: metadata("public"), Submit: true,
	})
	must(t, err)
	h.drain(t)
	decision := r.Decision{ID: "reject-replacement", VersionID: replacement.Proposal.ID, Revision: replacement.Revision, Action: "reject", Reason: "Publication\x07 denied."}
	rejected, err := h.s.ApplyContentDecision(h.ctx, manager, decision)
	must(t, err)
	if rejected.Proposal == nil || rejected.Proposal.State != "rejected" || rejected.Proposal.DecisionReason != "Publication denied." ||
		rejected.Current == nil || rejected.Current.ID != current.Current.ID {
		t.Fatalf("proposal or active version lost at rejection: %+v", rejected)
	}
	restore := r.Decision{
		ID: "appeal-outcome", VersionID: rejected.Proposal.ID, Revision: rejected.Revision,
		Action: "restore", PreviousDecisionID: "wrong-decision", Reason: "Appeal upheld.",
	}
	if _, err := h.s.ApplyContentDecision(h.ctx, manager, restore); !errors.Is(err, r.ErrConflict) {
		t.Fatalf("unrelated appeal moved the rejected proposal: %v", err)
	}
	restore.PreviousDecisionID = decision.ID
	if _, err := h.s.ApplyContentDecision(h.ctx, manager, restore); !errors.Is(err, r.ErrPublicationPending) {
		t.Fatalf("appeal did not queue the exact rejected proposal: %v", err)
	}
	h.drain(t)
	_, err = h.s.ApplyContentDecision(h.ctx, manager, restore)
	must(t, err)
	published, err := h.s.Get(h.ctx, reader, current.ID)
	must(t, err)
	if published.Current == nil || published.Current.ID != rejected.Proposal.ID {
		t.Fatalf("appeal published a different version: %+v", published)
	}
}
