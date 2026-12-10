package postgres

import (
	"context"
	"errors"

	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

// MaintainDiscoveryHistory scans at most one bounded page and returns terminal
// revisions with affirmative delivery evidence. Each retry gets a later turn.
func (r *Repository) MaintainDiscoveryHistory(ctx context.Context, limit int) (map[string]int64, map[string]int64, error) {
	q := db.New(r.Pool)
	if err := q.MaintainDiscoveryHistory(ctx, int32(limit)); err != nil {
		return nil, nil, safe(err)
	}
	rows, err := q.ClaimDiscoveryRetirements(ctx, int32(limit))
	if err != nil {
		return nil, nil, safe(err)
	}
	candidates, sealed := map[string]int64{}, map[string]int64{}
	for _, row := range rows {
		if row.AlreadySealed {
			sealed[row.ObjectID] = row.ObjectRevision
		} else {
			candidates[row.ObjectID] = row.ObjectRevision
		}
	}
	return candidates, sealed, nil
}

func (r *Repository) SealDiscoveryRetirement(ctx context.Context, id string, rev int64) (bool, error) {
	ok, err := db.New(r.Pool).SealDiscoveryRetirement(ctx, db.SealDiscoveryRetirementParams{
		Column1: id,
		Column2: rev,
	})
	return ok, safe(err)
}

func (r *Repository) AcknowledgeDiscoveryRetirement(ctx context.Context, id string, rev int64) error {
	err := db.New(r.Pool).AckDiscoveryRetirement(ctx, db.AckDiscoveryRetirementParams{
		Column1: id,
		Column2: rev,
	})
	return safe(err)
}

func (r *Repository) CurrentDiscoveryRevision(ctx context.Context, id string) (int64, error) {
	rev, err := db.New(r.Pool).CurrentDiscoveryRevision(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return rev, safe(err)
}
