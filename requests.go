package resources

import (
	"context"
	"errors"
)

// RequestStatus returns only the submitting user's receipt and safe decision text.
// Private reporter evidence remains in the moderation task and is never copied.
func (s *Service) RequestStatus(ctx context.Context, p Principal, id string) (RequestReceipt, error) {
	var rec RequestRecord
	if !validID(id) {
		return RequestReceipt{}, ErrInput
	}
	e := s.repo.Transaction(ctx, func(tx Transaction) error { var e error; rec, e = tx.Request(id); return e })
	if e != nil {
		return RequestReceipt{}, e
	}
	if rec.Reporter != p || !p.Valid() {
		return RequestReceipt{}, ErrNotFound
	}
	r, e := s.record(ctx, rec.ResourceID)
	if e != nil {
		return RequestReceipt{}, e
	}
	if e = s.auth(ctx, p, "request", r.SchoolID); e != nil {
		return RequestReceipt{}, e
	}
	out := rec.Receipt
	out.TaskID = rec.ExternalID
	if rec.ExternalID != "" {
		work, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
		defer cancel()
		status, e := s.deps.Moderation.Status(work, p, rec.ExternalID)
		if e != nil {
			return RequestReceipt{}, normalizeDepError(ctx, e)
		}
		out.State = status.State
		out.DecisionReason = status.Reason
		out.CanAppeal = status.CanAppeal
	} else {
		e = s.repo.Transaction(ctx, func(tx Transaction) error {
			job, e := tx.Job(hash([]string{"request", rec.ResourceID, "", rec.Receipt.ID, ""}))
			if e != nil {
				return e
			}
			if job.State == "failed" {
				out.State = "failed"
			}
			return nil
		})
		if e != nil {
			return RequestReceipt{}, e
		}
	}
	return out, nil
}

func (s *Service) RetryRequest(ctx context.Context, p Principal, id, key string) (RequestReceipt, error) {
	var out RequestReceipt
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	if !validID(id) || !validID(key) {
		return out, ErrInput
	}
	var rec RequestRecord
	e := s.repo.Transaction(ctx, func(tx Transaction) error { var e error; rec, e = tx.Request(id); return e })
	if e != nil {
		return out, e
	}
	if rec.Reporter != p {
		return out, ErrNotFound
	}
	r, e := s.record(ctx, rec.ResourceID)
	if e != nil {
		return out, e
	}
	e = s.mutationWithBudget(ctx, p, "request", r.SchoolID, key, id, struct{}{}, &mutationBudget{addJob: true}, func(tx Transaction) (any, error) {
		jobID := hash([]string{"request", rec.ResourceID, "", id, ""})
		if e := tx.Lock("job:" + jobID); e != nil {
			return nil, e
		}
		job, e := tx.Job(jobID)
		if e != nil {
			return nil, e
		}
		if job.State != "failed" {
			return nil, ErrConflict
		}
		job.State = "pending"
		job.Attempts = 0
		job.ErrorCode = ""
		job.AvailableAt = s.now()
		job.Generation++
		if e = tx.SaveJob(job); e != nil {
			return nil, e
		}
		return rec.Receipt, nil
	}, &out)
	return out, e
}

// Requests is a bounded owner-only receipt listing. Detail refresh performs the
// current moderation lookup without issuing one external call per list row.
func (s *Service) Requests(ctx context.Context, p Principal, n int, after string) (RequestPage, error) {
	out := RequestPage{Items: []RequestReceipt{}}
	if n < 1 || n > 100 || !optionalID(after) {
		return out, ErrInput
	}
	if e := s.auth(ctx, p, "request", ""); e != nil {
		return out, e
	}
	e := s.repo.Transaction(ctx, func(tx Transaction) error {
		rows, e := tx.Requests(p, n, after)
		if e != nil {
			return e
		}
		for _, row := range rows {
			if row.Reporter != p {
				return ErrUnavailable
			}
			receipt := row.Receipt
			receipt.Kind = row.Request.Kind
			receipt.TaskID = row.ExternalID
			out.Items = append(out.Items, receipt)
		}
		if len(rows) == n {
			out.NextCursor = rows[len(rows)-1].Receipt.ID
		}
		return nil
	})
	return out, e
}

// AccessibleRequestReceipts projects the caller's currently readable receipt
// IDs without loading the request body, moderator decision or its target.
func (s *Service) AccessibleRequestReceipts(ctx context.Context, p Principal, ids []string) ([]string, error) {
	if !p.Valid() {
		return nil, ErrUnauthenticated
	}
	if len(ids) > 100 {
		return nil, ErrInput
	}
	for _, id := range ids {
		if !validID(id) {
			return nil, ErrInput
		}
	}
	out := make([]string, 0, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var scopes map[string]string
	if err := s.repo.Transaction(ctx, func(tx Transaction) error {
		var err error
		scopes, err = tx.RequestScopes(p, ids)
		return err
	}); err != nil {
		return nil, err
	}
	s = s.withRequestAuthority()
	for _, id := range ids {
		school, ok := scopes[id]
		delete(scopes, id)
		if !ok {
			continue
		}
		switch err := s.auth(ctx, p, "request", school); {
		case err == nil:
			out = append(out, id)
		case denied(err), errors.Is(err, ErrNotFound):
			// Foreign and withdrawn permission both omit the reference.
		default:
			return nil, err
		}
	}
	return out, nil
}
