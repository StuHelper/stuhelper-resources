package postgres

import (
	"context"
	"encoding/json"

	"github.com/StuHelper/stuhelper-platform/outbox"
	m "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

var _ m.OutboxReader = (*Repository)(nil)

func (r *Repository) PendingOutbox(ctx context.Context, limit int, excludeSubjects []string) ([]m.Envelope, error) {
	if limit < 1 || limit > 100 || len(excludeSubjects) > 1000 {
		return nil, m.ErrInput
	}
	var out []m.Envelope
	err := r.Transaction(ctx, func(port m.Transaction) error {
		t := port.(*transaction)
		rows, err := t.q.PendingOutbox(t.ctx, db.PendingOutboxParams{
			Limit:   int32(limit),
			Column2: excludeSubjects,
		})
		out, err = decodeMany[m.Envelope](rows, err)
		return err
	})
	return out, err
}

func (r *Repository) ConfirmOutbox(ctx context.Context, id string) error {
	if id == "" || len(id) > 200 {
		return m.ErrInput
	}
	n, err := db.New(r.Pool).ConfirmOutbox(ctx, id)
	if err != nil {
		return safe(err)
	}
	if n == 0 {
		return m.ErrNotFound
	}
	return nil
}

func envelopeRevision(data json.RawMessage) int64 {
	var body struct {
		Revision int64 `json:"revision"`
	}
	if len(data) > 0 && json.Unmarshal(data, &body) == nil && body.Revision > 0 {
		return body.Revision
	}
	return 1
}

func (t *transaction) saveEnvelope(v m.Envelope) error {
	if v.SpecVersion != "1.0" || v.Source != "resources" || v.ID == "" || len(v.ID) > 200 || v.Subject == "" || len(v.Subject) > 200 || v.Type == "" || v.Time.IsZero() {
		return m.ErrInput
	}
	payload, err := json.Marshal(v)
	if err != nil {
		return m.ErrInput
	}
	queue := t.repo.Outbox()
	if queue == nil {
		return m.ErrUnavailable
	}
	if _, err := queue.Enqueue(t.ctx, t.tx, outbox.Event{
		Topic:       v.Type,
		AggregateID: v.Subject,
		Revision:    envelopeRevision(v.Data),
		Payload:     payload,
	}); err != nil {
		return safe(err)
	}
	return safe(t.q.NotifyOutboxChannel(t.ctx, m.OutboxChannel))
}
