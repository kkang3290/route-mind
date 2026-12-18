-- Run with psql using the DML role. Bounds are Unix seconds, at most 1 hour
-- per invocation. Use smaller intervals under pressure. Replays are safe.
\set ON_ERROR_STOP on
BEGIN;
SET LOCAL statement_timeout = '90s';
SET LOCAL lock_timeout = '2s';
SELECT (:'until'::bigint > :'since'::bigint AND :'until'::bigint - :'since'::bigint <= 3600) AS valid \gset
\if :valid
WITH requests AS MATERIALIZED (
SELECT id,fact_revision FROM :"schema".gateway_requests
WHERE status <> 'running' AND started_at >= to_timestamp(:'since'::bigint) AND started_at < to_timestamp(:'until'::bigint)
ORDER BY id
FOR SHARE
), attempts AS MATERIALIZED (
SELECT id,version FROM :"schema".gateway_attempts
WHERE state IN ('settled','unknown') AND started_at >= to_timestamp(:'since'::bigint) AND started_at < to_timestamp(:'until'::bigint)
ORDER BY id
FOR SHARE
)
INSERT INTO :"schema".gateway_outbox(entity,entity_id,revision)
SELECT 'request',id,fact_revision FROM requests
UNION ALL
SELECT 'attempt',id,version FROM attempts
ON CONFLICT DO NOTHING;
COMMIT;
\else
ROLLBACK;
DO $$ BEGIN RAISE EXCEPTION 'Provide a positive window of at most 3600 seconds.'; END $$;
\endif
