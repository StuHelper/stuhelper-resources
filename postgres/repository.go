// Package postgres owns the resources schema and data access identity.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/StuHelper/stuhelper-platform/outbox"
	resources "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct {
	Pool *pgxpool.Pool

	outboxOnce  sync.Once
	outboxQueue *outbox.Queue
}

func New(pool *pgxpool.Pool) *Repository {
	return &Repository{Pool: pool}
}

func (r *Repository) Outbox() *outbox.Queue {
	r.outboxOnce.Do(func() {
		q, err := outbox.New("resources")
		if err == nil {
			r.outboxQueue = q
		}
	})
	return r.outboxQueue
}

type transaction struct {
	repo *Repository
	tx   pgx.Tx
	q    *db.Queries
	ctx  context.Context
}

func pgTime(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func pgNullableTime(t time.Time) pgtype.Timestamptz {
	if t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func pgNullableTimePtr(t *time.Time) pgtype.Timestamptz {
	if t == nil || t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func safe(e error) error {
	if e == nil {
		return nil
	}
	if errors.Is(e, pgx.ErrNoRows) {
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

func decodeOne[T any](raw []byte, err error) (T, error) {
	var v T
	if err != nil {
		return v, safe(err)
	}
	if json.Unmarshal(raw, &v) != nil {
		return v, resources.ErrUnavailable
	}
	return v, nil
}

func decodeMany[T any](rows [][]byte, err error) ([]T, error) {
	if err != nil {
		return nil, safe(err)
	}
	out := make([]T, 0, len(rows))
	for _, raw := range rows {
		var v T
		if json.Unmarshal(raw, &v) != nil {
			return nil, resources.ErrUnavailable
		}
		out = append(out, v)
	}
	return out, nil
}

func (r *Repository) Transaction(ctx context.Context, run func(resources.Transaction) error) error {
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return safe(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = run(&transaction{repo: r, tx: tx, q: db.New(tx), ctx: ctx}); err != nil {
		return err
	}
	return safe(tx.Commit(ctx))
}

func (r *Repository) CategoriesRevision(ctx context.Context) (string, error) {
	if r == nil || r.Pool == nil {
		return "", resources.ErrUnavailable
	}
	row, err := db.New(r.Pool).GetCategoriesRevision(ctx)
	if err != nil {
		return "", safe(err)
	}
	return fmt.Sprintf("%d:%d:%d", row.Count, row.RevisionSum, row.Digest), nil
}

func (r *Repository) DirectoriesRevision(ctx context.Context, school, course string) (string, error) {
	if r == nil || r.Pool == nil {
		return "", resources.ErrUnavailable
	}
	row, err := db.New(r.Pool).GetDirectoriesRevision(ctx, db.GetDirectoriesRevisionParams{
		SchoolID: school,
		CourseID: course,
	})
	if err != nil {
		return "", safe(err)
	}
	return fmt.Sprintf("%d:%d:%d", row.Count, row.RevisionSum, row.Digest), nil
}

func (t *transaction) Lock(key string) error {
	return safe(t.q.AdvisoryLock(t.ctx, "stuhelper-resources:"+key))
}

func (t *transaction) Category(id string, rev int64) (resources.Category, error) {
	if rev == 0 {
		raw, err := t.q.GetCategory(t.ctx, id)
		return decodeOne[resources.Category](raw, err)
	}
	raw, err := t.q.GetCategoryRevision(t.ctx, db.GetCategoryRevisionParams{ID: id, Revision: rev})
	return decodeOne[resources.Category](raw, err)
}

func (t *transaction) SaveCategory(v resources.Category) error {
	data, err := json.Marshal(v)
	if err != nil {
		return resources.ErrInput
	}
	if err = t.q.InsertCategoryRevision(t.ctx, db.InsertCategoryRevisionParams{
		ID:       v.ID,
		Revision: v.Revision,
		Column3:  data,
	}); err != nil {
		return safe(err)
	}
	return safe(t.q.UpsertCategory(t.ctx, db.UpsertCategoryParams{
		ID:       v.ID,
		Revision: v.Revision,
		Enabled:  v.Enabled,
		Column4:  data,
	}))
}

func (t *transaction) Categories(n int, after string, disabled bool) ([]resources.Category, error) {
	rows, err := t.q.ListCategories(t.ctx, db.ListCategoriesParams{
		Column1: after,
		Column2: disabled,
		Limit:   int32(n),
	})
	return decodeMany[resources.Category](rows, err)
}

func (t *transaction) Record(id string) (resources.Record, error) {
	raw, err := t.q.GetRecord(t.ctx, id)
	return decodeOne[resources.Record](raw, err)
}

func (t *transaction) SaveRecord(v resources.Record) error {
	if err := t.closedRecord(v); err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return resources.ErrInput
	}
	if err = t.q.UpsertRecord(t.ctx, db.UpsertRecordParams{
		ID:         v.ID,
		OwnerKey:   v.Owner.Key(),
		SchoolID:   v.SchoolID,
		State:      v.State,
		ActiveID:   v.ActiveID,
		ProposalID: v.ProposalID,
		Column7:    data,
	}); err != nil {
		return safe(err)
	}
	return t.saveDiscovery(v)
}

func (t *transaction) Version(id string) (resources.VersionRecord, error) {
	raw, err := t.q.GetVersion(t.ctx, id)
	return decodeOne[resources.VersionRecord](raw, err)
}

func (t *transaction) SaveVersion(v resources.VersionRecord) error {
	data, err := json.Marshal(v)
	if err != nil {
		return resources.ErrInput
	}
	return safe(t.q.UpsertVersion(t.ctx, db.UpsertVersionParams{
		ID:         v.Version.ID,
		ResourceID: v.ResourceID,
		Number:     v.Version.Number,
		Column4:    data,
	}))
}

func (t *transaction) List(f resources.Filter) ([]resources.Record, error) {
	attrs, err := json.Marshal(f.Attributes)
	if err != nil {
		return nil, resources.ErrInput
	}
	if string(attrs) == "null" {
		attrs = []byte("{}")
	}
	rows, err := t.q.ListRecords(t.ctx, db.ListRecordsParams{
		Column1:  f.IncludeUnpublished,
		Column2:  f.After,
		Column3:  f.SchoolID,
		Column4:  f.OwnerKey,
		Column5:  f.CourseID,
		Column6:  f.CategoryID,
		Column7:  f.DirectoryID,
		Column8:  f.Query,
		Column9:  attrs,
		Column10: f.TeacherID,
		Column11: f.TermID,
		Column12: f.Tag,
		Column13: f.Access,
		Limit:    int32(f.Limit),
	})
	return decodeMany[resources.Record](rows, err)
}

func (t *transaction) Counts() (a, b, c int, e error) {
	row, err := t.q.GetCounterTotals(t.ctx)
	if err != nil {
		return 0, 0, 0, safe(err)
	}
	return int(row.Records), int(row.Replays), int(row.ActiveJobs), nil
}

func (t *transaction) Replay(key string) (resources.Replay, error) {
	raw, err := t.q.GetReplay(t.ctx, key)
	return decodeOne[resources.Replay](raw, err)
}

func (t *transaction) SaveReplay(v resources.Replay) error {
	data, err := json.Marshal(v)
	if err != nil {
		return resources.ErrInput
	}
	return safe(t.q.InsertReplay(t.ctx, db.InsertReplayParams{
		Key:     v.Key,
		Column2: data,
	}))
}

func (t *transaction) Grant(resource, subject string) (resources.GrantRecord, error) {
	raw, err := t.q.GetGrant(t.ctx, db.GetGrantParams{ResourceID: resource, SubjectKey: subject})
	return decodeOne[resources.GrantRecord](raw, err)
}

func (t *transaction) GrantByID(id string) (resources.GrantRecord, error) {
	raw, err := t.q.GetGrantByID(t.ctx, id)
	return decodeOne[resources.GrantRecord](raw, err)
}

func (t *transaction) Grants(resource string, n int, after string) ([]resources.GrantRecord, error) {
	rows, err := t.q.ListGrants(t.ctx, db.ListGrantsParams{
		ResourceID: resource,
		Column2:    after,
		Limit:      int32(n),
	})
	return decodeMany[resources.GrantRecord](rows, err)
}

func (t *transaction) SaveGrant(v resources.GrantRecord) error {
	data, err := json.Marshal(v)
	if err != nil {
		return resources.ErrInput
	}
	return safe(t.q.UpsertGrant(t.ctx, db.UpsertGrantParams{
		ID:         v.Grant.ID,
		ResourceID: v.ResourceID,
		SubjectKey: v.SubjectKey,
		Column4:    data,
	}))
}

func (t *transaction) Directory(id string) (resources.Directory, error) {
	raw, err := t.q.GetDirectory(t.ctx, id)
	return decodeOne[resources.Directory](raw, err)
}

func (t *transaction) SaveDirectory(v resources.Directory) error {
	data, err := json.Marshal(v)
	if err != nil {
		return resources.ErrInput
	}
	return safe(t.q.UpsertDirectory(t.ctx, db.UpsertDirectoryParams{
		ID:       v.ID,
		SchoolID: v.SchoolID,
		CourseID: v.CourseID,
		ParentID: v.ParentID,
		Column5:  data,
	}))
}

func (t *transaction) Directories(school, course, parent string, n int, after string) ([]resources.Directory, error) {
	return t.DirectoriesFiltered(school, course, parent, n, after, true)
}

func (t *transaction) DirectoriesFiltered(school, course, parent string, n int, after string, includeDisabled bool) ([]resources.Directory, error) {
	rows, err := t.q.ListDirectoriesFiltered(t.ctx, db.ListDirectoriesFilteredParams{
		SchoolID: school,
		Column2:  course,
		ParentID: parent,
		Column4:  after,
		Limit:    int32(n),
		Column6:  includeDisabled,
	})
	return decodeMany[resources.Directory](rows, err)
}

func (t *transaction) CourseDirectories(school, course string, limit int) ([]resources.Directory, error) {
	rows, err := t.q.ListCourseDirectories(t.ctx, db.ListCourseDirectoriesParams{
		SchoolID: school,
		CourseID: course,
		Limit:    int32(limit),
	})
	return decodeMany[resources.Directory](rows, err)
}

func (t *transaction) Package(id string) (resources.PackageRecord, error) {
	raw, err := t.q.GetPackage(t.ctx, id)
	return decodeOne[resources.PackageRecord](raw, err)
}

func (t *transaction) SavePackage(v resources.PackageRecord) error {
	data, err := json.Marshal(v)
	if err != nil {
		return resources.ErrInput
	}
	return safe(t.q.InsertPackage(t.ctx, db.InsertPackageParams{
		ID:        v.Package.ID,
		ExpiresAt: pgTime(v.Package.ExpiresAt),
		Column3:   data,
	}))
}

func (t *transaction) Request(id string) (resources.RequestRecord, error) {
	raw, err := t.q.GetRequest(t.ctx, id)
	return decodeOne[resources.RequestRecord](raw, err)
}

func (t *transaction) SaveRequest(v resources.RequestRecord) error {
	data, err := json.Marshal(v)
	if err != nil {
		return resources.ErrInput
	}
	return safe(t.q.UpsertRequest(t.ctx, db.UpsertRequestParams{
		ID:         v.Receipt.ID,
		ResourceID: v.ResourceID,
		Column3:    data,
	}))
}

func (t *transaction) Job(id string) (resources.Job, error) {
	raw, err := t.q.GetJob(t.ctx, id)
	return decodeOne[resources.Job](raw, err)
}

func (t *transaction) FailedCleanupJob(resourceID string) (resources.Job, error) {
	raw, err := t.q.GetFailedCleanupJob(t.ctx, resourceID)
	return decodeOne[resources.Job](raw, err)
}

func (t *transaction) SaveJob(v resources.Job) error {
	data, err := json.Marshal(v)
	if err != nil {
		return resources.ErrInput
	}
	return safe(t.q.UpsertJob(t.ctx, db.UpsertJobParams{
		ID:          v.ID,
		State:       v.State,
		AvailableAt: pgTime(v.AvailableAt),
		LeaseUntil:  pgTime(v.LeaseUntil),
		CompletedAt: pgNullableTimePtr(v.CompletedAt),
		Column6:     data,
	}))
}

func (t *transaction) Event(v resources.Event) error {
	auditData, err := json.Marshal(v)
	if err != nil {
		return resources.ErrInput
	}
	if err = t.q.InsertAudit(t.ctx, db.InsertAuditParams{
		ID:      v.ID,
		Column2: auditData,
	}); err != nil {
		return safe(err)
	}
	data, err := json.Marshal(map[string]any{"revision": v.Revision})
	if err != nil {
		return resources.ErrInput
	}
	subject := v.ResourceID
	if subject == "" {
		subject = v.ID
	}
	return t.saveEnvelope(resources.Envelope{
		SpecVersion: "1.0",
		ID:          v.ID,
		Source:      "resources",
		Type:        v.Type,
		Subject:     subject,
		Time:        v.Time,
		Data:        data,
	})
}

func (r *Repository) Claim(ctx context.Context, worker string, now time.Time, lease time.Duration) (resources.Job, error) {
	var out resources.Job
	err := r.Transaction(ctx, func(port resources.Transaction) error {
		t := port.(*transaction)
		raw, err := t.q.ClaimNextJob(t.ctx, pgTime(now))
		out, err = decodeOne[resources.Job](raw, err)
		if err != nil {
			return err
		}
		out.State = "working"
		out.Owner = worker
		out.Generation++
		out.Attempts++
		out.LeaseUntil = now.Add(lease)
		return t.SaveJob(out)
	})
	return out, err
}

// PrunePackages removes only expired selection snapshots, never business records or idempotency receipts.
func (r *Repository) PrunePackages(ctx context.Context, now time.Time, n int) error {
	if n < 1 || n > 1000 {
		return resources.ErrInput
	}
	return safe(db.New(r.Pool).PrunePackages(ctx, db.PrunePackagesParams{
		ExpiresAt: pgTime(now),
		Limit:     int32(n),
	}))
}

// PruneOutbox removes confirmed outbox envelopes older than before in bounded batches.
func (r *Repository) PruneOutbox(ctx context.Context, before time.Time, n int) (int64, error) {
	if before.IsZero() || n < 1 || n > 1000 {
		return 0, resources.ErrInput
	}
	pruned, err := db.New(r.Pool).PruneDeliveredOutbox(ctx, db.PruneDeliveredOutboxParams{
		Column1: pgTime(before),
		Column2: int32(n),
	})
	return pruned, safe(err)
}

// PruneJobs removes completed background jobs older than before in bounded batches.
func (r *Repository) PruneJobs(ctx context.Context, before time.Time, n int) (int64, error) {
	if before.IsZero() || n < 1 || n > 1000 {
		return 0, resources.ErrInput
	}
	rows, err := db.New(r.Pool).PruneJobs(ctx, db.PruneJobsParams{
		CompletedAt: pgTime(before),
		Limit:       int32(n),
	})
	return rows, safe(err)
}

// PruneSubmissionLimits removes expired per-owner rate-limit windows in bounded batches.
func (r *Repository) PruneSubmissionLimits(ctx context.Context, now time.Time, n int) (int64, error) {
	if now.IsZero() || n < 1 || n > 1000 {
		return 0, resources.ErrInput
	}
	rows, err := db.New(r.Pool).PruneSubmissionLimits(ctx, db.PruneSubmissionLimitsParams{
		Column1: pgTime(now),
		Limit:   int32(n),
	})
	return rows, safe(err)
}

// Ready verifies database connectivity and runtime schema/role isolation.
func (r *Repository) Ready(ctx context.Context) error {
	if r == nil || r.Pool == nil {
		return resources.ErrUnavailable
	}
	if _, err := db.New(r.Pool).Probe(ctx); err != nil {
		return safe(err)
	}
	return r.CheckRuntime(ctx)
}

// OperationalStats returns read-only queue, outbox lag, and capacity counters.
func (r *Repository) OperationalStats(ctx context.Context, now time.Time) (resources.OperationalStats, error) {
	row, err := db.New(r.Pool).OperationalStats(ctx)
	if err != nil {
		return resources.OperationalStats{}, safe(err)
	}
	out := resources.OperationalStats{
		Records:             int(row.Records),
		Operations:          int(row.Operations),
		PendingJobs:         int(row.PendingJobs),
		WorkingJobs:         int(row.WorkingJobs),
		FailedJobs:          int(row.FailedJobs),
		DoneJobs:            int(row.DoneJobs),
		PendingOutboxEvents: int(row.PendingOutboxEvents),
	}
	out.ActiveJobs = out.PendingJobs + out.WorkingJobs
	if row.OldestPendingOutbox.Valid {
		t := row.OldestPendingOutbox.Time.UTC()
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
	q := db.New(r.Pool)
	roleRow, err := q.CheckRuntimeRole(ctx)
	if err != nil || roleRow.Elevated || roleRow.OwnSchema || roleRow.ForeignAccess || roleRow.MigrationWritable {
		return resources.ErrDenied
	}
	for _, table := range []string{"audit", "replays", "category_revisions", "inbox_receipts", "upload_policy_revisions", "upload_purpose_revisions"} {
		priv, err := q.CheckTablePrivileges(ctx, "resources."+table)
		if err != nil || !priv.CanSelect || !priv.CanInsert || priv.CanChange {
			return resources.ErrDenied
		}
	}
	return nil
}

func (t *transaction) Requests(p resources.Principal, n int, after string) ([]resources.RequestRecord, error) {
	encoded, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListRequestsByReporter(t.ctx, db.ListRequestsByReporterParams{
		Column1: encoded,
		Column2: after,
		Limit:   int32(n),
	})
	return decodeMany[resources.RequestRecord](rows, err)
}

func (t *transaction) RequestScopes(p resources.Principal, ids []string) (map[string]string, error) {
	encoded, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.RequestScopesByReporter(t.ctx, db.RequestScopesByReporterParams{
		Column1: ids,
		Column2: encoded,
	})
	if err != nil {
		return nil, safe(err)
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		out[row.ID] = row.SchoolID
	}
	return out, nil
}

func (t *transaction) DeleteDraftRecord(v resources.Record) error {
	linked, err := t.q.HasLinkedDraftArtifacts(t.ctx, v.ID)
	if err != nil {
		return safe(err)
	}
	if linked {
		return resources.ErrConflict
	}
	tombstone := v
	tombstone.Revision++
	tombstone.State = "draft"
	tombstone.ActiveID = ""
	tombstone.ProposalID = ""
	if err = t.saveDiscovery(tombstone); err != nil {
		return err
	}
	if err = t.q.DeleteJobsByResource(t.ctx, v.ID); err != nil {
		return safe(err)
	}
	if err = t.q.DeleteVersionsByResource(t.ctx, v.ID); err != nil {
		return safe(err)
	}
	n, err := t.q.DeleteRecordByID(t.ctx, v.ID)
	if err != nil {
		return safe(err)
	}
	if n == 0 {
		return resources.ErrNotFound
	}
	return nil
}

func (t *transaction) DeletedRecordSchool(id string) (string, error) {
	school, err := t.q.DeletedRecordSchool(t.ctx, id)
	return school, safe(err)
}

func (t *transaction) RetainsSource(mediaVersionID string) (bool, error) {
	keep, err := t.q.RetainsSource(t.ctx, mediaVersionID)
	return keep, safe(err)
}
