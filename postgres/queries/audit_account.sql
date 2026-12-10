-- name: GetAuditRetentionEpoch :one
SELECT revision FROM resources.audit_retention WHERE singleton;

-- name: ReadAudit :many
SELECT id::text, audit_actor, audit_target, audit_action, audit_school, audit_group, reason, result, audit_time
FROM resources.audit a
WHERE pg_visible_in_snapshot(recorded_xid, $1::pg_snapshot)
 AND EXISTS(
  SELECT 1 FROM jsonb_to_recordset($2::jsonb) s(school text, "group" text, module text)
  WHERE (s.school = '*' OR s.school = a.audit_school)
    AND (s."group" = '*' OR s."group" = a.audit_group)
    AND s.module IN ('*', 'resources')
 )
 AND ($3::text = '' OR audit_actor = $3::text)
 AND ($4::text = '' OR audit_target = $4::text)
 AND ($5::text = '' OR audit_action = $5::text)
 AND ($6::timestamptz IS NULL OR audit_time >= $6::timestamptz)
 AND audit_time < $7::timestamptz
 AND ($8::timestamptz IS NULL OR (audit_time, 'resources' COLLATE "C", id::text COLLATE "C") < ($8::timestamptz, $9::text COLLATE "C", $10::text COLLATE "C"))
ORDER BY audit_time DESC, id::text COLLATE "C" DESC
LIMIT $11;

-- name: ReadAccount :many
WITH records AS (
 SELECT 'resources:upload:' || r.id AS id, r.school_id AS school, '*'::text AS grp,
  r.query_changed_at AS changed, true AS current,
  jsonb_build_object('kind', 'upload', 'resource_id', r.id, 'state', r.state) AS fields, ''::text AS sensitive
 FROM resources.records r WHERE r.owner_key = $1::text
 UNION ALL
 SELECT 'resources:grant:' || g.id, r.school_id, '*', g.query_changed_at,
  COALESCE(g.data->'Grant'->>'revoked', 'false') <> 'true' AND (g.data->'Grant'->>'expires_at' IS NULL OR (g.data->'Grant'->>'expires_at')::timestamptz > now()),
  jsonb_build_object('kind', 'grant', 'resource_id', r.id, 'revoked', g.data->'Grant'->>'revoked', 'expires_at', g.data->'Grant'->>'expires_at'), ''
 FROM resources.grants g JOIN resources.records r ON r.id = g.resource_id WHERE g.subject_key = $1::text
 UNION ALL
 SELECT 'resources:unlock:' || p.id, r.school_id, '*', p.query_changed_at, p.data->>'revoked' = 'false',
  jsonb_build_object('kind', 'unlock', 'resource_id', r.id, 'order_id', p.id, 'revoked', p.data->>'revoked'), ''
 FROM resources.purchases p JOIN resources.records r ON r.id = p.resource_id WHERE p.owner_key = $1::text
)
SELECT id::text, school::text, grp::text, changed::timestamptz, current::boolean, fields::jsonb, sensitive::text
FROM records
WHERE id COLLATE "C" > $2::text COLLATE "C"
 AND EXISTS (SELECT 1 FROM jsonb_array_elements($3::jsonb) s WHERE (s->>'school' = '*' OR s->>'school' = school) AND (s->>'group' = '*' OR s->>'group' = grp))
 AND $4::text = 'resources' AND $1::text <> '' AND $6::jsonb IS NOT NULL
ORDER BY id COLLATE "C"
LIMIT $5;
