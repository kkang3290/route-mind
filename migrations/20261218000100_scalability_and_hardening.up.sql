BEGIN;

-- Dedicated immutable deployment binding index replaces O(all published revisions)
-- full scans under gateway_state FOR UPDATE during Publish.
CREATE TABLE gateway_deployment_bindings (
 deployment_id text PRIMARY KEY,
 provider text NOT NULL,
 upstream text NOT NULL,
 resource text NOT NULL
);
INSERT INTO gateway_deployment_bindings(deployment_id, provider, upstream, resource)
SELECT DISTINCT ON (dep_id) dep_id, prov, up, res
FROM (
 SELECT
  d->>'id' AS dep_id,
  d->>'provider' AS prov,
  d->>'upstream' AS up,
  coalesce(nullif(d->>'resource', ''), d->>'provider') AS res,
  r.id AS rev_id
 FROM gateway_revisions r,
  jsonb_array_elements(coalesce(r.document->'models', '[]'::jsonb)) AS m,
  jsonb_array_elements(coalesce(m->'deployments', '[]'::jsonb)) AS d
 WHERE r.state = 'published' AND coalesce(d->>'id', '') <> ''
 UNION ALL
 SELECT
  (m->>'id') || '@' || (m->>'provider') AS dep_id,
  m->>'provider' AS prov,
  m->>'upstream' AS up,
  m->>'provider' AS res,
  r.id AS rev_id
 FROM gateway_revisions r,
  jsonb_array_elements(coalesce(r.document->'models', '[]'::jsonb)) AS m
 WHERE r.state = 'published'
  AND jsonb_array_length(coalesce(m->'deployments', '[]'::jsonb)) = 0
  AND coalesce(m->>'provider', '') <> ''
) b
ORDER BY dep_id, rev_id
ON CONFLICT (deployment_id) DO NOTHING;

-- Lease-based outbox claiming keeps ClickHouse HTTP I/O outside PG transactions.
ALTER TABLE gateway_outbox
 ADD COLUMN available_at timestamptz NOT NULL DEFAULT now(),
 ADD COLUMN lease_id text;
CREATE INDEX gateway_outbox_ready ON gateway_outbox(available_at, id);

-- Missing indexes for 1M-user scale, policy updates, and bounded retention.
CREATE INDEX gateway_budget_credits_prefix ON gateway_budget_credits(scope_type, scope_id text_pattern_ops);
CREATE INDEX gateway_usage_daily_project_idx ON gateway_usage_daily(project_id, day, model);
CREATE INDEX gateway_member_group_user ON gateway_members(group_id, user_id) WHERE active;
CREATE INDEX gateway_bindings_role_idx ON gateway_bindings(role_id);
CREATE INDEX gateway_login_attempts_window_idx ON gateway_login_attempts(window_start);
CREATE INDEX gateway_instances_heartbeat_idx ON gateway_instances(heartbeat_at);
CREATE INDEX gateway_sessions_idle_idx ON gateway_sessions(idle_until);
CREATE INDEX gateway_sessions_revoked_idx ON gateway_sessions(expires_at) WHERE revoked;
CREATE INDEX gateway_minute_accounts_window_idx ON gateway_minute_accounts(window_start);
DROP INDEX gateway_try_run;
CREATE INDEX gateway_try_run ON gateway_attempts(run_id) WHERE run_id <> '';

-- Lock credit buckets in deterministic order matching gateway_credit() to avoid deadlocks.
CREATE OR REPLACE FUNCTION gateway_reset_credits() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE rec record;
BEGIN
 FOR rec IN
  SELECT DISTINCT scope_type, scope_id FROM gateway_budget_credits
  WHERE (scope_type=TG_ARGV[0] AND scope_id=NEW.id)
     OR (scope_type=TG_ARGV[0]||':model' AND starts_with(scope_id, NEW.id||chr(31)))
  ORDER BY scope_type, scope_id
 LOOP
  PERFORM pg_advisory_xact_lock(hashtextextended(current_schema()||':credits:'||rec.scope_type||':'||rec.scope_id, 0));
  PERFORM 1 FROM gateway_budget_credits WHERE scope_type=rec.scope_type AND scope_id=rec.scope_id ORDER BY bucket FOR UPDATE;
  DELETE FROM gateway_budget_credits WHERE scope_type=rec.scope_type AND scope_id=rec.scope_id;
 END LOOP;
 RETURN NEW;
