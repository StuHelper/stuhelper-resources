-- name: PendingOutbox :many
SELECT e.payload
FROM resources.outbox_events AS e
WHERE e.sent_at IS NULL
 AND (
  (e.status = 'pending' AND e.next_attempt_at <= clock_timestamp())
  OR (e.status = 'delivering' AND e.lease_until IS NOT NULL AND e.lease_until <= clock_timestamp())
 )
 AND NOT (e.aggregate_id = ANY(COALESCE($2::text[], ARRAY[]::text[])))
 AND NOT EXISTS (
  SELECT 1
  FROM resources.outbox_events AS prior
  WHERE prior.aggregate_id = e.aggregate_id
   AND prior.seq < e.seq
   AND prior.status IN ('pending', 'delivering', 'dead_letter')
   AND NOT (
    (prior.status = 'pending' AND prior.next_attempt_at <= clock_timestamp())
    OR (prior.status = 'delivering' AND prior.lease_until IS NOT NULL AND prior.lease_until <= clock_timestamp())
   )
 )
ORDER BY e.seq ASC
LIMIT $1;

-- name: ConfirmOutbox :execrows
UPDATE resources.outbox_events
SET status = 'delivered',
 sent_at = COALESCE(sent_at, now()),
 lease_owner = NULL,
 lease_until = NULL
WHERE (payload->>'id' = $1::text OR id::text = $1::text)
 AND (status <> 'delivering' OR lease_until IS NULL OR lease_until <= clock_timestamp());

-- name: NotifyOutboxChannel :exec
SELECT pg_notify($1::text, '');

-- name: PruneDeliveredOutbox :one
SELECT resources.prune_delivered_outbox($1::timestamptz, $2::integer)::bigint AS pruned;

-- name: OperationalStats :one
SELECT
 (SELECT count(*) FROM resources.records)::bigint AS records,
 (SELECT count(*) FROM resources.replays)::bigint AS operations,
 (SELECT count(*) FROM resources.jobs WHERE state = 'pending')::bigint AS pending_jobs,
 (SELECT count(*) FROM resources.jobs WHERE state = 'working')::bigint AS working_jobs,
 (SELECT count(*) FROM resources.jobs WHERE state = 'failed')::bigint AS failed_jobs,
 (SELECT count(*) FROM resources.jobs WHERE state = 'done')::bigint AS done_jobs,
 (SELECT count(*) FROM resources.outbox_events WHERE status <> 'delivered' AND sent_at IS NULL)::bigint AS pending_outbox,
 (SELECT min(COALESCE(NULLIF(payload->>'time', '')::timestamptz, created_at)) FROM resources.outbox_events WHERE status <> 'delivered' AND sent_at IS NULL)::timestamptz AS oldest_pending_outbox;
