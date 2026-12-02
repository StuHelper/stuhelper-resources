package resources

import (
	"context"
	"errors"
	"slices"
)

const (
	publicationPending = "pending"
	publicationApplied = "applied"
	publicationFailed  = "failed"
)

// ApplyContentDecision accepts a trusted moderation delivery. The replay key
// belongs to the original actor and decision. Polling that recorded delivery
// does not require the actor to keep their moderation permission.
func (s *Service) ApplyContentDecision(ctx context.Context, p Principal, in Decision) (Resource, error) {
	var out Resource
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	if !validID(in.ID) || !validID(in.VersionID) || !optionalID(in.PreviousDecisionID) || in.Revision < 1 ||
		in.RetryGeneration < 0 || !text(in.Reason, 2000) ||
		!slices.Contains([]string{"publish", "reject", "hide", "restore", "delete"}, in.Action) {
		return out, ErrInput
	}
	version, err := s.version(ctx, in.VersionID)
	if err != nil {
		return out, err
	}
	record, err := s.record(ctx, version.ResourceID)
	if err != nil {
		return out, err
	}
	payload := struct {
		Decision
		PreviousID string `json:"previous_decision_id,omitempty"`
	}{in, in.PreviousDecisionID}

	replayed, err := s.precheckReplay(ctx, p, "moderation.execute", record.ID, in.ID, payload, &out)
	if err != nil {
		return out, err
	}
	if !replayed {
		out, err = s.recordContentDecision(ctx, p, record, in, payload)
		if err != nil {
			return out, err
		}
	}
	if (in.Action == "publish" || in.Action == "restore") && out.Proposal != nil &&
		out.Proposal.ID == in.VersionID && out.Proposal.State == "preparing" {
		return out, s.publicationDecisionStatus(ctx, record, in)
	}
	return out, nil
}

func (s *Service) recordContentDecision(ctx context.Context, p Principal, record Record, in Decision, payload any) (Resource, error) {
	var out Resource
	budget := mutationBudget{exemptOps: in.Action == "hide" || in.Action == "delete" || in.Action == "reject"}
	err := s.mutationWithBudget(ctx, p, "moderation.execute", record.SchoolID, in.ID, record.ID, payload, &budget, func(tx Transaction) (any, error) {
		if err := tx.Lock("resource:" + record.ID); err != nil {
			return nil, err
		}
		latest, err := tx.Record(record.ID)
		if err != nil {
			return nil, err
		}
		current, err := tx.Version(in.VersionID)
		if err != nil {
			return nil, err
		}
		if latest.Revision != in.Revision {
			return nil, ErrConflict
		}
		switch {
		case latest.ProposalID == in.VersionID && current.Version.State == "pending" && in.Action == "reject":
			if err := s.applyProposalDecision(tx, latest, &current, in, false); err != nil {
				return nil, err
			}
		case latest.ProposalID == in.VersionID && (current.Version.State == "pending" && in.Action == "publish" ||
			current.Version.State == "rejected" && in.Action == "restore" && in.PreviousDecisionID == current.DecisionID && in.PreviousDecisionID != ""):
			budget.addJob = true
			if err := s.checkBudget(tx, budget, 1); err != nil {
				return nil, err
			}
			current.Version.State = "pending"
			current.PublicationOutcome = publicationPending
			current.DecisionRetryGeneration = in.RetryGeneration
			if err := s.applyProposalDecision(tx, latest, &current, in, true); err != nil {
				return nil, err
			}
		case latest.ActiveID == in.VersionID && current.Version.State == "published":
			if err := s.applyActiveDecision(tx, &latest, in.Action); err != nil {
				return nil, err
			}
		default:
			return nil, ErrConflict
		}
		latest.Revision++
		if err := tx.SaveRecord(latest); err != nil {
			return nil, err
		}
		return ownerView(tx, latest, p)
	}, &out)
	return out, err
}

func (s *Service) applyActiveDecision(tx Transaction, latest *Record, action string) error {
	switch action {
	case "hide":
		return s.changeState(tx, latest, "blocked")
	case "delete":
		if latest.State == "blocked" && latest.ProposalID != "" && latest.ProposalID != latest.ActiveID {
			proposal, err := tx.Version(latest.ProposalID)
			if err != nil {
				return err
			}
			if err := s.supersedeProposal(tx, *latest, proposal); err != nil {
				return err
			}
			latest.ProposalID = ""
		}
		return s.changeState(tx, latest, "unlisted")
	case "restore":
		return s.changeState(tx, latest, "published")
	default:
		return ErrConflict
	}
}

func (s *Service) publicationDecisionStatus(ctx context.Context, record Record, in Decision) error {
	version, err := s.version(ctx, in.VersionID)
	if err != nil {
		return err
	}
	if version.DecisionID != in.ID {
		return ErrConflict
	}
	switch version.PublicationOutcome {
	case publicationApplied:
		return nil
	case publicationPending:
		return ErrPublicationPending
	case publicationFailed:
		if in.RetryGeneration > version.DecisionRetryGeneration {
			return s.retryPublicationDecision(ctx, record, in)
		}
		return ErrPublicationFailed
	default:
		return ErrConflict
	}
}

func (s *Service) retryPublicationDecision(ctx context.Context, record Record, in Decision) error {
	if err := s.auth(ctx, in.RetryActor, "moderation.execute", record.SchoolID); err != nil {
		return err
	}
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		if err := tx.Lock("resource:" + record.ID); err != nil {
			return err
		}
		latest, err := tx.Record(record.ID)
		if err != nil {
			return err
		}
		version, err := tx.Version(in.VersionID)
		if err != nil {
			return err
		}
		if version.DecisionID != in.ID {
			return ErrConflict
		}
		switch version.PublicationOutcome {
		case publicationApplied:
			return nil
		case publicationPending:
			return ErrPublicationPending
		case publicationFailed:
			if in.RetryGeneration <= version.DecisionRetryGeneration {
				return ErrPublicationFailed
			}
		default:
			return ErrConflict
		}
		id := publicationJobID(latest.ID, version)
		if !publicationCurrent(latest, version, id) {
			return ErrConflict
		}
		job, err := tx.Job(id)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil && job.State != "failed" {
			return ErrConflict
		}
		if err := tx.Lock("budget"); err != nil {
			return err
		}
		if err := s.checkBudget(tx, mutationBudget{exemptOps: true, addJob: true}, 1); err != nil {
			return err
		}
		if err := s.queuePublish(tx, latest.ID, version); err != nil {
			return err
		}
		version.DecisionRetryGeneration = in.RetryGeneration
		version.PublicationOutcome = publicationPending
		return tx.SaveVersion(version)
	})
	if err != nil && !errors.Is(err, ErrPublicationPending) {
		return err
	}
	// A worker may already have published between the retry and its reply.
	return s.publicationDecisionStatus(ctx, record, in)
}