END $$;

-- Enforce agent_runs.slot bounds and update gateway_run_slots in deterministic
-- bucket order via a statement-level trigger to prevent concurrent Reap deadlocks.
UPDATE agent_runs SET slot = (id % 64)::smallint WHERE slot IS NULL;
ALTER TABLE agent_runs
 ALTER COLUMN slot SET NOT NULL,
 ADD CONSTRAINT agent_runs_slot_range CHECK (slot BETWEEN 0 AND 63);
DROP TRIGGER gateway_release_slot ON agent_runs;
CREATE OR REPLACE FUNCTION gateway_release_slot() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 PERFORM 1 FROM gateway_run_slots
  WHERE bucket IN (SELECT DISTINCT slot FROM old_rows)
  ORDER BY bucket FOR UPDATE;
 WITH counts AS (
  SELECT slot, count(*)::bigint AS n FROM old_rows GROUP BY slot
 )
 UPDATE gateway_run_slots s SET total = s.total - c.n FROM counts c WHERE s.bucket = c.slot;
 RETURN NULL;
END $$;
CREATE TRIGGER gateway_release_slot AFTER DELETE ON agent_runs
 REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION gateway_release_slot();

-- Avoid spilling up to 24h of migration-day traffic into *_legacy default partitions.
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
    EXECUTE format('SELECT greatest($1,coalesce(max(started_at)+interval ''1 second'',$1)) FROM %I',tbl||'_legacy') INTO boundary USING boundary;
    IF boundary>=next_month THEN CONTINUE; END IF;
   END IF;
   EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',child,tbl,boundary,next_month);
  END LOOP;
 END LOOP;
END $$;
REVOKE EXECUTE ON FUNCTION gateway_extend_partitions(integer) FROM PUBLIC;

-- Expose raw started_at on gateway_report_facts for PostgreSQL partition pruning
-- and index scans while keeping gateway_facts and gateway_delivery_facts at the
-- exact 19 ClickHouse columns (preserving their column-for-column parity).
CREATE OR REPLACE VIEW gateway_attempt_metrics AS
 SELECT a.request_id,a.id entity_id,a.version revision,floor(extract(epoch FROM a.started_at))::bigint ts,
 coalesce(b.user_id,'') user_id,coalesce(b.group_id,'') group_id,a.model,a.provider,a.deployment,
 CASE WHEN a.usage_known THEN a.input_tokens+a.output_tokens ELSE 0 END tokens,coalesce(a.cost_micros,0) cost,
 (a.state='unknown')::int unknowns,(coalesce(a.spec->'deployment'->'price','null'::jsonb)='null'::jsonb)::int unpriced,
 a.first_token_ns/1000000 ttft,a.started_at
 FROM gateway_attempts a LEFT JOIN gateway_members b ON b.principal_id=a.principal_id WHERE a.state IN ('settled','unknown');

CREATE VIEW gateway_report_facts AS
 SELECT 'request'::text entity,r.id entity_id,r.fact_revision revision,floor(extract(epoch FROM r.started_at))::bigint ts,
 r.tenant_id,r.project_id,coalesce(b.user_id,'') user_id,coalesce(b.group_id,'') group_id,
 r.model,''::text provider,''::text deployment,1 requests,(r.status='completed')::int successes,
 0 attempts,0::bigint tokens,0::bigint cost,0 unknowns,0 unpriced,0::bigint ttft,r.started_at
 FROM gateway_requests r LEFT JOIN gateway_members b ON b.principal_id=r.principal_id WHERE r.status<>'running'
 UNION ALL
 SELECT 'attempt'::text,a.entity_id,a.revision,a.ts,r.tenant_id,r.project_id,a.user_id,a.group_id,
 a.model,a.provider,a.deployment,0,0,1,a.tokens,a.cost,a.unknowns,a.unpriced,a.ttft,a.started_at
 FROM gateway_attempt_metrics a JOIN gateway_requests r ON r.id=a.request_id;

COMMIT;
