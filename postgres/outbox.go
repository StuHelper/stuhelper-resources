package postgres

import (
	"encoding/json"

	"github.com/StuHelper/stuhelper-platform/outbox"
	m "github.com/StuHelper/stuhelper-resources"
)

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
	return nil
}
