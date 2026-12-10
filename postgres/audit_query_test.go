package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	a "github.com/StuHelper/stuhelper-resources/auditquery"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPublicAuditQuery(t *testing.T) {
	dsn := os.Getenv("STUHELPER_RESOURCES_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	ctx := context.Background()
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		t.Fatal(e)
	}
	admin, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer admin.Close()
	name := fmt.Sprintf("audit_l_%d", time.Now().UnixNano())
	if _, e = admin.Exec(ctx, `CREATE DATABASE `+name); e != nil {
		t.Fatal(e)
	}
	defer func() { _, _ = admin.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`) }()
	cfg.ConnConfig.Database = name
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer pool.Close()
	if e = MigrateSchema(ctx, pool); e != nil {
		t.Fatal(e)
	}
	role := name + "_reader"
	if _, e = admin.Exec(ctx, `CREATE ROLE `+role+` LOGIN`); e != nil {
		t.Fatal(e)
	}
	defer func() { _, _ = admin.Exec(ctx, `DROP ROLE `+role) }()
	if _, e = pool.Exec(ctx, `GRANT USAGE ON SCHEMA resources TO `+role+`; GRANT SELECT ON resources.audit,resources.audit_retention TO `+role); e != nil {
		t.Fatal(e)
	}
	runtimeCfg := cfg.Copy()
	runtimeCfg.ConnConfig.User = role
	runtimePool, e := pgxpool.NewWithConfig(ctx, runtimeCfg)
	if e != nil {
		t.Fatal(e)
	}
	defer runtimePool.Close()
	if _, e = runtimePool.Exec(ctx, `DELETE FROM resources.audit`); e == nil {
		t.Fatal("runtime reader can delete audit")
	}
	repo := New(runtimePool)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	put := func(exec interface {
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	}, id, school string, when time.Time) string {
		t.Helper()
		_, e := exec.Exec(ctx, `INSERT INTO resources.audit(id,data) VALUES($1,jsonb_build_object('Actor','actor','ResourceID','target','Type','changed','SchoolID',$3::text,'Time',$2::text,'secret','DO_NOT_EXPOSE'))`, id, when.Format(time.RFC3339Nano), school)
		if e != nil {
			t.Fatal(e)
		}
		return id
	}
	first := put(pool, "a", "school", at)
	second := put(pool, "b", "school", at)
	put(pool, "c", "other", at.Add(-time.Minute))
	late, e := pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = late.Rollback(ctx) }()
	put(late, "late", "school", at.Add(-time.Second))
	q := a.Request{Scopes: []a.Scope{{School: "*", Group: "*", Module: "resources"}}, Until: at.Add(time.Hour), Limit: 1}
	page, e := repo.ReadAudit(ctx, q)
	if e != nil || len(page.Records) != 1 || page.Snapshot == "" {
		t.Fatal(page, e)
	}
	r := page.Records[0]
	if r.ID != second || r.Result != "unknown" || r.Reason != "" || r.Target != "target" {
		t.Fatal(r, first)
	}
	raw, _ := json.Marshal(page)
	if strings.Contains(string(raw), "DO_NOT_EXPOSE") {
		t.Fatal("private data exposed")
	}
	if e = late.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	put(pool, "backdated", "school", at.Add(-time.Second))
	q.Snapshot = page.Snapshot
	q.Before = &a.Position{Time: r.CreatedAt, Source: r.Source, ID: r.ID}
	q.Limit = 101
	rest, e := repo.ReadAudit(ctx, q)
	if e != nil || len(rest.Records) != 2 || rest.Records[0].ID != first {
		t.Fatal(rest, e)
	}
	for _, v := range rest.Records {
		if v.ID == "late" || v.ID == "backdated" {
			t.Fatal(v)
		}
	}
	q.Snapshot = ""
	q.Before = nil
	q.Actor = "missing"
	empty, e := repo.ReadAudit(ctx, q)
	if e != nil || len(empty.Records) != 0 {
		t.Fatal(empty, e)
	}
	q.Actor = r.Actor
	q.Target = "target"
	q.Action = "changed"
	q.From = at
	q.Until = at.Add(time.Microsecond)
	filtered, e := repo.ReadAudit(ctx, q)
	if e != nil || len(filtered.Records) != 2 {
		t.Fatal(filtered, e)
	}
	q.Target = "missing"
	empty, e = repo.ReadAudit(ctx, q)
	if e != nil || len(empty.Records) != 0 {
		t.Fatal(empty, e)
	}
	q.Target = "target"
	q.Action = "missing"
	empty, e = repo.ReadAudit(ctx, q)
	if e != nil || len(empty.Records) != 0 {
		t.Fatal(empty, e)
	}
	q.Action = "changed"
	for _, scope := range []a.Scope{{School: "missing", Group: "*", Module: "resources"}, {School: "*", Group: "group", Module: "resources"}, {School: "*", Group: "*", Module: "other"}} {
		q.Scopes = []a.Scope{scope}
		empty, e = repo.ReadAudit(ctx, q)
		if e != nil || len(empty.Records) != 0 {
			t.Fatal(empty, e)
		}
	}
	q.Scopes = []a.Scope{{School: "school", Group: "*", Module: "resources"}}
	scoped, e := repo.ReadAudit(ctx, q)
	if e != nil || len(scoped.Records) != 2 {
		t.Fatal(scoped, e)
	}
	q.Scopes = []a.Scope{{School: "missing", Group: "*", Module: "resources"}, {School: "*", Group: "*", Module: "resources"}}
	union, e := repo.ReadAudit(ctx, q)
	if e != nil || len(union.Records) != 2 {
		t.Fatal(union, e)
	}
	q.Before = &a.Position{Time: at, Source: "zzzz", ID: "last"}
	cross, e := repo.ReadAudit(ctx, q)
	if e != nil || len(cross.Records) != 2 {
		t.Fatal(cross, e)
	}
	q.Before.Source = "aaaa"
	cross, e = repo.ReadAudit(ctx, q)
	if e != nil || len(cross.Records) != 0 {
		t.Fatal(cross, e)
	}
	q.Before = nil
	q.Scopes = nil
	empty, e = repo.ReadAudit(ctx, q)
	if e != nil || len(empty.Records) != 0 {
		t.Fatal(empty, e)
	}
	q.Scopes = []a.Scope{{School: "*", Group: "*", Module: "resources"}}
	q.Snapshot = page.Snapshot
	if _, e = pool.Exec(ctx, `UPDATE resources.audit SET reason='reviewed',result='success'`); e != nil {
		t.Fatal(e)
	}
	if _, e = repo.ReadAudit(ctx, q); e == nil {
		t.Fatal("update must invalidate snapshot")
	}
	q.Snapshot = ""
	summary, e := repo.ReadAudit(ctx, q)
	if e != nil || len(summary.Records) != 2 || summary.Records[0].Reason != "reviewed" || summary.Records[0].Result != "success" {
		t.Fatal(summary, e)
	}
	q.Snapshot = summary.Snapshot
	if _, e = pool.Exec(ctx, `DELETE FROM resources.audit`); e != nil {
		t.Fatal(e)
	}
	if _, e = repo.ReadAudit(ctx, q); e == nil {
		t.Fatal("retention must invalidate snapshot")
	}
	q.Snapshot = "malformed"
	if _, e = repo.ReadAudit(ctx, q); e == nil {
		t.Fatal("invalid snapshot accepted")
	}
	q.Snapshot = ""
	q.Limit = 102
	if _, e = repo.ReadAudit(ctx, q); e != a.ErrInvalid {
		t.Fatal(e)
	}
	q.Limit = 1
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = repo.ReadAudit(cancelled, q); e != context.Canceled {
		t.Fatal(e)
	}
}
