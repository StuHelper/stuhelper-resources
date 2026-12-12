package postgres

import (
	"github.com/StuHelper/stuhelper-platform/account"
	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

func (t *transaction) CloseOwner(p r.Principal, id string) error {
	if err := t.Lock("closure-owner:" + p.Key()); err != nil {
		return err
	}
	if err := t.q.InsertClosedOwner(t.ctx, db.InsertClosedOwnerParams{
		OwnerKey:  p.Key(),
		ClosureID: id,
	}); err != nil {
		return safe(err)
	}
	saved, err := t.q.GetClosedOwnerClosureID(t.ctx, p.Key())
	if err != nil {
		return safe(err)
	}
	if saved != id {
		return r.ErrConflict
	}
	if err := t.q.CloseUploader(t.ctx, db.CloseUploaderParams{OwnerKey: p.Key(), Label: account.ClosedNickname(id)}); err != nil {
		return safe(err)
	}
	return safe(t.q.ClearOriginalAttribution(t.ctx, p.Key()))
}

func (t *transaction) OwnerClosed(p r.Principal) (bool, error) {
	if !p.Valid() {
		return false, nil
	}
	if err := t.Lock("closure-owner:" + p.Key()); err != nil {
		return false, err
	}
	closed, err := t.q.ClosedOwnerExists(t.ctx, p.Key())
	return closed, safe(err)
}

func (t *transaction) closedRecord(v r.Record) error {
	if err := t.Lock("closure-owner:" + v.Owner.Key()); err != nil {
		return err
	}
	row, err := t.q.CheckClosedOwnerAndNewRecord(t.ctx, db.CheckClosedOwnerAndNewRecordParams{
		OwnerKey: v.Owner.Key(),
		ID:       v.ID,
	})
	if err != nil {
		return safe(err)
	}
	if row.Closed && row.NewRecord {
		return r.ErrDenied
	}
	return nil
}

func (t *transaction) IsClosedOwner(p r.Principal) (bool, error) {
	closed, err := t.q.ClosedOwnerExists(t.ctx, p.Key())
	return closed, safe(err)
}

func (t *transaction) ClosedOwners(keys []string) (map[string]bool, error) {
	out := make(map[string]bool)
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := t.q.ClosedOwnersByKeys(t.ctx, keys)
	if err != nil {
		return nil, safe(err)
	}
	for _, key := range rows {
		out[key] = true
	}
	return out, nil
}
