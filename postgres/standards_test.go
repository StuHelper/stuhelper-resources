package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/StuHelper/stuhelper-platform/outbox"
	r "github.com/StuHelper/stuhelper-resources"
	rp "github.com/StuHelper/stuhelper-resources/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openIsolatedResourcesDB(t *testing.T, prefix string) (context.Context, *pgxpool.Pool, *pgxpool.Pool, string, string) {
	t.Helper()
	dsn := os.Getenv("STUHELPER_RESOURCES_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	role := name + "_runtime"
	owner, err := pgxpool.New(ctx, dsn+" dbname="+name)
	if err != nil {
		_, _ = admin.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`)
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		owner.Close()
		_, _ = admin.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`)
		_, _ = admin.Exec(ctx, `DROP ROLE IF EXISTS `+role)
		admin.Close()
	})
	return ctx, admin, owner, name, role
}

func grantResourcesRuntimeRole(t *testing.T, ctx context.Context, owner *pgxpool.Pool, role string) {
	t.Helper()
	sql := fmt.Sprintf(`CREATE ROLE %s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE;
 GRANT USAGE ON SCHEMA resources TO %s;
 GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA resources TO %s;
 GRANT USAGE ON ALL SEQUENCES IN SCHEMA resources TO %s;
 REVOKE UPDATE,DELETE ON resources.audit,resources.replays,resources.category_revisions,resources.upload_policy_revisions,resources.upload_purpose_revisions FROM %[5]s;
 REVOKE INSERT,UPDATE,DELETE ON resources.list_cursor_key FROM %[5]s;
 REVOKE INSERT,UPDATE,DELETE,TRUNCATE ON resources.goose_db_version,resources.schema_migration_checksums FROM PUBLIC,%[5]s;
 REVOKE DELETE,TRUNCATE ON resources.outbox_events,resources.inbox_revisions FROM PUBLIC,%[5]s;
 REVOKE UPDATE,DELETE,TRUNCATE ON resources.inbox_receipts FROM PUBLIC,%[5]s;
 GRANT EXECUTE ON FUNCTION resources.prune_delivered_outbox(timestamptz,integer) TO %[5]s;
 REVOKE ALL ON SCHEMA public FROM PUBLIC;`, role, role, role, role, role)
	if _, err := owner.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateGooseUpgradeFromLegacyV0140SchemaAndOutbox(t *testing.T) {
	ctx, _, owner, dbName, role := openIsolatedResourcesDB(t, "resources_migrate")
	legacyDDL, err := os.ReadFile(filepath.Join("testdata", "legacy_v0140_schema.ddl"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, string(legacyDDL)); err != nil {
		t.Fatalf("apply legacy v0.1.40 DDL: %v", err)
	}

	// Seed legacy outbox rows (both pending and delivered, non-UUID and UUID IDs).
	now := time.Now().UTC().Truncate(time.Microsecond)
	pendingEnv, _ := json.Marshal(r.Envelope{
		SpecVersion: "1.0",
		ID:          "discovery:res-legacy:3",
		Source:      "resources",
		Type:        "resources.discovery.v1",
		Subject:     "res-legacy",
		Time:        now,
		Data:        json.RawMessage(`{"revision":3,"visible":true}`),
	})
	sentEnv, _ := json.Marshal(r.Envelope{
		SpecVersion: "1.0",
		ID:          "01950000-0000-7000-8000-000000000001",
		Source:      "resources",
		Type:        "resources.request.v1",
		Subject:     "res-legacy",
		Time:        now.Add(-time.Hour),
		Data:        json.RawMessage(`{"revision":2}`),
	})
	if _, err := owner.Exec(ctx, `INSERT INTO resources.outbox(id,data,sent_at) VALUES($1,$2::jsonb,NULL),($3,$4::jsonb,$5)`,
		"discovery:res-legacy:3", string(pendingEnv),
		"01950000-0000-7000-8000-000000000001", string(sentEnv), now.Add(-30*time.Minute),
	); err != nil {
		t.Fatal(err)
	}

	// Run Goose migration twice to verify legacy upgrade, outbox copy+drop, and idempotency.
	for i := range 2 {
		if err := rp.Migrate(ctx, owner); err != nil {
			t.Fatalf("Migrate pass %d: %v", i+1, err)
		}
	}

	// Legacy table must be dropped and both rows preserved in resources.outbox_events.
	var legacyExists bool
	if err := owner.QueryRow(ctx, `SELECT to_regclass('resources.outbox') IS NOT NULL`).Scan(&legacyExists); err != nil || legacyExists {
		t.Fatalf("legacy resources.outbox still exists: exists=%v err=%v", legacyExists, err)
	}
	var totalMigrated, deliveredCount int
	if err := owner.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE status='delivered' AND sent_at IS NOT NULL) FROM resources.outbox_events`).Scan(&totalMigrated, &deliveredCount); err != nil {
		t.Fatal(err)
	}
	if totalMigrated != 2 || deliveredCount != 1 {
		t.Fatalf("expected 2 migrated rows (1 delivered), got total=%d delivered=%d", totalMigrated, deliveredCount)
	}

	grantResourcesRuntimeRole(t, ctx, owner, role)
	runtimePool, err := pgxpool.New(ctx, os.Getenv("STUHELPER_RESOURCES_TEST_DSN")+" dbname="+dbName+" user="+role)
	if err != nil {
		t.Fatal(err)
	}
	defer runtimePool.Close()

	repo := rp.New(runtimePool)
	if err := repo.CheckRuntime(ctx); err != nil {
		t.Fatalf("CheckRuntime: %v", err)
	}
	// CheckRuntime must reject writable goose_db_version or schema_migration_checksums.
	for _, table := range []string{"resources.goose_db_version", "resources.schema_migration_checksums"} {
		if _, err := owner.Exec(ctx, "GRANT INSERT ON "+table+" TO "+role); err != nil {
			t.Fatal(err)
		}
		if err := repo.CheckRuntime(ctx); !errors.Is(err, r.ErrDenied) {
			t.Fatalf("CheckRuntime accepted INSERT on %s: %v", table, err)
		}
		if _, err := owner.Exec(ctx, "REVOKE INSERT ON "+table+" FROM "+role); err != nil {
			t.Fatal(err)
		}
	}

	// Relay migrated pending row using platform/outbox.Queue.RelayBatch (OUTBOX-LEASE-01).
	var relayed []outbox.Event
	n, err := repo.Outbox().RelayBatch(ctx, runtimePool, 10, func(_ context.Context, ev outbox.Event) error {
		relayed = append(relayed, ev)
		return nil
	})
	if err != nil || n != 1 || len(relayed) != 1 {
		t.Fatalf("RelayBatch: n=%d relayed=%d err=%v", n, len(relayed), err)
	}
	if relayed[0].Topic != "resources.discovery.v1" || relayed[0].AggregateID != "res-legacy" || relayed[0].Revision != 3 {
		t.Fatalf("unexpected relayed event: %+v", relayed[0])
	}
}

func TestSQLSafetySquirrelBrowseAndCountsInjectionResistance(t *testing.T) {
	ctx, _, owner, dbName, role := openIsolatedResourcesDB(t, "resources_sql_safety")
	if err := rp.MigrateSchema(ctx, owner); err != nil {
		t.Fatal(err)
	}
	grantResourcesRuntimeRole(t, ctx, owner, role)
	runtimePool, err := pgxpool.New(ctx, os.Getenv("STUHELPER_RESOURCES_TEST_DSN")+" dbname="+dbName+" user="+role)
	if err != nil {
		t.Fatal(err)
	}
	defer runtimePool.Close()

	repo := rp.New(runtimePool)
	payloads := []string{
		"' OR '1'='1",
		"'; DROP TABLE resources.records; --",
		"published' UNION SELECT NULL --",
	}
	for _, inj := range payloads {
		err := repo.Transaction(ctx, func(tx r.Transaction) error {
			f := r.Filter{
				SchoolID:    inj,
				CourseID:    inj,
				CategoryID:  inj,
				DirectoryID: inj,
				TeacherID:   inj,
				TermID:      inj,
				Tag:         inj,
				Query:       inj,
				FileType:    inj,
				Limit:       10,
			}
			bt := tx.(interface {
				Browse(r.Filter) ([]r.Record, int64, error)
				ResourceCountsWithGroup(r.Filter, map[string][]string, *r.Field) (r.ResourceCounts, error)
			})
			recs, total, err := bt.Browse(f)
			if err != nil || len(recs) != 0 || total != 0 {
				return fmt.Errorf("Browse(%q): recs=%d total=%d err=%v", inj, len(recs), total, err)
			}
			counts, err := bt.ResourceCountsWithGroup(f, map[string][]string{"c1": {inj}}, &r.Field{Key: inj, Kind: "text"})
			if err != nil || counts.Total != 0 {
				return fmt.Errorf("ResourceCountsWithGroup(%q): counts=%+v err=%v", inj, counts, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var exists bool
	if err := owner.QueryRow(ctx, `SELECT to_regclass('resources.records') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		t.Fatalf("resources.records affected by injection attempt: exists=%v err=%v", exists, err)
	}
}

