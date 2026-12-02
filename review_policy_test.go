package resources_test

import (
	"errors"
	"strings"
	"testing"

	r "github.com/StuHelper/stuhelper-resources"
)

func TestSensitiveResourceSubmissionLeavesExistingDraftsAndReviewQueueUnchanged(t *testing.T) {
	h := newFixture(t)
	term := "政策词条"
	meta := metadata("public")
	meta.Description = "包含合成政策词条"
	withTerm := h.draft(t, "draft-with-term", "public")
	withTerm, err := h.s.UpdateDraft(h.ctx, uploader, withTerm.ID, "prepare-draft", r.DraftWrite{Revision: withTerm.Revision, Metadata: meta})
	must(t, err)
	clean := h.draft(t, "clean-draft", "public")
	h.moderation.blockedTerm = term

	calls := []struct {
		name   string
		submit func() error
	}{
		{"create", func() error {
			_, err := h.s.CreateDraft(h.ctx, uploader, "blocked-create", r.DraftWrite{MediaVersionID: clean.Proposal.File.VersionID, Metadata: meta, Submit: true})
			return err
		}},
		{"correct-and-submit", func() error {
			_, err := h.s.UpdateDraft(h.ctx, uploader, clean.ID, "blocked-correction", r.DraftWrite{Revision: clean.Revision, Metadata: meta, Submit: true})
			return err
		}},
		{"submit", func() error {
			_, err := h.s.Submit(h.ctx, uploader, withTerm.ID, "blocked-submit", r.Command{Revision: withTerm.Revision})
			return err
		}},
	}
	for _, call := range calls {
		t.Run(call.name, func(t *testing.T) {
			if err := call.submit(); err == nil || !strings.Contains(err.Error(), "resources_sensitive_content") {
				t.Fatalf("sensitive content did not stop submission: %v", err)
			}
		})
	}
	counts, err := h.s.OperationalStats(h.ctx)
	must(t, err)
	if counts.Records != 2 || counts.ActiveJobs != 0 {
		t.Fatalf("blocked submission created a record or queued review: %+v", counts)
	}
	for _, draft := range []r.Resource{withTerm, clean} {
		item, err := h.s.Get(h.ctx, uploader, draft.ID)
		must(t, err)
		if item.Revision != draft.Revision || item.Proposal.ID != draft.Proposal.ID || item.Proposal.State != "draft" {
			t.Fatalf("blocked submission changed the draft: %+v", item)
		}
	}
	h.moderation.policyErr = errors.New("policy service offline")
	if _, err := h.s.Submit(h.ctx, uploader, clean.ID, "policy-down", r.Command{Revision: clean.Revision}); !errors.Is(err, r.ErrUnavailable) {
		t.Fatalf("submission did not fail closed during a policy outage: %v", err)
	}
	h.moderation.policyErr = nil
	clean, err = h.s.Submit(h.ctx, uploader, clean.ID, "policy-available", r.Command{Revision: clean.Revision})
	must(t, err)
	if clean.Proposal.State != "pending" {
		t.Fatal("unmatched content did not enter manual review")
	}
}
