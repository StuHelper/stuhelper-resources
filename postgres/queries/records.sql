-- name: AdvisoryLock :exec
SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0));

-- name: InsertDefaultCategory :execrows
INSERT INTO resources.categories (id, revision, enabled, data)
VALUES ($1, 1, true, $2::jsonb)
ON CONFLICT (id) DO NOTHING;

-- name: InsertCategoryRevision :exec
INSERT INTO resources.category_revisions (id, revision, data)
VALUES ($1, $2, $3::jsonb);

-- name: UpsertCategory :exec
INSERT INTO resources.categories (id, revision, enabled, data)
VALUES ($1, $2, $3, $4::jsonb)
ON CONFLICT (id) DO UPDATE
SET revision = excluded.revision, enabled = excluded.enabled, data = excluded.data;

-- name: GetCategory :one
SELECT data FROM resources.categories WHERE id = $1;

-- name: GetCategoryRevision :one
SELECT data FROM resources.category_revisions WHERE id = $1 AND revision = $2;

-- name: ListCategories :many
SELECT data FROM resources.categories
WHERE ($2::boolean OR enabled)
 AND ($1::text = '' OR EXISTS(SELECT 1 FROM resources.categories c WHERE c.id = $1::text AND ((resources.categories.data->>'order')::int, resources.categories.id COLLATE "C") > ((c.data->>'order')::int, c.id COLLATE "C"))
      OR (NOT EXISTS(SELECT 1 FROM resources.categories c WHERE c.id = $1::text) AND id COLLATE "C" > $1::text))
ORDER BY (data->>'order')::int ASC, id COLLATE "C" ASC
LIMIT $3;

-- name: GetRecord :one
SELECT data FROM resources.records WHERE id = $1;

-- name: UpsertRecord :exec
INSERT INTO resources.records (id, owner_key, school_id, state, active_id, proposal_id, data, query_changed_at)
VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, clock_timestamp())
ON CONFLICT (id) DO UPDATE
SET state = excluded.state, active_id = excluded.active_id, proposal_id = excluded.proposal_id,
 data = CASE WHEN records.data ? 'closed_uploader'
   THEN excluded.data || jsonb_build_object('closed_uploader', records.data->'closed_uploader')
   ELSE excluded.data END, query_changed_at = clock_timestamp();

-- name: GetVersion :one
SELECT data FROM resources.versions WHERE id = $1;

-- name: UpsertVersion :exec
INSERT INTO resources.versions (id, resource_id, number, data)
VALUES ($1, $2, $3, $4::jsonb)
ON CONFLICT (id) DO UPDATE SET data = excluded.data;

-- name: ListRecords :many
SELECT r.data FROM resources.records r
JOIN resources.versions v ON v.id = CASE WHEN $1::boolean THEN coalesce(nullif(r.proposal_id, ''), r.active_id) ELSE r.active_id END
WHERE r.id COLLATE "C" > $2::text
 AND ($3::text = '' OR r.school_id = $3::text)
 AND ($4::text = '' OR r.owner_key = $4::text)
 AND ($1::boolean OR r.state = 'published')
 AND ($5::text = '' OR v.data->'Version'->'metadata'->'associations'->>'course_id' = $5::text)
 AND ($6::text = '' OR v.data->'Version'->'metadata'->>'category_id' = $6::text)
 AND ($7::text = '' OR v.data->'Version'->'metadata'->>'directory_id' = $7::text)
 AND ($8::text = '' OR strpos(lower(v.data->'Version'->'metadata'->>'title'), lower($8::text)) > 0)
 AND coalesce(v.data->'Version'->'metadata'->'attributes', '{}'::jsonb) @> $9::jsonb
 AND ($10::text = '' OR v.data->'Version'->'metadata'->'associations'->>'teacher_id' = $10::text)
 AND ($11::text = '' OR v.data->'Version'->'metadata'->'associations'->>'term_id' = $11::text)
 AND ($12::text = '' OR coalesce(v.data->'Version'->'metadata'->'tags', '[]'::jsonb) @> jsonb_build_array($12::text))
 AND ($13::text = '' OR v.data->'Version'->'metadata'->>'access' = $13::text)
ORDER BY r.id COLLATE "C"
LIMIT $14;

-- name: GetCounterTotals :one
SELECT
 COALESCE(sum(delta) FILTER (WHERE name = 'records'), 0)::bigint AS records,
 COALESCE(sum(delta) FILTER (WHERE name = 'replays'), 0)::bigint AS replays,
 COALESCE(sum(delta) FILTER (WHERE name = 'active_jobs'), 0)::bigint AS active_jobs
FROM resources.counter_shards;

-- name: GetReplay :one
SELECT data FROM resources.replays WHERE key = $1;

