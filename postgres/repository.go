// Package postgres owns the resources schema and data access identity.
package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	resources "github.com/StuHelper/stuhelper-resources"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
	"time"
)

//go:embed schema.sql
var Schema string

type Repository struct{ DB *sql.DB }
type transaction struct {
	tx  *sql.Tx
	ctx context.Context
}

func safe(e error) error {
	if e == nil {
		return nil
	}
	if errors.Is(e, sql.ErrNoRows) {
		return resources.ErrNotFound
	}
	if errors.Is(e, context.Canceled) || errors.Is(e, context.DeadlineExceeded) {
		return e
	}
	var pg *pgconn.PgError
	if errors.As(e, &pg) && (pg.Code == "23505" || pg.Code == "40001" || pg.Code == "40P01") {
		return resources.ErrConflict
	}
	return resources.ErrUnavailable
}
func (r *Repository) Transaction(ctx context.Context, run func(resources.Transaction) error) error {
	tx, e := r.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if e != nil {
		return safe(e)
	}
	defer tx.Rollback()
	if e = run(&transaction{tx, ctx}); e != nil {
		return e
	}
	return safe(tx.Commit())
}
func (t *transaction) Lock(key string) error {
	_, e := t.tx.ExecContext(t.ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "stuhelper-resources:"+key)
	return safe(e)
}
func read[T any](t *transaction, q string, args ...any) (T, error) {
	var v T
	var b []byte
	e := t.tx.QueryRowContext(t.ctx, q, args...).Scan(&b)
	if e != nil {
		return v, safe(e)
	}
	if json.Unmarshal(b, &v) != nil {
		return v, resources.ErrUnavailable
	}
	return v, nil
}
func list[T any](t *transaction, q string, args ...any) ([]T, error) {
	rows, e := t.tx.QueryContext(t.ctx, q, args...)
	if e != nil {
		return nil, safe(e)
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var v T
		var b []byte
		if rows.Scan(&b) != nil || json.Unmarshal(b, &v) != nil {
			return nil, resources.ErrUnavailable
		}
		out = append(out, v)
	}
	return out, safe(rows.Err())
}
func (t *transaction) save(q string, v any, args ...any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return resources.ErrInput
	}
	args = append(args, string(b))
	_, e = t.tx.ExecContext(t.ctx, q, args...)
	return safe(e)
}
func (t *transaction) Category(id string, rev int64) (resources.Category, error) {
	if rev == 0 {
		return read[resources.Category](t, `SELECT data FROM resources.categories WHERE id=$1`, id)
	}
	return read[resources.Category](t, `SELECT data FROM resources.category_revisions WHERE id=$1 AND revision=$2`, id, rev)
}
func (t *transaction) SaveCategory(v resources.Category) error {
	if e := t.save(`INSERT INTO resources.category_revisions(id,revision,data) VALUES($1,$2,$3)`, v, v.ID, v.Revision); e != nil {
		return e
	}
	return t.save(`INSERT INTO resources.categories(id,revision,enabled,data) VALUES($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET revision=excluded.revision,enabled=excluded.enabled,data=excluded.data`, v, v.ID, v.Revision, v.Enabled)
}
func (t *transaction) Categories(n int, after string, disabled bool) ([]resources.Category, error) {
	return list[resources.Category](t, `SELECT data FROM resources.categories
 WHERE ($2 OR enabled)
 AND ($1='' OR EXISTS(SELECT 1 FROM resources.categories c WHERE c.id=$1 AND ((resources.categories.data->>'order')::int,resources.categories.id COLLATE "C")>((c.data->>'order')::int,c.id COLLATE "C"))
      OR (NOT EXISTS(SELECT 1 FROM resources.categories c WHERE c.id=$1) AND id COLLATE "C">$1))
 ORDER BY (data->>'order')::int ASC,id COLLATE "C" ASC LIMIT $3`, after, disabled, n)
}
func (t *transaction) Record(id string) (resources.Record, error) {
	return read[resources.Record](t, `SELECT data FROM resources.records WHERE id=$1`, id)
}
func (t *transaction) SaveRecord(v resources.Record) error {
	if e := t.closedRecord(v); e != nil {
		return e
	}
	if e := t.save(`INSERT INTO resources.records(id,owner_key,school_id,state,active_id,proposal_id,data,query_changed_at) VALUES($1,$2,$3,$4,$5,$6,$7,clock_timestamp()) ON CONFLICT(id) DO UPDATE SET state=excluded.state,active_id=excluded.active_id,proposal_id=excluded.proposal_id,data=excluded.data,query_changed_at=clock_timestamp()`, v, v.ID, v.Owner.Key(), v.SchoolID, v.State, v.ActiveID, v.ProposalID); e != nil {
		return e
	}
	return t.saveDiscovery(v)
}
func (t *transaction) Version(id string) (resources.VersionRecord, error) {
	return read[resources.VersionRecord](t, `SELECT data FROM resources.versions WHERE id=$1`, id)
}
func (t *transaction) SaveVersion(v resources.VersionRecord) error {
	return t.save(`INSERT INTO resources.versions(id,resource_id,number,data) VALUES($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, v, v.Version.ID, v.ResourceID, v.Version.Number)
}
func (t *transaction) List(f resources.Filter) ([]resources.Record, error) {
	attrs, e := json.Marshal(f.Attributes)
	if e != nil {
		return nil, resources.ErrInput
	}
	if string(attrs) == "null" {
		attrs = []byte("{}")
	}
	return list[resources.Record](t, `SELECT r.data FROM resources.records r JOIN resources.versions v ON v.id=CASE WHEN $1 THEN coalesce(nullif(r.proposal_id,''),r.active_id) ELSE r.active_id END
 WHERE r.id COLLATE "C">$2 AND ($3='' OR r.school_id=$3) AND ($4='' OR r.owner_key=$4) AND ($1 OR r.state='published')
 AND ($5='' OR v.data->'Version'->'metadata'->'associations'->>'course_id'=$5)
 AND ($6='' OR v.data->'Version'->'metadata'->>'category_id'=$6)
 AND ($7='' OR v.data->'Version'->'metadata'->>'directory_id'=$7)
 AND ($8='' OR strpos(lower(v.data->'Version'->'metadata'->>'title'),lower($8))>0)
 AND coalesce(v.data->'Version'->'metadata'->'attributes','{}'::jsonb) @> $9::jsonb
 AND ($10='' OR v.data->'Version'->'metadata'->'associations'->>'teacher_id'=$10)
 AND ($11='' OR v.data->'Version'->'metadata'->'associations'->>'term_id'=$11)
 AND ($12='' OR coalesce(v.data->'Version'->'metadata'->'tags','[]'::jsonb) @> jsonb_build_array($12::text))
 AND ($13='' OR v.data->'Version'->'metadata'->>'access'=$13)
 ORDER BY r.id COLLATE "C" LIMIT $14`, f.IncludeUnpublished, f.After, f.SchoolID, f.OwnerKey, f.CourseID, f.CategoryID, f.DirectoryID, f.Query, string(attrs), f.TeacherID, f.TermID, f.Tag, f.Access, f.Limit)
}
func (t *transaction) Counts() (a, b, c int, e error) {
	e = t.tx.QueryRowContext(t.ctx, `SELECT COALESCE(sum(delta) FILTER(WHERE name='records'),0),COALESCE(sum(delta) FILTER(WHERE name='replays'),0),COALESCE(sum(delta) FILTER(WHERE name='active_jobs'),0) FROM resources.counter_shards`).Scan(&a, &b, &c)
	return a, b, c, safe(e)
}
func (t *transaction) Replay(key string) (resources.Replay, error) {
	return read[resources.Replay](t, `SELECT data FROM resources.replays WHERE key=$1`, key)
}
func (t *transaction) SaveReplay(v resources.Replay) error {
	return t.save(`INSERT INTO resources.replays(key,data) VALUES($1,$2)`, v, v.Key)
}
func (t *transaction) Grant(resource, subject string) (resources.GrantRecord, error) {
	return read[resources.GrantRecord](t, `SELECT data FROM resources.grants WHERE resource_id=$1 AND subject_key=$2`, resource, subject)
}
func (t *transaction) GrantByID(id string) (resources.GrantRecord, error) {
	return read[resources.GrantRecord](t, `SELECT data FROM resources.grants WHERE id=$1`, id)
}
func (t *transaction) Grants(resource string, n int, after string) ([]resources.GrantRecord, error) {
	return list[resources.GrantRecord](t, `SELECT data FROM resources.grants WHERE resource_id=$1 AND id COLLATE "C">$2 ORDER BY id COLLATE "C" LIMIT $3`, resource, after, n)
}
func (t *transaction) SaveGrant(v resources.GrantRecord) error {
	return t.save(`INSERT INTO resources.grants(id,resource_id,subject_key,data,query_changed_at) VALUES($1,$2,$3,$4,clock_timestamp()) ON CONFLICT(id) DO UPDATE SET data=excluded.data,query_changed_at=clock_timestamp()`, v, v.Grant.ID, v.ResourceID, v.SubjectKey)
}
func (t *transaction) Directory(id string) (resources.Directory, error) {
	return read[resources.Directory](t, `SELECT data FROM resources.directories WHERE id=$1`, id)
}
func (t *transaction) SaveDirectory(v resources.Directory) error {
	return t.save(`INSERT INTO resources.directories(id,school_id,course_id,parent_id,data) VALUES($1,$2,$3,$4,$5) ON CONFLICT(id) DO UPDATE SET parent_id=excluded.parent_id,data=excluded.data`, v, v.ID, v.SchoolID, v.CourseID, v.ParentID)
}
func (t *transaction) Directories(school, course, parent string, n int, after string) ([]resources.Directory, error) {
	return t.DirectoriesFiltered(school, course, parent, n, after, true)
}
func (t *transaction) DirectoriesFiltered(school, course, parent string, n int, after string, includeDisabled bool) ([]resources.Directory, error) {
	return list[resources.Directory](t, `SELECT data FROM resources.directories WHERE school_id=$1 AND ($2='' OR course_id=$2) AND parent_id=$3 AND ($6 OR COALESCE((data->>'enabled')::boolean,false)) AND id COLLATE "C">$4 ORDER BY id COLLATE "C" LIMIT $5`, school, course, parent, after, n, includeDisabled)
}
func (t *transaction) CourseDirectories(school, course string, limit int) ([]resources.Directory, error) {
	return list[resources.Directory](t, `SELECT data FROM resources.directories WHERE school_id=$1 AND course_id=$2 ORDER BY id COLLATE "C" LIMIT $3`, school, course, limit)
}
func (t *transaction) Package(id string) (resources.PackageRecord, error) {
	return read[resources.PackageRecord](t, `SELECT data FROM resources.packages WHERE id=$1`, id)
}
func (t *transaction) SavePackage(v resources.PackageRecord) error {
	return t.save(`INSERT INTO resources.packages(id,expires_at,data) VALUES($1,$2,$3)`, v, v.Package.ID, v.Package.ExpiresAt)
}
func (t *transaction) Request(id string) (resources.RequestRecord, error) {
	return read[resources.RequestRecord](t, `SELECT data FROM resources.requests WHERE id=$1`, id)
}
func (t *transaction) SaveRequest(v resources.RequestRecord) error {
	return t.save(`INSERT INTO resources.requests(id,resource_id,data) VALUES($1,$2,$3) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, v, v.Receipt.ID, v.ResourceID)
}
func (t *transaction) Job(id string) (resources.Job, error) {
	return read[resources.Job](t, `SELECT data FROM resources.jobs WHERE id=$1`, id)
}
func (t *transaction) FailedCleanupJob(resourceID string) (resources.Job, error) {
	return read[resources.Job](t, `SELECT data FROM resources.jobs WHERE data->>'ResourceID'=$1 AND data->>'Kind' IN ('release','retire_publication','review_withdrawal') AND state='failed' ORDER BY available_at,id LIMIT 1`, resourceID)
}
func (t *transaction) SaveJob(v resources.Job) error {
	return t.save(`INSERT INTO resources.jobs(id,state,available_at,lease_until,completed_at,data) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(id) DO UPDATE SET state=excluded.state,available_at=excluded.available_at,lease_until=excluded.lease_until,completed_at=excluded.completed_at,data=excluded.data`, v, v.ID, v.State, v.AvailableAt, v.LeaseUntil, v.CompletedAt)
}
func (t *transaction) Event(v resources.Event) error {
	if e := t.save(`INSERT INTO resources.audit(id,result,data) VALUES($1,'success',$2)`, v, v.ID); e != nil {
		return e
	}
	data, e := json.Marshal(map[string]any{"revision": v.Revision})
	if e != nil {
		return resources.ErrInput
	}
	subject := v.ResourceID
	if subject == "" {
		subject = v.ID
	}
	return t.saveEnvelope(resources.Envelope{SpecVersion: "1.0", ID: v.ID, Source: "resources", Type: v.Type, Subject: subject, Time: v.Time, Data: data})
}
func (r *Repository) Claim(ctx context.Context, worker string, now time.Time, lease time.Duration) (resources.Job, error) {
	var out resources.Job
	e := r.Transaction(ctx, func(port resources.Transaction) error {
		t := port.(*transaction)
		var e error
		out, e = read[resources.Job](t, `SELECT data FROM resources.jobs WHERE (state='pending' AND available_at<=$1) OR (state='working' AND lease_until<=$1) ORDER BY available_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`, now)
		if e != nil {
			return e
		}
		out.State = "working"
		out.Owner = worker
		out.Generation++
		out.Attempts++
		out.LeaseUntil = now.Add(lease)
		return t.SaveJob(out)
	})
	return out, e
}

