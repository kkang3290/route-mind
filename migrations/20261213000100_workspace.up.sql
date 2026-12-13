BEGIN;
CREATE TABLE gateway_users(
 id text PRIMARY KEY, login text UNIQUE NOT NULL, name text NOT NULL, password_hash text,
 enabled boolean NOT NULL DEFAULT true, platform boolean NOT NULL DEFAULT false,
 revision bigint NOT NULL DEFAULT 1, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gateway_users_login_idx ON gateway_users(login text_pattern_ops);
ALTER TABLE gateway_sessions ADD COLUMN user_id text REFERENCES gateway_users;
CREATE INDEX gateway_user_sessions ON gateway_sessions(user_id);
CREATE TABLE gateway_roles(
 id text PRIMARY KEY, project_id text REFERENCES gateway_projects, name text NOT NULL,
 permissions text[] NOT NULL, revision bigint NOT NULL DEFAULT 1
);
INSERT INTO gateway_roles(id,name,permissions) VALUES
 ('platform','平台超级管理员','{*}'),
 ('tenant','租户管理员','{tenant.manage,group.manage,member.manage,role.manage,budget.manage,analytics.read,audit.read,key.manage,inference.use}'),
 ('project','项目管理员','{group.manage,member.manage,role.manage,budget.manage,analytics.read,audit.read,key.manage,inference.use}'),
 ('developer','开发者','{key.manage,inference.use}'),
 ('finance','财务分析员','{analytics.read}'), ('auditor','审计员','{audit.read,analytics.read}');
CREATE INDEX gateway_roles_project ON gateway_roles(project_id,id);
CREATE TABLE gateway_groups(
 id text PRIMARY KEY, project_id text NOT NULL REFERENCES gateway_projects, name text NOT NULL,
 models text[], providers text[], policy jsonb NOT NULL DEFAULT '{}',
 enabled boolean NOT NULL DEFAULT true, revision bigint NOT NULL DEFAULT 1,
 allow_agent boolean NOT NULL DEFAULT false, created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(project_id,name)
);
CREATE INDEX gateway_group_project ON gateway_groups(project_id,id);
CREATE TABLE gateway_bindings(
 group_id text REFERENCES gateway_groups, role_id text REFERENCES gateway_roles,
 PRIMARY KEY(group_id,role_id)
);
CREATE TABLE gateway_members(
 principal_id text PRIMARY KEY REFERENCES gateway_principals, user_id text NOT NULL REFERENCES gateway_users,
 group_id text NOT NULL REFERENCES gateway_groups, active boolean NOT NULL DEFAULT true,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX gateway_active_member ON gateway_members(user_id,group_id) WHERE active;
CREATE INDEX gateway_member_group ON gateway_members(group_id,principal_id) WHERE active;
CREATE TABLE gateway_invitations(
 digest text PRIMARY KEY, user_id text NOT NULL REFERENCES gateway_users, expires_at timestamptz NOT NULL
);
CREATE INDEX gateway_invite_expiry ON gateway_invitations(expires_at);
CREATE INDEX gateway_invitee ON gateway_invitations(user_id);
ALTER TABLE gateway_audit ADD COLUMN project_id text;
CREATE INDEX gateway_audit_scope ON gateway_audit(project_id,id DESC);
-- Keep existing rows in place. Only the compact global ID registries are
-- backfilled during the maintenance window. New partitions start at the next
-- UTC day following the last existing row, or this month for empty tables.
SET LOCAL TIME ZONE 'UTC';
LOCK TABLE gateway_requests,gateway_attempts,gateway_reservations,gateway_ledger IN ACCESS EXCLUSIVE MODE;
ALTER TABLE gateway_requests RENAME TO gateway_requests_legacy;
ALTER TABLE gateway_attempts RENAME TO gateway_attempts_legacy;
CREATE TABLE gateway_request_ids(id text PRIMARY KEY,started_at timestamptz NOT NULL);
CREATE TABLE gateway_attempt_ids(id text PRIMARY KEY,started_at timestamptz NOT NULL);
INSERT INTO gateway_request_ids SELECT id,started_at FROM gateway_requests_legacy;
INSERT INTO gateway_attempt_ids SELECT id,started_at FROM gateway_attempts_legacy;
ALTER TABLE gateway_attempts_legacy DROP CONSTRAINT gateway_attempts_request_id_fkey;
ALTER TABLE gateway_ledger DROP CONSTRAINT gateway_ledger_attempt_id_fkey,
 ADD FOREIGN KEY(attempt_id) REFERENCES gateway_attempt_ids DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE gateway_reservations DROP CONSTRAINT gateway_reservations_attempt_id_fkey,
 ADD FOREIGN KEY(attempt_id) REFERENCES gateway_attempt_ids DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE gateway_requests(LIKE gateway_requests_legacy INCLUDING DEFAULTS INCLUDING CONSTRAINTS, UNIQUE(id,started_at)) PARTITION BY RANGE(started_at);
CREATE TABLE gateway_attempts(LIKE gateway_attempts_legacy INCLUDING DEFAULTS INCLUDING CONSTRAINTS, UNIQUE(id,started_at),
 FOREIGN KEY(request_id) REFERENCES gateway_request_ids DEFERRABLE INITIALLY DEFERRED) PARTITION BY RANGE(started_at);
CREATE FUNCTION gateway_extend_partitions(months integer) RETURNS void LANGUAGE plpgsql SET search_path FROM CURRENT SET timezone='UTC' AS $$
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
    -- Leave pre-upgrade history in the default partition without rewriting it.
    EXECUTE format('SELECT greatest($1,date_trunc(''day'',max(started_at))+interval ''1 day'') FROM %I',tbl||'_legacy') INTO boundary USING boundary;
    IF boundary>=next_month THEN CONTINUE; END IF;
   END IF;
   EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',child,tbl,boundary,next_month);
  END LOOP;
 END LOOP;
END $$;
REVOKE EXECUTE ON FUNCTION gateway_extend_partitions(integer) FROM PUBLIC;
SELECT gateway_extend_partitions(3);
ALTER TABLE gateway_requests ATTACH PARTITION gateway_requests_legacy DEFAULT;
ALTER TABLE gateway_attempts ATTACH PARTITION gateway_attempts_legacy DEFAULT;
CREATE INDEX gateway_req_project ON gateway_requests(project_id,started_at DESC,id);
CREATE INDEX gateway_req_principal ON gateway_requests(principal_id,started_at DESC);
CREATE INDEX gateway_try_request ON gateway_attempts(request_id,started_at,id);
CREATE INDEX gateway_try_run ON gateway_attempts(run_id);
CREATE INDEX gateway_try_pending ON gateway_attempts(deadline_at) WHERE state IN ('prepared','dispatched');
CREATE INDEX gateway_try_deployment ON gateway_attempts(deployment,started_at DESC);
CREATE FUNCTION gateway_register_detail() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 IF TG_OP='UPDATE' THEN
  IF NEW.id<>OLD.id THEN RAISE EXCEPTION 'immutable detail identity'; END IF;
  IF NEW.started_at<>OLD.started_at THEN
   IF TG_ARGV[0]='request' THEN UPDATE gateway_request_ids SET started_at=NEW.started_at WHERE id=NEW.id;
   ELSE UPDATE gateway_attempt_ids SET started_at=NEW.started_at WHERE id=NEW.id; END IF;
  END IF;
  RETURN NEW;
 END IF;
 IF TG_OP='DELETE' THEN
  IF TG_ARGV[0]='request' THEN DELETE FROM gateway_request_ids WHERE id=OLD.id;
  ELSE DELETE FROM gateway_attempt_ids WHERE id=OLD.id; END IF;
  RETURN OLD;
 END IF;
 IF TG_ARGV[0]='request' THEN INSERT INTO gateway_request_ids VALUES (NEW.id,NEW.started_at);
 ELSE INSERT INTO gateway_attempt_ids VALUES (NEW.id,NEW.started_at); END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER gateway_register_request AFTER INSERT OR UPDATE OF id,started_at OR DELETE ON gateway_requests FOR EACH ROW EXECUTE FUNCTION gateway_register_detail('request');
CREATE TRIGGER gateway_register_attempt AFTER INSERT OR UPDATE OF id,started_at OR DELETE ON gateway_attempts FOR EACH ROW EXECUTE FUNCTION gateway_register_detail('attempt');
CREATE INDEX gateway_request_expiry ON gateway_requests(deadline_at) WHERE status='running';
CREATE INDEX gateway_request_end ON gateway_requests(ended_at,id) WHERE status<>'running';
CREATE INDEX gateway_request_time ON gateway_requests(started_at DESC,id DESC);
CREATE INDEX gateway_attempt_time ON gateway_attempts(started_at DESC,id DESC);
CREATE INDEX gateway_attempt_principal ON gateway_attempts(principal_id,started_at DESC);
-- Bucket 0 is the historical account. Existing reservation FKs remain on it.
DO $$ DECLARE fk name;
BEGIN
 SELECT conname INTO STRICT fk FROM pg_constraint WHERE conrelid='gateway_reservations'::regclass AND confrelid='gateway_accounts'::regclass;
 EXECUTE format('ALTER TABLE gateway_reservations DROP CONSTRAINT %I', fk);
END $$;
ALTER TABLE gateway_accounts DROP CONSTRAINT gateway_accounts_pkey,
 ADD COLUMN bucket smallint NOT NULL DEFAULT 0 CHECK(bucket BETWEEN 0 AND 16),
 ADD PRIMARY KEY(scope_type,scope_id,metric,window_start,bucket);
ALTER TABLE gateway_reservations ADD COLUMN bucket smallint NOT NULL DEFAULT 0 CHECK(bucket=0),
 ADD CONSTRAINT gateway_legacy_balance FOREIGN KEY(scope_type,scope_id,metric,window_start,bucket)
 REFERENCES gateway_accounts(scope_type,scope_id,metric,window_start,bucket);
CREATE INDEX gateway_hold_carry ON gateway_accounts(scope_type,scope_id) WHERE metric='cost' AND reserved>0;
-- Only money already available in the authoritative balance can be distributed.
-- A bucket can be spent independently until it needs a refill. Every refill
-- fences all spenders, then reclaims unspent credits using a fresh snapshot.
CREATE TABLE gateway_budget_credits(
 scope_type text NOT NULL, scope_id text NOT NULL, bucket smallint NOT NULL CHECK(bucket BETWEEN 1 AND 16),
 month timestamptz NOT NULL, cap bigint NOT NULL, available bigint NOT NULL CHECK(available>=0),
 PRIMARY KEY(scope_type,scope_id,bucket)
);
CREATE FUNCTION gateway_credit(k text,owner_id text,window_at timestamptz,chosen smallint,amount bigint,ceiling bigint)
RETURNS void LANGUAGE plpgsql VOLATILE SET search_path FROM CURRENT AS $$
DECLARE left_over numeric;
BEGIN
 IF ceiling>0 AND window_at=date_trunc('month',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' THEN
  UPDATE gateway_budget_credits SET available=available-amount
   WHERE scope_type=k AND scope_id=owner_id AND bucket=chosen AND month=window_at AND cap=ceiling AND available>=amount;
  IF FOUND THEN RETURN; END IF;
 END IF;

 PERFORM pg_advisory_xact_lock(hashtextextended(current_schema()||':credits:'||k||':'||owner_id,0));
 PERFORM 1 FROM gateway_budget_credits WHERE scope_type=k AND scope_id=owner_id ORDER BY bucket FOR UPDATE;
 IF ceiling=0 THEN
  -- Settlement above the estimate or a correction. Cancel all remaining
  -- credits before this transaction adds liability to the balance.
  DELETE FROM gateway_budget_credits WHERE scope_type=k AND scope_id=owner_id;
  RETURN;
 END IF;
 IF window_at<>date_trunc('month',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' THEN
  RAISE EXCEPTION 'month changed during reservation' USING ERRCODE='40001';
 END IF;
 SELECT ceiling::numeric-amount-coalesce(sum(reserved::numeric+CASE WHEN window_start=window_at THEN used ELSE 0 END),0)
 INTO left_over FROM gateway_accounts WHERE scope_type=k AND scope_id=owner_id AND metric='cost'
 AND (window_start=window_at OR reserved>0);
 IF left_over<0 THEN RAISE EXCEPTION 'budget exhausted' USING ERRCODE='RM429'; END IF;
 INSERT INTO gateway_budget_credits(scope_type,scope_id,bucket,month,cap,available)
 SELECT k,owner_id,n,window_at,ceiling,div(left_over,16)::bigint+CASE WHEN n<=mod(left_over,16) THEN 1 ELSE 0 END
 FROM generate_series(1,16) n ORDER BY n
 ON CONFLICT(scope_type,scope_id,bucket) DO UPDATE
 SET month=excluded.month,cap=excluded.cap,available=excluded.available;
END $$;

-- Policy writers hold the same owner row that admissions lock FOR SHARE.
-- A change through unlimited and back to the old ceiling must discard credits.
CREATE FUNCTION gateway_reset_credits() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 DELETE FROM gateway_budget_credits WHERE
 (scope_type=TG_ARGV[0] AND scope_id=NEW.id) OR
 (scope_type=TG_ARGV[0]||':model' AND starts_with(scope_id,NEW.id||chr(31)));
 RETURN NEW;
END $$;
CREATE TRIGGER gateway_credit_tenant AFTER UPDATE OF policy ON gateway_tenants FOR EACH ROW WHEN (OLD.policy IS DISTINCT FROM NEW.policy) EXECUTE FUNCTION gateway_reset_credits('tenant');
CREATE TRIGGER gateway_credit_project AFTER UPDATE OF policy ON gateway_projects FOR EACH ROW WHEN (OLD.policy IS DISTINCT FROM NEW.policy) EXECUTE FUNCTION gateway_reset_credits('project');
CREATE TRIGGER gateway_credit_group AFTER UPDATE OF policy ON gateway_groups FOR EACH ROW WHEN (OLD.policy IS DISTINCT FROM NEW.policy) EXECUTE FUNCTION gateway_reset_credits('group');
CREATE TABLE gateway_holds(
 attempt_id text PRIMARY KEY REFERENCES gateway_attempt_ids DEFERRABLE INITIALLY DEFERRED, charges jsonb NOT NULL
);
CREATE TABLE gateway_outbox(
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, entity text NOT NULL,
 entity_id text NOT NULL, revision bigint NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(entity,entity_id,revision)
);
CREATE TABLE gateway_exports(
 id text PRIMARY KEY, owner_id text NOT NULL, filters jsonb NOT NULL, result jsonb,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gateway_exports_age ON gateway_exports(created_at);
CREATE INDEX gateway_exports_pending ON gateway_exports(created_at) WHERE result IS NULL;
CREATE TABLE gateway_run_slots(bucket int PRIMARY KEY, total bigint NOT NULL DEFAULT 0 CHECK(total>=0));
INSERT INTO gateway_run_slots(bucket) SELECT generate_series(0,63);
ALTER TABLE agent_runs ADD COLUMN slot smallint;
UPDATE agent_runs SET slot=(id%64)::smallint;
UPDATE gateway_run_slots s SET total=(SELECT count(*) FROM agent_runs r WHERE r.slot=s.bucket);
CREATE INDEX agent_runs_owner_expiry ON agent_runs(principal,expires_at);
CREATE FUNCTION gateway_release_slot() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 UPDATE gateway_run_slots SET total=total-1 WHERE bucket=OLD.slot;
 RETURN OLD;
END $$;
CREATE TRIGGER gateway_release_slot AFTER DELETE ON agent_runs FOR EACH ROW EXECUTE FUNCTION gateway_release_slot();
CREATE VIEW gateway_facts AS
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
CREATE FUNCTION gateway_enqueue() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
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
CREATE TRIGGER gateway_attempt_fact AFTER UPDATE OF state ON gateway_attempts FOR EACH ROW WHEN (NEW.state IN ('settled','unknown')) EXECUTE FUNCTION gateway_enqueue('attempt');
CREATE INDEX gateway_outbox_age ON gateway_outbox(created_at);
COMMIT;