func TestResourcesOutboxSkipLockedLeaseExpiryAndDeadLetter(t *testing.T) {
	ctx, _, owner, dbName, role := openIsolatedResourcesDB(t, "resources_outbox_lease")
	if err := rp.MigrateSchema(ctx, owner); err != nil {
		t.Fatal(err)
	}
	grantResourcesRuntimeRole(t, ctx, owner, role)
	runtimePool, err := pgxpool.New(ctx, os.Getenv("STUHELPER_RESOURCES_TEST_DSN")+" dbname="+dbName+" user="+role)
	if err != nil {
		t.Fatal(err)
	}
	defer runtimePool.Close()

	repo := rp.New(runtimePool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	for i := range 4 {
		if err := repo.Transaction(ctx, func(tx r.Transaction) error {
			return tx.Envelope(r.Envelope{
				SpecVersion: "1.0",
				ID:          fmt.Sprintf("lease-evt-%d", i),
				Source:      "resources",
				Type:        "resources.discovery.v1",
				Subject:     fmt.Sprintf("res-lease-%d", i),
				Time:        now,
				Data:        json.RawMessage(`{"revision":1,"visible":true}`),
			})
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Concurrent SKIP LOCKED relays deliver all 4 distinct aggregates once each.
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for w := range 2 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			q, err := outbox.New("resources")
			if err != nil {
				errs <- err
				return
			}
			q.WorkerID = fmt.Sprintf("worker-%d", worker)
			_, err = q.RelayBatch(ctx, runtimePool, 10, func(_ context.Context, ev outbox.Event) error {
				mu.Lock()
				seen[ev.ID]++
				mu.Unlock()
				return nil
			})
			errs <- err
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 4 {
		t.Fatalf("expected 4 unique delivered events, got %d", len(seen))
	}
	for id, count := range seen {
		if count != 1 {
			t.Fatalf("event %s delivered %d times", id, count)
		}
	}

	// 2. Expired lease takeover + dead-letter transition + RequeueDeadLetter recovery.
	if err := repo.Transaction(ctx, func(tx r.Transaction) error {
		return tx.Envelope(r.Envelope{
			SpecVersion: "1.0",
			ID:          "dead-letter-evt",
			Source:      "resources",
			Type:        "resources.discovery.v1",
			Subject:     "res-dead-letter",
			Time:        now,
			Data:        json.RawMessage(`{"revision":1,"visible":true}`),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx,
		`UPDATE resources.outbox_events SET status = 'delivering', lease_owner = 'crashed-worker', lease_until = clock_timestamp() - interval '1 minute', next_attempt_at = clock_timestamp() - interval '1 minute' WHERE aggregate_id = 'res-dead-letter'`,
	); err != nil {
		t.Fatal(err)
	}
	q2, err := outbox.New("resources")
	if err != nil {
		t.Fatal(err)
	}
	q2.WorkerID = "takeover-worker"
	for attempt := 0; attempt < 25; attempt++ {
		if _, err := owner.Exec(ctx,
			`UPDATE resources.outbox_events SET next_attempt_at = clock_timestamp() - interval '1 second', first_failed_at = COALESCE(first_failed_at, clock_timestamp() - interval '25 hours') WHERE aggregate_id = 'res-dead-letter' AND status IN ('pending', 'delivering')`,
		); err != nil {
			t.Fatal(err)
		}
		n, err := q2.RelayBatch(ctx, runtimePool, 10, func(context.Context, outbox.Event) error {
			return errors.New("downstream_unavailable")
		})
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	deadLetters, err := q2.ListDeadLetters(ctx, runtimePool, 10)
	if err != nil || len(deadLetters) != 1 || deadLetters[0].AggregateID != "res-dead-letter" {
		t.Fatalf("expected 1 dead letter for res-dead-letter, got %+v err=%v", deadLetters, err)
	}
	if err := q2.RequeueDeadLetter(ctx, runtimePool, deadLetters[0].ID); err != nil {
		t.Fatalf("RequeueDeadLetter: %v", err)
	}
	var recovered int
	n, err := q2.RelayBatch(ctx, runtimePool, 10, func(_ context.Context, ev outbox.Event) error {
		if ev.ID == deadLetters[0].ID {
			recovered++
		}
		return nil
	})
	if err != nil || n != 1 || recovered != 1 {
		t.Fatalf("requeued dead letter delivery failed: n=%d recovered=%d err=%v", n, recovered, err)
	}
}