// PrunePackages removes only expired selection snapshots, never business records or idempotency receipts.
func (r *Repository) PrunePackages(ctx context.Context, now time.Time, n int) error {
	if n < 1 || n > 1000 {
		return resources.ErrInput
	}
	_, e := r.DB.ExecContext(ctx, `DELETE FROM resources.packages WHERE id IN (SELECT id FROM resources.packages WHERE expires_at<$1 ORDER BY expires_at LIMIT $2)`, now, n)
	return safe(e)
}

// PruneOutbox removes confirmed outbox envelopes older than before in bounded batches.
func (r *Repository) PruneOutbox(ctx context.Context, before time.Time, n int) (int64, error) {
	if before.IsZero() || n < 1 || n > 1000 {
		return 0, resources.ErrInput
	}
	res, e := r.DB.ExecContext(ctx, `DELETE FROM resources.outbox WHERE id IN (SELECT id FROM resources.outbox WHERE sent_at IS NOT NULL AND sent_at<$1 ORDER BY sent_at LIMIT $2)`, before, n)
	if e != nil {
		return 0, safe(e)
	}
	rows, e := res.RowsAffected()
	return rows, safe(e)
}

// PruneJobs removes completed background jobs older than before in bounded batches.
func (r *Repository) PruneJobs(ctx context.Context, before time.Time, n int) (int64, error) {
	if before.IsZero() || n < 1 || n > 1000 {
		return 0, resources.ErrInput
	}
	res, e := r.DB.ExecContext(ctx, `DELETE FROM resources.jobs WHERE id IN (SELECT id FROM resources.jobs WHERE state='done' AND completed_at<$1 ORDER BY completed_at,id LIMIT $2 FOR UPDATE SKIP LOCKED)`, before, n)
	if e != nil {
		return 0, safe(e)
	}
	rows, e := res.RowsAffected()
	return rows, safe(e)
}