-- name: InsertReplay :exec
INSERT INTO resources.replays (key, data) VALUES ($1, $2::jsonb);

-- name: GetDirectory :one
SELECT data FROM resources.directories WHERE id = $1;

-- name: UpsertDirectory :exec
INSERT INTO resources.directories (id, school_id, course_id, parent_id, data)
VALUES ($1, $2, $3, $4, $5::jsonb)
ON CONFLICT (id) DO UPDATE SET parent_id = excluded.parent_id, data = excluded.data;

-- name: ListDirectoriesFiltered :many
SELECT data FROM resources.directories
WHERE school_id = $1 AND ($2::text = '' OR course_id = $2::text) AND parent_id = $3
 AND ($6::boolean OR COALESCE((data->>'enabled')::boolean, false))
 AND id COLLATE "C" > $4::text
ORDER BY id COLLATE "C"
LIMIT $5;

-- name: ListCourseDirectories :many
SELECT data FROM resources.directories
WHERE school_id = $1 AND course_id = $2
ORDER BY id COLLATE "C"
LIMIT $3;

-- name: GetCategoriesRevision :one
SELECT
 count(*)::bigint AS count,
 COALESCE(sum(COALESCE((data->>'revision')::bigint, 0)), 0)::bigint AS revision_sum,
 COALESCE(bit_xor(hashtextextended(id || ':' || COALESCE(data->>'revision', '0') || ':' || COALESCE(data->>'enabled', 'false'), 0)), 0)::bigint AS digest
FROM resources.categories;

-- name: GetDirectoriesRevision :one
SELECT
 count(*)::bigint AS count,
 COALESCE(sum(COALESCE((data->>'revision')::bigint, 0)), 0)::bigint AS revision_sum,
 COALESCE(bit_xor(hashtextextended(id || ':' || COALESCE(data->>'revision', '0') || ':' || COALESCE(data->>'enabled', 'false') || ':' || parent_id, 0)), 0)::bigint AS digest
FROM resources.directories
WHERE school_id = $1 AND (course_id = $2 OR course_id = '');

-- name: GetPackage :one
SELECT data FROM resources.packages WHERE id = $1;

-- name: InsertPackage :exec
INSERT INTO resources.packages (id, expires_at, data) VALUES ($1, $2, $3::jsonb);

-- name: GetRequest :one
SELECT data FROM resources.requests WHERE id = $1;

-- name: UpsertRequest :exec
INSERT INTO resources.requests (id, resource_id, data)
VALUES ($1, $2, $3::jsonb)
ON CONFLICT (id) DO UPDATE SET data = excluded.data;

-- name: ListRequestsByReporter :many
SELECT data FROM resources.requests
WHERE data->'Reporter' = $1::jsonb AND id COLLATE "C" > $2::text
ORDER BY id COLLATE "C"
LIMIT $3;

-- name: RequestScopesByReporter :many
SELECT q.id, r.school_id
FROM resources.requests q
JOIN resources.records r ON r.id = q.resource_id
WHERE q.id = ANY($1::text[]) AND q.data->'Reporter' = $2::jsonb;

-- name: GetJob :one
SELECT data FROM resources.jobs WHERE id = $1;

-- name: GetFailedCleanupJob :one
SELECT data FROM resources.jobs
WHERE data->>'ResourceID' = $1::text AND data->>'Kind' IN ('release','retire_publication','review_withdrawal') AND state = 'failed'
ORDER BY available_at, id
LIMIT 1;

-- name: UpsertJob :exec
INSERT INTO resources.jobs (id, state, available_at, lease_until, completed_at, data)
VALUES ($1, $2, $3, $4, $5, $6::jsonb)
ON CONFLICT (id) DO UPDATE
SET state = excluded.state, available_at = excluded.available_at, lease_until = excluded.lease_until, completed_at = excluded.completed_at, data = excluded.data;

-- name: ClaimNextJob :one
SELECT data FROM resources.jobs
WHERE (state = 'pending' AND available_at <= $1) OR (state = 'working' AND lease_until <= $1)
ORDER BY available_at, id
LIMIT 1
FOR UPDATE SKIP LOCKED;

-- name: InsertAudit :exec
INSERT INTO resources.audit (id, result, data) VALUES ($1, 'success', $2::jsonb);

-- name: PrunePackages :exec
DELETE FROM resources.packages p
WHERE p.id IN (SELECT pk.id FROM resources.packages pk WHERE pk.expires_at < $1 ORDER BY pk.expires_at LIMIT $2);

