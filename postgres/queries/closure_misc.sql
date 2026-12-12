-- name: CheckRuntimeRole :one
SELECT
 (rolsuper OR rolcreatedb OR rolcreaterole OR rolbypassrls)::boolean AS elevated,
 EXISTS(SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = 'resources' AND nspowner = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = current_user))::boolean AS own_schema,
 EXISTS(SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname NOT IN ('resources', 'public', 'information_schema') AND nspname NOT LIKE 'pg_%' AND has_schema_privilege(current_user, oid, 'USAGE'))::boolean AS foreign_access,
 (has_any_column_privilege(current_user, 'resources.goose_db_version', 'INSERT,UPDATE')
  OR has_table_privilege(current_user, 'resources.goose_db_version', 'INSERT,UPDATE,DELETE,TRUNCATE')
  OR has_any_column_privilege(current_user, 'resources.schema_migration_checksums', 'INSERT,UPDATE')
  OR has_table_privilege(current_user, 'resources.schema_migration_checksums', 'INSERT,UPDATE,DELETE,TRUNCATE'))::boolean AS migration_writable
FROM pg_catalog.pg_roles
WHERE rolname = current_user;

-- name: CheckTablePrivileges :one
SELECT
 has_table_privilege($1::text, 'SELECT')::boolean AS can_select,
 has_table_privilege($1::text, 'INSERT')::boolean AS can_insert,
 has_table_privilege($1::text, 'UPDATE,DELETE')::boolean AS can_change;

-- name: Probe :one
SELECT 1::integer AS ok;

-- name: InsertClosedOwner :exec
INSERT INTO resources.closed_owners (owner_key, closure_id)
VALUES ($1, $2)
ON CONFLICT (owner_key) DO NOTHING;

-- name: GetClosedOwnerClosureID :one
SELECT closure_id FROM resources.closed_owners WHERE owner_key = $1;

-- name: ClosedOwnerExists :one
SELECT EXISTS(SELECT 1 FROM resources.closed_owners WHERE owner_key = $1)::boolean AS closed;

-- name: CheckClosedOwnerAndNewRecord :one
SELECT
 EXISTS(SELECT 1 FROM resources.closed_owners co WHERE co.owner_key = $1)::boolean AS closed,
 (NOT EXISTS(SELECT 1 FROM resources.records r WHERE r.id = $2))::boolean AS new_record;

-- name: ClosedOwnersByKeys :many
SELECT owner_key FROM resources.closed_owners WHERE owner_key = ANY($1::text[]);

-- name: MarkClosureCompleted :exec
SELECT resources.mark_closure_completed($1::text, $2::text, $3::timestamptz);

-- name: PruneClosureMarkers :one
SELECT resources.prune_closure_markers($1::integer)::bigint AS pruned;

-- name: PurgeTransferredComplaint :exec
SELECT resources.purge_transferred_complaint($1::text);

-- name: LimitSubmission :one
INSERT INTO resources.submission_limits (owner_key, started_at, used)
VALUES ($1, $2, 1)
ON CONFLICT (owner_key) DO UPDATE
SET started_at = CASE WHEN resources.submission_limits.started_at <= $2::timestamptz - interval '1 minute' THEN $2::timestamptz ELSE resources.submission_limits.started_at END,
    used = CASE WHEN resources.submission_limits.started_at <= $2::timestamptz - interval '1 minute' THEN 1 ELSE resources.submission_limits.used + 1 END
WHERE resources.submission_limits.started_at <= $2::timestamptz - interval '1 minute' OR resources.submission_limits.used < 10
RETURNING used;

-- name: GetListCursorKey :one
SELECT key FROM resources.list_cursor_key WHERE singleton;

-- name: OwnedReferences :many
SELECT requested.id::text AS id
FROM unnest($2::text[]) requested(id)
WHERE EXISTS(
 SELECT 1 FROM resources.records r
 JOIN resources.versions v ON v.resource_id = r.id
 WHERE r.owner_key = $1::text
   AND requested.id IN (
    v.data->'Version'->'metadata'->'associations'->>'school_id',
    v.data->'Version'->'metadata'->'associations'->>'course_id',
    v.data->'Version'->'metadata'->'associations'->>'term_id',
    v.data->'Version'->'metadata'->'associations'->>'offering_id',
    v.data->'Version'->'metadata'->'associations'->>'teacher_id'
   )
)
ORDER BY requested.id COLLATE "C";

-- name: GetUploadPolicy :one
SELECT data FROM resources.upload_policy_revisions ORDER BY revision DESC LIMIT 1;

-- name: InsertUploadPolicy :exec
INSERT INTO resources.upload_policy_revisions (revision, data) VALUES ($1, $2::jsonb);

-- name: GetUploadPurpose :one
SELECT data FROM resources.upload_purpose_revisions
WHERE school_id = $1 AND access = $2
ORDER BY revision DESC
LIMIT 1;

-- name: InsertUploadPurpose :exec
INSERT INTO resources.upload_purpose_revisions (school_id, access, revision, data)
VALUES ($1, $2, $3, $4::jsonb);

-- name: CloseUploader :exec
UPDATE resources.records
SET data = jsonb_set(data, '{closed_uploader}', to_jsonb(sqlc.arg(label)::text)), query_changed_at=clock_timestamp()
WHERE owner_key=sqlc.arg(owner_key) AND NOT (data ? 'closed_uploader');

-- name: ClearOriginalAttribution :exec
UPDATE resources.versions v
SET data = v.data #- '{Version,metadata,origin,author}' #- '{Version,metadata,origin,source}'
FROM resources.records r
WHERE r.owner_key=$1 AND r.id=v.resource_id
 AND v.data #>> '{Version,metadata,origin,kind}'='original'
 AND (v.data #> '{Version,metadata,origin}') ?| ARRAY['source','author'];
