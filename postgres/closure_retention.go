package postgres

import (
	"context"
	"time"

	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

// RecordClosureCompletion receives the durable completion fact from the host.
func (r *Repository) RecordClosureCompletion(ctx context.Context, owner, id string, at time.Time) error {
	return db.New(r.Pool).MarkClosureCompleted(ctx, db.MarkClosureCompletedParams{
		Column1: owner,
		Column2: id,
		Column3: pgTime(at),
	})
}

func (r *Repository) PruneClosureMarkers(ctx context.Context, limit int) (int64, error) {
	return db.New(r.Pool).PruneClosureMarkers(ctx, int32(limit))
}

// PurgeTransferredComplaint consumes the terminal retention decision from moderation.
func (r *Repository) PurgeTransferredComplaint(ctx context.Context, task string) error {
	return safe(db.New(r.Pool).PurgeTransferredComplaint(ctx, task))
}
