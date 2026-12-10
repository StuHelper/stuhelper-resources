package postgres

import (
	"encoding/json"
	"time"

	m "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

var _ m.BatchReadTransaction = (*transaction)(nil)

func (t *transaction) RecordsByIDs(ids []string) (map[string]m.Record, error) {
	out := make(map[string]m.Record, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rawRows, err := t.q.RecordsByIDs(t.ctx, ids)
	rows, err := decodeMany[m.Record](rawRows, err)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = row
	}
	return out, nil
}

func (t *transaction) VersionsByIDs(ids []string) (map[string]m.VersionRecord, error) {
	out := make(map[string]m.VersionRecord, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rawRows, err := t.q.VersionsByIDs(t.ctx, ids)
	rows, err := decodeMany[m.VersionRecord](rawRows, err)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.Version.ID] = row
	}
	return out, nil
}

func (t *transaction) AccessFactsBatch(owner string, now time.Time, items []m.AccessFactTarget) (map[string]m.AccessFacts, error) {
	out := make(map[string]m.AccessFacts, len(items))
	if len(items) == 0 || owner == "" {
		return out, nil
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return nil, m.ErrInput
	}
	rows, err := t.q.AccessFactsBatch(t.ctx, db.AccessFactsBatchParams{
		Column1: owner,
		Column2: pgTime(now),
		Column3: encoded,
	})
	if err != nil {
		return nil, safe(err)
	}
	for _, row := range rows {
		facts := m.AccessFacts{
			Purchased: row.Purchased,
			Member:    row.Member,
		}
		if len(row.GrantData) > 0 && string(row.GrantData) != "null" {
			var gr m.GrantRecord
			if json.Unmarshal(row.GrantData, &gr) != nil {
				return nil, m.ErrUnavailable
			}
			facts.Granted = !gr.Grant.Revoked && (gr.Grant.ExpiresAt == nil || now.Before(*gr.Grant.ExpiresAt))
		}
		out[row.ResourceID] = facts
	}
	return out, nil
}
