-- name: GetGrant :one
SELECT data FROM resources.grants WHERE resource_id = $1 AND subject_key = $2;

-- name: GetGrantByID :one
SELECT data FROM resources.grants WHERE id = $1;

-- name: ListGrants :many
SELECT data FROM resources.grants
WHERE resource_id = $1 AND id COLLATE "C" > $2::text
ORDER BY id COLLATE "C"
LIMIT $3;

-- name: UpsertGrant :exec
INSERT INTO resources.grants (id, resource_id, subject_key, data, query_changed_at)
VALUES ($1, $2, $3, $4::jsonb, clock_timestamp())
ON CONFLICT (id) DO UPDATE SET data = excluded.data, query_changed_at = clock_timestamp();

-- name: GetCoverage :one
SELECT data FROM resources.coverage WHERE id = $1;

-- name: ListCoverages :many
SELECT data FROM resources.coverage
WHERE id COLLATE "C" > $1::text COLLATE "C"
ORDER BY id COLLATE "C"
LIMIT $2;

-- name: UpsertCoverage :exec
INSERT INTO resources.coverage (id, data)
VALUES ($1, $2::jsonb)
ON CONFLICT (id) DO UPDATE SET data = excluded.data;

-- name: GetPurchase :one
SELECT data FROM resources.purchases WHERE id = $1;

-- name: UpsertPurchase :exec
INSERT INTO resources.purchases (id, owner_key, resource_id, data)
VALUES ($1, $2, $3, $4::jsonb)
ON CONFLICT (id) DO UPDATE SET data = excluded.data, query_changed_at = clock_timestamp();

-- name: GetMembership :one
SELECT data FROM resources.memberships WHERE owner_key = $1 AND plan_id = $2;

-- name: UpsertMembership :exec
INSERT INTO resources.memberships (owner_key, plan_id, data)
VALUES ($1, $2, $3::jsonb)
ON CONFLICT (owner_key, plan_id) DO UPDATE SET data = excluded.data;

-- name: CheckRights :one
SELECT
 EXISTS(SELECT 1 FROM resources.purchases WHERE owner_key = $1::text AND resource_id = $2::text AND data->>'revoked' = 'false')::boolean AS purchased,
 EXISTS(
  SELECT 1 FROM resources.memberships m
  JOIN resources.coverage c ON c.id = m.plan_id
  CROSS JOIN LATERAL jsonb_array_elements(c.data->'rules') rule
  WHERE m.owner_key = $1::text
    AND (m.data->>'valid_from')::timestamptz <= $6::timestamptz
    AND (m.data->>'valid_until')::timestamptz > $6::timestamptz
    AND rule->>'school_id' = $3::text
    AND (COALESCE(rule->>'directory_id', '') = '' OR rule->>'directory_id' = $4::text)
    AND (COALESCE(rule->>'category_id', '') = '' OR rule->>'category_id' = $5::text)
 )::boolean AS member;

-- name: EntitledSchools :many
SELECT r.school_id FROM resources.records r
WHERE r.active_id <> '' AND (
 (r.state IN ('published','unlisted') AND EXISTS(SELECT 1 FROM resources.purchases p WHERE p.owner_key = $1::text AND p.resource_id = r.id AND p.data->>'revoked' = 'false'))
 OR
 (r.state = 'published' AND EXISTS(SELECT 1 FROM resources.grants g WHERE g.subject_key = $1::text AND g.resource_id = r.id AND COALESCE(g.data->'Grant'->>'revoked', 'false') <> 'true' AND (g.data->'Grant'->>'expires_at' IS NULL OR (g.data->'Grant'->>'expires_at')::timestamptz > $2::timestamptz)))
)
GROUP BY r.school_id
ORDER BY r.school_id COLLATE "C";

-- name: AccessFactsBatch :many
SELECT
 t.resource_id::text AS resource_id,
 COALESCE(g.data, 'null'::jsonb)::jsonb AS grant_data,
 EXISTS(SELECT 1 FROM resources.purchases p WHERE p.owner_key = $1::text AND p.resource_id = t.resource_id AND p.data->>'revoked' = 'false')::boolean AS purchased,
 EXISTS(
  SELECT 1 FROM resources.memberships mb
  JOIN resources.coverage c ON c.id = mb.plan_id
  CROSS JOIN LATERAL jsonb_array_elements(c.data->'rules') rule
  WHERE mb.owner_key = $1::text
    AND (mb.data->>'valid_from')::timestamptz <= $2::timestamptz
    AND (mb.data->>'valid_until')::timestamptz > $2::timestamptz
    AND rule->>'school_id' = t.school_id
    AND (COALESCE(rule->>'directory_id', '') = '' OR rule->>'directory_id' = t.directory_id)
    AND (COALESCE(rule->>'category_id', '') = '' OR rule->>'category_id' = t.category_id)
 )::boolean AS member
FROM jsonb_to_recordset($3::jsonb) AS t(resource_id text, school_id text, directory_id text, category_id text)
LEFT JOIN resources.grants g ON g.resource_id = t.resource_id AND g.subject_key = $1::text;