// PruneSubmissionLimits removes expired per-owner rate-limit windows in bounded batches.
func (r *Repository) PruneSubmissionLimits(ctx context.Context, now time.Time, n int) (int64, error) {
	if now.IsZero() || n < 1 || n > 1000 {
		return 0, resources.ErrInput
	}
	res, e := r.DB.ExecContext(ctx, `DELETE FROM resources.submission_limits WHERE owner_key IN (SELECT owner_key FROM resources.submission_limits WHERE started_at <= $1::timestamptz-interval '1 minute' ORDER BY started_at,owner_key LIMIT $2 FOR UPDATE SKIP LOCKED)`, now, n)
	if e != nil {
		return 0, safe(e)
	}
	rows, e := res.RowsAffected()
	return rows, safe(e)
}

// Ready verifies database connectivity and runtime schema/role isolation.
func (r *Repository) Ready(ctx context.Context) error {
	if r == nil || r.DB == nil {
		return resources.ErrUnavailable
	}
	var probe int
	if e := r.DB.QueryRowContext(ctx, `SELECT 1`).Scan(&probe); e != nil {
		return safe(e)
	}
	return r.CheckRuntime(ctx)
}

// OperationalStats returns read-only queue, outbox lag, and capacity counters.
func (r *Repository) OperationalStats(ctx context.Context, now time.Time) (resources.OperationalStats, error) {
	var out resources.OperationalStats
	var oldest sql.NullTime
	e := r.DB.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM resources.records),
		(SELECT count(*) FROM resources.replays),
		(SELECT count(*) FROM resources.jobs WHERE state='pending'),
		(SELECT count(*) FROM resources.jobs WHERE state='working'),
		(SELECT count(*) FROM resources.jobs WHERE state='failed'),
		(SELECT count(*) FROM resources.jobs WHERE state='done'),
		(SELECT count(*) FROM resources.outbox WHERE sent_at IS NULL),
		(SELECT min((data->>'time')::timestamptz) FROM resources.outbox WHERE sent_at IS NULL)`,
	).Scan(&out.Records, &out.Operations, &out.PendingJobs, &out.WorkingJobs, &out.FailedJobs, &out.DoneJobs, &out.PendingOutbox, &oldest)
	if e != nil {
		return resources.OperationalStats{}, safe(e)
	}
	out.ActiveJobs = out.PendingJobs + out.WorkingJobs
	if oldest.Valid {
		t := oldest.Time.UTC()
		out.OldestPendingOutboxAt = &t
		if !now.IsZero() && now.After(t) {
			out.OldestPendingOutboxAge = now.Sub(t)
		}
	}
	return out, nil
}

var _ resources.Repository = (*Repository)(nil)
var _ resources.OperationalReader = (*Repository)(nil)

// CheckRuntime rejects migration credentials and cross-module access at startup.
func (r *Repository) CheckRuntime(ctx context.Context) error {
	var elevated, ownSchema, foreignAccess bool
	e := r.DB.QueryRowContext(ctx, `SELECT rolsuper OR rolcreatedb OR rolcreaterole OR rolbypassrls,
 EXISTS(SELECT 1 FROM pg_namespace WHERE nspname='resources' AND nspowner=(SELECT oid FROM pg_roles WHERE rolname=current_user)),
 EXISTS(SELECT 1 FROM pg_namespace WHERE nspname NOT IN ('resources','public','information_schema') AND nspname NOT LIKE 'pg_%' AND has_schema_privilege(current_user,oid,'USAGE'))
 FROM pg_roles WHERE rolname=current_user`).Scan(&elevated, &ownSchema, &foreignAccess)
	if e != nil || elevated || ownSchema || foreignAccess {
		return resources.ErrDenied
	}
	for _, table := range []string{"audit", "replays", "category_revisions", "inbox", "upload_policy_revisions", "upload_purpose_revisions"} {
		var read, insert, change bool
		e = r.DB.QueryRowContext(ctx, `SELECT has_table_privilege($1,'SELECT'),has_table_privilege($1,'INSERT'),has_table_privilege($1,'UPDATE,DELETE')`, "resources."+table).Scan(&read, &insert, &change)
		if e != nil || !read || !insert || change {
			return resources.ErrDenied
		}
	}
	return nil
}

func (t *transaction) Requests(p resources.Principal, n int, after string) ([]resources.RequestRecord, error) {
	encoded, e := json.Marshal(p)
	if e != nil {
		return nil, e
	}
	return list[resources.RequestRecord](t, `SELECT data FROM resources.requests WHERE data->'Reporter'=$1::jsonb AND id COLLATE "C">$2 ORDER BY id COLLATE "C" LIMIT $3`, string(encoded), after, n)
}

func (t *transaction) RequestScopes(p resources.Principal, ids []string) (map[string]string, error) {
	encoded, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT q.id,r.school_id FROM resources.requests q
		JOIN resources.records r ON r.id=q.resource_id WHERE q.id=ANY($1::text[]) AND q.data->'Reporter'=$2::jsonb`, ids, string(encoded))
	if err != nil {
		return nil, safe(err)
	}
	defer rows.Close()
	out := make(map[string]string, len(ids))
	for rows.Next() {
		var id, school string
		if err := rows.Scan(&id, &school); err != nil {
			return nil, safe(err)
		}
		out[id] = school
	}
	return out, safe(rows.Err())
}

