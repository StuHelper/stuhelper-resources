package postgres

import (
	"errors"
	"time"

	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (t *transaction) LimitSubmission(owner string, now time.Time) error {
	_, err := t.q.LimitSubmission(t.ctx, db.LimitSubmissionParams{
		OwnerKey:  owner,
		StartedAt: pgTime(now),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return r.ErrRateLimited
	}
	return safe(err)
}
