-- +goose Up
SET LOCAL TRANSACTION ISOLATION LEVEL READ COMMITTED;
LOCK TABLE resources.outbox IN ACCESS EXCLUSIVE MODE;

CREATE TABLE IF NOT EXISTS resources.outbox_events (
 seq bigint GENERATED ALWAYS AS IDENTITY UNIQUE NOT NULL,
 id uuid PRIMARY KEY DEFAULT pg_catalog.uuidv7(),
 topic text NOT NULL,
 aggregate_id text NOT NULL,
 revision bigint NOT NULL CHECK (revision > 0),
 payload jsonb NOT NULL,
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','delivering','delivered','dead_letter')),
 attempts integer NOT NULL DEFAULT 0,
 first_failed_at timestamptz,
 next_attempt_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 lease_owner text,
 lease_until timestamptz,
 sent_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX IF NOT EXISTS outbox_ready ON resources.outbox_events (next_attempt_at, seq) WHERE status IN ('pending','delivering');
CREATE INDEX IF NOT EXISTS outbox_aggregate_order ON resources.outbox_events (aggregate_id, seq) WHERE status IN ('pending','delivering','dead_letter');
CREATE INDEX IF NOT EXISTS resources_outbox_events_envelope_id ON resources.outbox_events ((payload->>'id'));
CREATE INDEX IF NOT EXISTS resources_outbox_events_sent ON resources.outbox_events (sent_at) WHERE sent_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS discovery_outbox_events_proof ON resources.outbox_events (aggregate_id, revision, sent_at) WHERE topic = 'resources.discovery.v1';

CREATE TABLE IF NOT EXISTS resources.inbox_receipts (
 event_id uuid PRIMARY KEY,
 aggregate_key text NOT NULL,
 revision bigint NOT NULL CHECK (revision > 0),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS resources.inbox_revisions (
 aggregate_key text PRIMARY KEY,
 revision bigint NOT NULL CHECK (revision > 0)
);

REVOKE ALL ON TABLE resources.outbox_events, resources.inbox_receipts, resources.inbox_revisions FROM PUBLIC;

DROP TRIGGER IF EXISTS capture_discovery_delivery ON resources.outbox;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION resources.capture_discovery_delivery() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
 IF NEW.topic = 'resources.discovery.v1' AND NEW.sent_at IS NOT NULL AND NEW.payload#>>'{data,visible}' = 'false' THEN
   INSERT INTO resources.discovery_delivery_evidence(id, revision, delivered_at)
   VALUES (NEW.aggregate_id, NEW.revision, NEW.sent_at) ON CONFLICT DO NOTHING;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS capture_discovery_delivery ON resources.outbox_events;
CREATE TRIGGER capture_discovery_delivery AFTER UPDATE OF sent_at ON resources.outbox_events FOR EACH ROW
 WHEN (OLD.sent_at IS NULL AND NEW.sent_at IS NOT NULL) EXECUTE FUNCTION resources.capture_discovery_delivery();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION resources.maintain_discovery_history(p_limit integer) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE pos resources.discovery_scan; item record; successor record; observed timestamptz; observed_basis text; committed timestamptz; n integer := 0;
BEGIN
 IF p_limit IS NULL OR p_limit NOT BETWEEN 1 AND 100 THEN RAISE EXCEPTION 'invalid limit' USING ERRCODE='22023'; END IF;
 SELECT * INTO pos FROM resources.discovery_scan WHERE singleton FOR UPDATE SKIP LOCKED;
 IF NOT FOUND THEN RETURN; END IF;
 FOR item IN SELECT id, revision, recorded_xid, retention_at, retention_basis, data->>'visible' AS visible
   FROM resources.discovery_history WHERE (id COLLATE "C", revision) > (pos.after_id, pos.after_revision)
   ORDER BY id COLLATE "C", revision LIMIT p_limit FOR UPDATE
 LOOP
  n := n + 1; pos.after_id := item.id; pos.after_revision := item.revision;
  IF item.retention_basis = 'first_observed' AND current_setting('track_commit_timestamp') = 'on'
    AND pg_current_xact_id()::text::numeric - item.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
    committed := pg_xact_commit_timestamp(item.recorded_xid::xid);
    IF committed IS NOT NULL AND committed <= item.retention_at THEN
      UPDATE resources.discovery_history SET retention_at = committed, retention_basis = 'history_commit' WHERE id = item.id AND revision = item.revision;
    END IF;
  END IF;
  IF item.visible = 'false' THEN
    INSERT INTO resources.discovery_delivery_evidence(id, revision, delivered_at)
     SELECT item.id, item.revision, e.sent_at FROM resources.outbox_events e
     WHERE e.topic = 'resources.discovery.v1' AND e.aggregate_id = item.id
       AND e.revision = item.revision AND e.payload#>>'{data,visible}' = 'false' AND e.sent_at IS NOT NULL
     LIMIT 1 ON CONFLICT DO NOTHING;
    CONTINUE;
  END IF;
  SELECT recorded_xid, retention_at, retention_basis INTO successor FROM resources.discovery_history
   WHERE id = item.id AND revision > item.revision ORDER BY revision LIMIT 1;
  IF NOT FOUND THEN CONTINUE; END IF;
  observed := successor.retention_at; observed_basis := successor.retention_basis;
  IF observed_basis = 'first_observed' AND current_setting('track_commit_timestamp') = 'on'
    AND pg_current_xact_id()::text::numeric - successor.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
    committed := pg_xact_commit_timestamp(successor.recorded_xid::xid);
    IF committed IS NOT NULL THEN observed := committed; END IF;
  END IF;
  IF observed + interval '90 days' > statement_timestamp() OR EXISTS(
    SELECT 1 FROM resources.discovery_holds WHERE id = item.id AND revision = item.revision AND until_at > statement_timestamp()) THEN CONTINUE; END IF;
  DELETE FROM resources.discovery_history WHERE id = item.id AND revision = item.revision;
  DELETE FROM resources.discovery_delivery_evidence WHERE id = item.id AND revision = item.revision AND NOT sealed;
 END LOOP;
 UPDATE resources.discovery_scan SET after_id = CASE WHEN n < p_limit THEN '' ELSE pos.after_id END,
  after_revision = CASE WHEN n < p_limit THEN 0 ELSE pos.after_revision END WHERE singleton;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION resources.seal_discovery_retirement(p_id text, p_revision bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE h resources.discovery_history; observed timestamptz; committed timestamptz;
BEGIN
 SELECT * INTO h FROM resources.discovery_history WHERE id = p_id AND revision = p_revision FOR UPDATE;
 IF NOT FOUND THEN RETURN EXISTS(SELECT 1 FROM resources.discovery_delivery_evidence WHERE id = p_id AND revision = p_revision AND sealed); END IF;
 observed := h.retention_at;
 IF h.retention_basis = 'first_observed' AND current_setting('track_commit_timestamp') = 'on'
   AND pg_current_xact_id()::text::numeric - h.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
   committed := pg_xact_commit_timestamp(h.recorded_xid::xid);
   observed := COALESCE(committed, observed);
 END IF;
 IF h.data->>'visible' IS DISTINCT FROM 'false' OR observed + interval '90 days' > statement_timestamp()
  OR NOT EXISTS(SELECT 1 FROM resources.discovery_delivery_evidence WHERE id = p_id AND revision = p_revision)
  OR EXISTS(SELECT 1 FROM resources.discovery_history WHERE id = p_id AND revision < p_revision)
  OR EXISTS(SELECT 1 FROM resources.outbox_events WHERE topic = 'resources.discovery.v1' AND aggregate_id = p_id AND sent_at IS NULL)
  OR EXISTS(SELECT 1 FROM resources.discovery_holds WHERE id = p_id AND revision = p_revision AND until_at > statement_timestamp())
  THEN RETURN false; END IF;
 UPDATE resources.discovery_delivery_evidence SET sealed = true WHERE id = p_id AND revision = p_revision;
 DELETE FROM resources.discovery_history WHERE id = p_id AND revision = p_revision;
 RETURN true;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION resources.prune_delivered_outbox(p_before timestamptz, p_limit integer)
RETURNS bigint LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog AS $$
 WITH due AS (
  SELECT id FROM resources.outbox_events
  WHERE status = 'delivered' AND sent_at IS NOT NULL AND sent_at < p_before
  ORDER BY sent_at, seq
  LIMIT least(greatest(p_limit, 0), 1000)
  FOR UPDATE SKIP LOCKED
 ),
 removed AS (
  DELETE FROM resources.outbox_events t USING due WHERE t.id = due.id RETURNING 1
 )
 SELECT count(*) FROM removed
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION resources.capture_discovery_delivery(), resources.maintain_discovery_history(integer), resources.seal_discovery_retirement(text, bigint), resources.prune_delivered_outbox(timestamptz, integer) FROM PUBLIC;

-- +goose StatementBegin
DO $$
DECLARE
 collision_count bigint;
BEGIN
 SELECT count(*) INTO collision_count
 FROM resources.outbox o
 JOIN resources.outbox_events e ON e.id = (
  CASE
   WHEN o.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN o.id::uuid
   ELSE (
    substr(md5('resources.outbox:' || o.id), 1, 8) || '-' ||
    substr(md5('resources.outbox:' || o.id), 9, 4) || '-5' ||
    substr(md5('resources.outbox:' || o.id), 14, 3) || '-8' ||
    substr(md5('resources.outbox:' || o.id), 18, 3) || '-' ||
    substr(md5('resources.outbox:' || o.id), 21, 12)
   )::uuid
  END
 )
 WHERE e.topic IS DISTINCT FROM COALESCE(NULLIF(o.data->>'type', ''), 'resources.legacy.v1')
    OR e.aggregate_id IS DISTINCT FROM COALESCE(NULLIF(o.data->>'subject', ''), o.id)
    OR e.revision IS DISTINCT FROM (
     CASE
      WHEN COALESCE(o.data#>>'{data,revision}', '') ~ '^[0-9]+$' AND (o.data#>>'{data,revision}')::bigint > 0
      THEN (o.data#>>'{data,revision}')::bigint
      ELSE 1
     END
    )
    OR e.payload IS DISTINCT FROM (CASE WHEN o.data ? 'id' THEN o.data ELSE o.data || jsonb_build_object('id', o.id) END);
 IF collision_count > 0 THEN
  RAISE EXCEPTION 'resources.outbox migration UUID collision detected (% rows)', collision_count;
 END IF;
END $$;
-- +goose StatementEnd

INSERT INTO resources.outbox_events (id, topic, aggregate_id, revision, payload, status, sent_at, created_at)
SELECT
 CASE
  WHEN o.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN o.id::uuid
  ELSE (
   substr(md5('resources.outbox:' || o.id), 1, 8) || '-' ||
   substr(md5('resources.outbox:' || o.id), 9, 4) || '-5' ||
   substr(md5('resources.outbox:' || o.id), 14, 3) || '-8' ||
   substr(md5('resources.outbox:' || o.id), 18, 3) || '-' ||
   substr(md5('resources.outbox:' || o.id), 21, 12)
  )::uuid
 END,
 COALESCE(NULLIF(o.data->>'type', ''), 'resources.legacy.v1'),
 COALESCE(NULLIF(o.data->>'subject', ''), o.id),
 CASE
  WHEN COALESCE(o.data#>>'{data,revision}', '') ~ '^[0-9]+$' AND (o.data#>>'{data,revision}')::bigint > 0
  THEN (o.data#>>'{data,revision}')::bigint
  ELSE 1
 END,
 CASE WHEN o.data ? 'id' THEN o.data ELSE o.data || jsonb_build_object('id', o.id) END,
 CASE WHEN o.sent_at IS NOT NULL THEN 'delivered' ELSE 'pending' END,
 o.sent_at,
 COALESCE(NULLIF(o.data->>'time', '')::timestamptz, clock_timestamp())
FROM resources.outbox o
ORDER BY o.seq ASC
ON CONFLICT (id) DO NOTHING;

-- +goose StatementBegin
DO $$
DECLARE
 missing_count bigint;
BEGIN
 SELECT count(*) INTO missing_count
 FROM resources.outbox o
 WHERE NOT EXISTS (
  SELECT 1 FROM resources.outbox_events e
  WHERE e.id = (
   CASE
    WHEN o.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN o.id::uuid
    ELSE (
     substr(md5('resources.outbox:' || o.id), 1, 8) || '-' ||
     substr(md5('resources.outbox:' || o.id), 9, 4) || '-5' ||
     substr(md5('resources.outbox:' || o.id), 14, 3) || '-8' ||
     substr(md5('resources.outbox:' || o.id), 18, 3) || '-' ||
     substr(md5('resources.outbox:' || o.id), 21, 12)
    )::uuid
   END
  )
 );
 IF missing_count > 0 THEN
  RAISE EXCEPTION 'resources.outbox migration left % rows unmigrated', missing_count;
 END IF;
END $$;
-- +goose StatementEnd

DROP TABLE resources.outbox;

-- Migrate legacy resources.inbox receipts into platform inbox_receipts.
-- +goose StatementBegin
DO $$
BEGIN
 IF to_regclass('resources.inbox') IS NOT NULL THEN
  LOCK TABLE resources.inbox IN ACCESS EXCLUSIVE MODE;
  INSERT INTO resources.inbox_receipts (event_id, aggregate_key, revision, recorded_at)
  SELECT
   CASE
    WHEN i.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN i.id::uuid
    ELSE (
     substr(md5('resources.inbox:' || i.id), 1, 8) || '-' ||
     substr(md5('resources.inbox:' || i.id), 9, 4) || '-5' ||
     substr(md5('resources.inbox:' || i.id), 14, 3) || '-8' ||
     substr(md5('resources.inbox:' || i.id), 18, 3) || '-' ||
     substr(md5('resources.inbox:' || i.id), 21, 12)
    )::uuid
   END,
   'legacy:' || i.id,
   1,
   i.received_at
  FROM resources.inbox i
  ON CONFLICT (event_id) DO NOTHING;
  DROP TABLE resources.inbox;
 END IF;
END $$;
-- +goose StatementEnd
