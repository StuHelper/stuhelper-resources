-- name: InsertDiscoveryHistory :exec
INSERT INTO resources.discovery_history (id, revision, data) VALUES ($1, $2, $3::jsonb);

-- name: TransactionTimestamp :one
SELECT transaction_timestamp()::timestamptz AS ts;

-- name: DiscoveryCurrent :many
SELECT h.data
FROM resources.records r
JOIN resources.versions v ON v.id = r.active_id
JOIN resources.discovery_history h ON h.id = r.id AND h.revision = (r.data->>'Revision')::bigint
WHERE r.id = ANY($1::text[])
 AND r.state = 'published'
 AND v.data->'Version'->>'state' = 'published'
 AND COALESCE(v.data->>'ReferenceID', '') <> ''
 AND (h.data->>'visible')::boolean
ORDER BY r.id COLLATE "C";

-- name: GetDiscoveryRetentionEpoch :one
SELECT revision FROM resources.discovery_retention WHERE singleton;

-- name: CurrentSnapshot :one
SELECT pg_current_snapshot()::text AS snapshot;

-- name: DiscoverySnapshotPage :many
SELECT data
FROM (
 SELECT DISTINCT ON (id COLLATE "C") id, data
 FROM resources.discovery_history
 WHERE id COLLATE "C" > $2::text COLLATE "C"
   AND pg_visible_in_snapshot(recorded_xid, $1::pg_snapshot)
 ORDER BY id COLLATE "C", revision DESC
) latest
ORDER BY id COLLATE "C"
LIMIT $3;

-- name: MaintainDiscoveryHistory :exec
SELECT resources.maintain_discovery_history($1::integer);

-- name: ClaimDiscoveryRetirements :many
SELECT object_id::text, object_revision::bigint, already_sealed::boolean
FROM resources.claim_discovery_retirements($1::integer);

-- name: SealDiscoveryRetirement :one
SELECT resources.seal_discovery_retirement($1::text, $2::bigint)::boolean AS sealed;

-- name: AckDiscoveryRetirement :exec
SELECT resources.ack_discovery_retirement($1::text, $2::bigint);

-- name: CurrentDiscoveryRevision :one
SELECT revision FROM resources.discovery_history WHERE id = $1 ORDER BY revision DESC LIMIT 1;
