package postgres

import (
	"context"
	"embed"
	"encoding/json"

	"github.com/StuHelper/stuhelper-platform/migrate"
	resources "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

//go:embed default-categories.json
var initialCategories []byte

// MigrateSchema applies the Goose SQL migrations for the resources schema
// without seeding default categories.
func MigrateSchema(ctx context.Context, pool *pgxpool.Pool) error {
	return migrate.Up(ctx, pool, migrate.Options{
		Schema: "resources",
		FS:     migrationsFS,
		Dir:    "migrations",
	})
}

// Migrate uses a separate migration identity. Initial categories are ordinary
// persisted settings; repeated migrations never overwrite operator changes.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if err := MigrateSchema(ctx, pool); err != nil {
		return err
	}
	var categories []resources.Category
	if json.Unmarshal(initialCategories, &categories) != nil {
		return resources.ErrInput
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return safe(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	for _, category := range categories {
		if err = resources.ValidateCategory(resources.CategoryWrite{
			Names:   category.Names,
			Enabled: category.Enabled,
			Order:   category.Order,
			Fields:  category.Fields,
			GroupBy: category.GroupBy,
		}); err != nil {
			return err
		}
		data, err := json.Marshal(category)
		if err != nil {
			return resources.ErrInput
		}
		n, err := q.InsertDefaultCategory(ctx, db.InsertDefaultCategoryParams{
			ID:      category.ID,
			Column2: data,
		})
		if err != nil {
			return safe(err)
		}
		if n == 1 {
			if err = q.InsertCategoryRevision(ctx, db.InsertCategoryRevisionParams{
				ID:       category.ID,
				Revision: 1,
				Column3:  data,
			}); err != nil {
				return safe(err)
			}
		}
	}
	return safe(tx.Commit(ctx))
}
