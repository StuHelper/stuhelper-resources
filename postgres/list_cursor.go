package postgres

import (
	"context"

	"github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

// ListCursorKey returns this database's stable key for public list continuations.
func (r *Repository) ListCursorKey(ctx context.Context) ([]byte, error) {
	key, err := db.New(r.Pool).GetListCursorKey(ctx)
	if err != nil || len(key) != 32 {
		return nil, resources.ErrUnavailable
	}
	return key, nil
}
