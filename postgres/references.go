package postgres

import (
	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

func (t *transaction) OwnedReferences(p r.Principal, ids []string) ([]string, error) {
	rows, err := t.q.OwnedReferences(t.ctx, db.OwnedReferencesParams{
		Column1: p.Key(),
		Column2: ids,
	})
	if err != nil {
		return nil, safe(err)
	}
	if rows == nil {
		return []string{}, nil
	}
	return rows, nil
}
