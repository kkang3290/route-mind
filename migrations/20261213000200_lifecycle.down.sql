BEGIN;
DO $$ BEGIN
 IF EXISTS(SELECT FROM gateway_minute_accounts) OR EXISTS(SELECT FROM gateway_outbox_quarantine)
 OR EXISTS(SELECT FROM gateway_requests WHERE fact_revision>2)
 OR EXISTS(SELECT FROM gateway_exports WHERE status IN ('running','failed'))
 OR EXISTS(SELECT FROM gateway_state WHERE platform_initialized) THEN
  RAISE EXCEPTION 'lifecycle data exists, restore a verified backup or roll forward';
 END IF;
END $$;
DROP TRIGGER gateway_request_fact ON gateway_requests;
DROP VIEW gateway_delivery_facts;
CREATE OR REPLACE VIEW gateway_facts AS
 SELECT 'request'::text entity,r.id entity_id,1::bigint revision,floor(extract(epoch FROM r.started_at))::bigint ts,
 r.tenant_id,r.project_id,coalesce(b.user_id,'') user_id,coalesce(b.group_id,'') group_id,
 r.model,''::text provider,''::text deployment,1 requests,(r.status='completed')::int successes,
 0 attempts,0::bigint tokens,0::bigint cost,0 unknowns,0 unpriced,0::bigint ttft
 FROM gateway_requests r LEFT JOIN gateway_members b ON b.principal_id=r.principal_id WHERE r.status<>'running'
 UNION ALL
 SELECT 'attempt',a.id,a.version,floor(extract(epoch FROM a.started_at))::bigint,
 r.tenant_id,r.project_id,coalesce(b.user_id,''),coalesce(b.group_id,''),a.model,a.provider,a.deployment,0,0,
 1,CASE WHEN a.usage_known THEN a.input_tokens+a.output_tokens ELSE 0 END,coalesce(a.cost_micros,0),
 (a.state='unknown')::int,(coalesce(a.spec->'deployment'->'price','null'::jsonb)='null'::jsonb)::int,a.first_token_ns/1000000
 FROM gateway_attempts a JOIN gateway_requests r ON r.id=a.request_id
 LEFT JOIN gateway_members b ON b.principal_id=a.principal_id WHERE a.state IN ('settled','unknown');
DROP VIEW gateway_attempt_metrics;
CREATE OR REPLACE FUNCTION gateway_enqueue() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 IF current_setting('route_mind.analytics',true)='on' THEN
   IF TG_ARGV[0]='request' THEN
     INSERT INTO gateway_outbox(entity,entity_id,revision) VALUES ('request',NEW.id,1) ON CONFLICT DO NOTHING;
   ELSE
     INSERT INTO gateway_outbox(entity,entity_id,revision) VALUES ('attempt',NEW.id,NEW.version) ON CONFLICT DO NOTHING;
   END IF;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER gateway_request_fact AFTER UPDATE OF status ON gateway_requests FOR EACH ROW WHEN (OLD.status='running' AND NEW.status<>'running') EXECUTE FUNCTION gateway_enqueue('request');
ALTER TABLE gateway_requests DROP COLUMN fact_revision;
DROP TABLE gateway_outbox_quarantine,gateway_minute_accounts;
DROP INDEX gateway_old_minutes,gateway_legacy_account_ref,gateway_enabled_admin,gateway_exports_ready;
ALTER TABLE gateway_exports DROP COLUMN status,DROP COLUMN attempts,DROP COLUMN lease_id,DROP COLUMN available_at;
CREATE INDEX gateway_exports_pending ON gateway_exports(created_at) WHERE result IS NULL;
ALTER TABLE gateway_state DROP COLUMN platform_initialized;
COMMIT;
