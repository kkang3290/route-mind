BEGIN;
-- Minute enforcement has one reusable balance per owner/metric/bucket.
-- Monthly money and old reservations keep their immutable window keys.
CREATE TABLE gateway_minute_accounts (
 scope_type text NOT NULL, scope_id text NOT NULL,
 metric text NOT NULL CHECK(metric IN ('requests','attempts','tokens')),
 window_start timestamptz NOT NULL, bucket smallint NOT NULL CHECK(bucket BETWEEN 0 AND 16),
 used bigint NOT NULL DEFAULT 0 CHECK(used>=0),
 reserved bigint NOT NULL DEFAULT 0 CHECK(reserved>=0),
 PRIMARY KEY(scope_type,scope_id,metric,bucket)
) WITH (fillfactor=80);
CREATE INDEX gateway_old_minutes ON gateway_accounts(window_start)
 WHERE metric<>'cost' AND reserved=0;
CREATE INDEX gateway_legacy_account_ref ON gateway_reservations(scope_type,scope_id,metric,window_start,bucket);
CREATE INDEX gateway_enabled_admin ON gateway_users(id) WHERE platform AND enabled AND password_hash IS NOT NULL;

ALTER TABLE gateway_state ADD COLUMN platform_initialized boolean NOT NULL DEFAULT false;
UPDATE gateway_state SET platform_initialized=true WHERE
 EXISTS(SELECT FROM gateway_users WHERE platform AND password_hash IS NOT NULL)
 OR EXISTS(SELECT FROM gateway_audit a JOIN gateway_users u ON a.target=u.id WHERE a.action='user.activate' AND u.platform);

ALTER TABLE gateway_exports
 ADD COLUMN status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','running','completed','failed')),
 ADD COLUMN attempts integer NOT NULL DEFAULT 0,
 ADD COLUMN lease_id text,
 ADD COLUMN available_at timestamptz NOT NULL DEFAULT now();
UPDATE gateway_exports SET status='completed' WHERE result IS NOT NULL;
DROP INDEX gateway_exports_pending;
CREATE INDEX gateway_exports_ready ON gateway_exports(available_at,created_at,id) WHERE status IN ('pending','running');

-- Revision 1 belongs to the original warehouse representation. Replaying
-- existing requests must also supersede stale pre-migration facts.
ALTER TABLE gateway_requests ADD COLUMN fact_revision bigint NOT NULL DEFAULT 2;
CREATE TABLE gateway_outbox_quarantine (
 id bigint PRIMARY KEY, entity text NOT NULL, entity_id text NOT NULL,
 revision bigint NOT NULL, created_at timestamptz NOT NULL, quarantined_at timestamptz NOT NULL DEFAULT now()
);
DROP TRIGGER gateway_request_fact ON gateway_requests;
-- Share the attempt projection between range reports and point delivery.
-- The request's partition can differ from that of its final attempt.
CREATE VIEW gateway_attempt_metrics AS
 SELECT a.request_id,a.id entity_id,a.version revision,floor(extract(epoch FROM a.started_at))::bigint ts,
 coalesce(b.user_id,'') user_id,coalesce(b.group_id,'') group_id,a.model,a.provider,a.deployment,
 CASE WHEN a.usage_known THEN a.input_tokens+a.output_tokens ELSE 0 END tokens,coalesce(a.cost_micros,0) cost,
 (a.state='unknown')::int unknowns,(coalesce(a.spec->'deployment'->'price','null'::jsonb)='null'::jsonb)::int unpriced,
 a.first_token_ns/1000000 ttft
 FROM gateway_attempts a LEFT JOIN gateway_members b ON b.principal_id=a.principal_id WHERE a.state IN ('settled','unknown');
CREATE OR REPLACE VIEW gateway_facts AS
 SELECT 'request'::text entity,r.id entity_id,r.fact_revision revision,floor(extract(epoch FROM r.started_at))::bigint ts,
 r.tenant_id,r.project_id,coalesce(b.user_id,'') user_id,coalesce(b.group_id,'') group_id,
 r.model,''::text provider,''::text deployment,1 requests,(r.status='completed')::int successes,
 0 attempts,0::bigint tokens,0::bigint cost,0 unknowns,0 unpriced,0::bigint ttft
 FROM gateway_requests r LEFT JOIN gateway_members b ON b.principal_id=r.principal_id WHERE r.status<>'running'
 UNION ALL
 SELECT 'attempt'::text,a.entity_id,a.revision,a.ts,r.tenant_id,r.project_id,a.user_id,a.group_id,
 a.model,a.provider,a.deployment,0,0,1,a.tokens,a.cost,a.unknowns,a.unpriced,a.ttft
 FROM gateway_attempt_metrics a JOIN gateway_requests r ON r.id=a.request_id;
-- A one-event lookup must not hash or scan the whole request history for
-- each outbox row before a new partition has useful planner statistics.
CREATE VIEW gateway_delivery_facts AS
 SELECT * FROM gateway_facts WHERE entity='request'
 UNION ALL
 SELECT 'attempt'::text,a.entity_id,a.revision,a.ts,r.tenant_id,r.project_id,a.user_id,a.group_id,
 a.model,a.provider,a.deployment,0,0,1,a.tokens,a.cost,a.unknowns,a.unpriced,a.ttft
 FROM gateway_attempt_metrics a JOIN LATERAL (
   SELECT tenant_id,project_id FROM gateway_requests
   WHERE id=a.request_id AND started_at=(SELECT started_at FROM gateway_request_ids WHERE id=a.request_id)
   LIMIT 1
 ) r ON true;
CREATE OR REPLACE FUNCTION gateway_enqueue() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 IF current_setting('route_mind.analytics',true)='on' THEN
   IF TG_ARGV[0]='request' THEN
     INSERT INTO gateway_outbox(entity,entity_id,revision) VALUES ('request',NEW.id,NEW.fact_revision) ON CONFLICT DO NOTHING;
   ELSE
     INSERT INTO gateway_outbox(entity,entity_id,revision) VALUES ('attempt',NEW.id,NEW.version) ON CONFLICT DO NOTHING;
   END IF;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER gateway_request_fact AFTER UPDATE OF status ON gateway_requests FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status AND NEW.status<>'running') EXECUTE FUNCTION gateway_enqueue('request');
COMMIT;