func (t *transaction) DeleteDraftRecord(v resources.Record) error {
	var linked bool
	e := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM resources.requests WHERE resource_id=$1) OR EXISTS(SELECT 1 FROM resources.grants WHERE resource_id=$1) OR EXISTS(SELECT 1 FROM resources.purchases WHERE resource_id=$1)
 OR EXISTS(SELECT 1 FROM resources.jobs WHERE data->>'ResourceID'=$1 AND data->>'Kind' IN ('publish','release','review_withdrawal') AND state <> 'done')`, v.ID).Scan(&linked)
	if e != nil {
		return safe(e)
	}
	if linked {
		return resources.ErrConflict
	}
	tombstone := v
	tombstone.Revision++
	tombstone.State = "draft"
	tombstone.ActiveID = ""
	tombstone.ProposalID = ""
	if e = t.saveDiscovery(tombstone); e != nil {
		return e
	}
	if _, e = t.tx.ExecContext(t.ctx, `DELETE FROM resources.jobs WHERE data->>'ResourceID'=$1`, v.ID); e != nil {
		return safe(e)
	}
	if _, e = t.tx.ExecContext(t.ctx, `DELETE FROM resources.versions WHERE resource_id=$1`, v.ID); e != nil {
		return safe(e)
	}
	result, e := t.tx.ExecContext(t.ctx, `DELETE FROM resources.records WHERE id=$1`, v.ID)
	if e != nil {
		return safe(e)
	}
	n, e := result.RowsAffected()
	if e != nil {
		return safe(e)
	}
	if n == 0 {
		return resources.ErrNotFound
	}
	return nil
}

func (t *transaction) DeletedRecordSchool(id string) (string, error) {
	var school string
	e := t.tx.QueryRowContext(t.ctx, `SELECT data->>'school_id' FROM resources.discovery_history WHERE id=$1 ORDER BY revision DESC LIMIT 1`, id).Scan(&school)
	return school, safe(e)
}

func (t *transaction) RetainsSource(mediaVersionID string) (bool, error) {
	var keep bool
	err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS (
        SELECT 1 FROM resources.versions v JOIN resources.records r ON r.id=v.resource_id
        WHERE (v.data->'Version'->'file'->>'version_id'=$1
            OR v.data->'Version'->'files' @> jsonb_build_array(jsonb_build_object('version_id',$1::text)))
        AND r.proposal_id=v.id
        AND v.data->'Version'->>'state' IN ('draft','pending','preparing')
        AND (v.data->>'RetainAttachments'='true'
            OR (v.data->'Version'->>'state' IN ('pending','preparing')
                AND (r.state='blocked' OR COALESCE((v.data->>'RestoreRevision')::bigint,0)>0)))
    )`, mediaVersionID).Scan(&keep)
	return keep, safe(err)
}
