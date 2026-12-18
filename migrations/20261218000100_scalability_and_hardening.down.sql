BEGIN;

DROP VIEW gateway_report_facts;
DROP VIEW gateway_delivery_facts;
DROP VIEW gateway_facts;
DROP VIEW gateway_attempt_metrics;

CREATE VIEW gateway_attempt_metrics AS
 SELECT a.request_id,a.id entity_id,a.version revision,floor(extract(epoch FROM a.started_at))::bigint ts,
 coalesce(b.user_id,'') user_id,coalesce(b.group_id,'') group_id,a.model,a.provider,a.deployment,
 CASE WHEN a.usage_known THEN a.input_tokens+a.output_tokens ELSE 0 END tokens,coalesce(a.cost_micros,0) cost,
 (a.state='unknown')::int unknowns,(coalesce(a.spec->'deployment'->'price','null'::jsonb)='null'::jsonb)::int unpriced,
 a.first_token_ns/1000000 ttft
 FROM gateway_attempts a LEFT JOIN gateway_members b ON b.principal_id=a.principal_id WHERE a.state IN ('settled','unknown');

CREATE VIEW gateway_facts AS
 SELECT 'request'::text entity,r.id entity_id,r.fact_revision revision,floor(extract(epoch FROM r.started_at))::bigint ts,
 r.tenant_id,r.project_id,coalesce(b.user_id,'') user_id,coalesce(b.group_id,'') group_id,
 r.model,''::text provider,''::text deployment,1 requests,(r.status='completed')::int successes,
 0 attempts,0::bigint tokens,0::bigint cost,0 unknowns,0 unpriced,0::bigint ttft
 FROM gateway_requests r LEFT JOIN gateway_members b ON b.principal_id=r.principal_id WHERE r.status<>'running'
 UNION ALL
 SELECT 'attempt'::text,a.entity_id,a.revision,a.ts,r.tenant_id,r.project_id,a.user_id,a.group_id,
 a.model,a.provider,a.deployment,0,0,1,a.tokens,a.cost,a.unknowns,a.unpriced,a.ttft
 FROM gateway_attempt_metrics a JOIN gateway_requests r ON r.id=a.request_id;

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

CREATE OR REPLACE FUNCTION gateway_extend_partitions(months integer) RETURNS void LANGUAGE plpgsql SET search_path FROM CURRENT SET timezone='UTC' AS $$
DECLARE tbl text; boundary timestamptz; next_month timestamptz; child text;
BEGIN
 IF months<1 OR months>12 THEN RAISE EXCEPTION 'invalid partition horizon'; END IF;
 FOREACH tbl IN ARRAY ARRAY['gateway_requests','gateway_attempts'] LOOP
  FOR i IN 0..months LOOP
   boundary:=date_trunc('month',now())+make_interval(months=>i);
   next_month:=boundary+interval '1 month';
   child:=tbl||'_'||to_char(boundary,'YYYYMM');
   IF to_regclass(child) IS NOT NULL THEN CONTINUE; END IF;
   IF i=0 THEN
    EXECUTE format('SELECT greatest($1,date_trunc(''day'',max(started_at))+interval ''1 day'') FROM %I',tbl||'_legacy') INTO boundary USING boundary;
    IF boundary>=next_month THEN CONTINUE; END IF;
   END IF;
   EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',child,tbl,boundary,next_month);
  END LOOP;
 END LOOP;
END $$;
REVOKE EXECUTE ON FUNCTION gateway_extend_partitions(integer) FROM PUBLIC;

DROP TRIGGER gateway_release_slot ON agent_runs;
CREATE OR REPLACE FUNCTION gateway_release_slot() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 UPDATE gateway_run_slots SET total=total-1 WHERE bucket=OLD.slot;
 RETURN OLD;
END $$;
CREATE TRIGGER gateway_release_slot AFTER DELETE ON agent_runs FOR EACH ROW EXECUTE FUNCTION gateway_release_slot();
ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_slot_range, ALTER COLUMN slot DROP NOT NULL;

CREATE OR REPLACE FUNCTION gateway_reset_credits() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 DELETE FROM gateway_budget_credits WHERE
 (scope_type=TG_ARGV[0] AND scope_id=NEW.id) OR
 (scope_type=TG_ARGV[0]||':model' AND starts_with(scope_id,NEW.id||chr(31)));
 RETURN NEW;
END $$;

DROP INDEX gateway_try_run;
CREATE INDEX gateway_try_run ON gateway_attempts(run_id);
DROP INDEX gateway_minute_accounts_window_idx;
DROP INDEX gateway_sessions_revoked_idx;
DROP INDEX gateway_sessions_idle_idx;
DROP INDEX gateway_instances_heartbeat_idx;
DROP INDEX gateway_login_attempts_window_idx;
DROP INDEX gateway_bindings_role_idx;
DROP INDEX gateway_member_group_user;
DROP INDEX gateway_usage_daily_project_idx;
DROP INDEX gateway_budget_credits_prefix;

DROP INDEX gateway_outbox_ready;
ALTER TABLE gateway_outbox DROP COLUMN lease_id, DROP COLUMN available_at;
DROP TABLE gateway_deployment_bindings;

COMMIT;