-- name: PruneJobs :execrows
DELETE FROM resources.jobs j
WHERE j.id IN (SELECT jb.id FROM resources.jobs jb WHERE jb.state = 'done' AND jb.completed_at < $1 ORDER BY jb.completed_at, jb.id LIMIT $2 FOR UPDATE SKIP LOCKED);

-- name: PruneSubmissionLimits :execrows
DELETE FROM resources.submission_limits sl
WHERE sl.owner_key IN (SELECT s2.owner_key FROM resources.submission_limits s2 WHERE s2.started_at <= $1::timestamptz - interval '1 minute' ORDER BY s2.started_at, s2.owner_key LIMIT $2 FOR UPDATE SKIP LOCKED);

-- name: HasLinkedDraftArtifacts :one
SELECT (
 EXISTS(SELECT 1 FROM resources.requests rq WHERE rq.resource_id = $1)
 OR EXISTS(SELECT 1 FROM resources.grants g WHERE g.resource_id = $1)
 OR EXISTS(SELECT 1 FROM resources.purchases p WHERE p.resource_id = $1)
 OR EXISTS(SELECT 1 FROM resources.jobs j WHERE j.data->>'ResourceID' = $1 AND j.data->>'Kind' IN ('publish','release','review_withdrawal') AND j.state <> 'done')
)::boolean AS linked;

-- name: DeleteJobsByResource :exec
DELETE FROM resources.jobs WHERE data->>'ResourceID' = $1::text;

-- name: DeleteVersionsByResource :exec
DELETE FROM resources.versions WHERE resource_id = $1;

-- name: DeleteRecordByID :execrows
DELETE FROM resources.records WHERE id = $1;

-- name: DeletedRecordSchool :one
SELECT (data->>'school_id')::text AS school_id
FROM resources.discovery_history
WHERE id = $1
ORDER BY revision DESC
LIMIT 1;

-- name: RetainsSource :one
SELECT EXISTS (
 SELECT 1 FROM resources.versions v JOIN resources.records r ON r.id = v.resource_id
 WHERE (v.data->'Version'->'file'->>'version_id' = $1::text
        OR v.data->'Version'->'files' @> jsonb_build_array(jsonb_build_object('version_id', $1::text)))
   AND r.proposal_id = v.id
   AND v.data->'Version'->>'state' IN ('draft','pending','preparing')
   AND (v.data->>'RetainAttachments' = 'true'
        OR (v.data->'Version'->>'state' IN ('pending','preparing')
            AND (r.state = 'blocked' OR COALESCE((v.data->>'RestoreRevision')::bigint, 0) > 0)))
)::boolean AS retain;

-- name: RecordsByIDs :many
SELECT data FROM resources.records WHERE id = ANY($1::text[]);

-- name: VersionsByIDs :many
SELECT data FROM resources.versions WHERE id = ANY($1::text[]);

-- name: OwnResourceSummary :one
SELECT jsonb_build_object(
 'resource_count', count(*),
 'published_count', count(*) FILTER (WHERE r.state = 'published')
)::jsonb AS summary
FROM resources.records r
JOIN resources.versions v ON v.id = COALESCE(NULLIF(r.proposal_id, ''), r.active_id)
WHERE r.owner_key = $1;

-- name: DuplicateResources :many
SELECT jsonb_build_object(
 'id', r.id,
 'version_id', v.id,
 'title', v.data->'Version'->'metadata'->>'title',
 'category_id', v.data->'Version'->'metadata'->>'category_id',
 'access', v.data->'Version'->'metadata'->>'access',
 'filename', matched.file->>'filename',
 'size', (matched.file->>'size')::bigint,
 'owned', r.owner_key = $4::text,
 'created_at', (v.data->'Version'->>'created_at')::timestamptz
)::jsonb AS item
FROM resources.records r
JOIN resources.versions v ON v.id = r.active_id
CROSS JOIN LATERAL (
 SELECT file FROM jsonb_array_elements(COALESCE(v.data->'Version'->'files', jsonb_build_array(v.data->'Version'->'file')))
  WITH ORDINALITY AS attachment(file, position)
 WHERE file->>'sha256' = $2::text
 ORDER BY position
 LIMIT 1
) matched
WHERE r.school_id = $1::text
 AND r.state = 'published'
 AND v.data->'Version'->>'state' = 'published'
 AND v.data->'Version'->'metadata'->'associations'->>'school_id' = $1::text
 AND (v.data->'Version'->'file'->>'sha256' = $2::text
      OR v.data->'Version'->'files' @> jsonb_build_array(jsonb_build_object('sha256', $2::text)))
 AND v.data->'Version'->'metadata'->'associations'->>'course_id' = ANY($3::text[])
ORDER BY (v.data->'Version'->>'created_at')::timestamptz DESC, r.id COLLATE "C" DESC
LIMIT $5;
