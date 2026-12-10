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
 (SELECT count(*) FROM resources.outbox_events WHERE status <> 'delivered' AND sent_at IS NULL)::bigint AS pending_outbox_events,
 (SELECT min(COALESCE(NULLIF(payload->>'time', '')::timestamptz, created_at)) FROM resources.outbox_events WHERE status <> 'delivered' AND sent_at IS NULL)::timestamptz AS oldest_pending_outbox;
