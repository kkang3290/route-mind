BEGIN;

CREATE TABLE gateway_tenants (
  id text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 128),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
  enabled boolean NOT NULL DEFAULT true,
  revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
  policy jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(policy)='object'),
  models text[], providers text[],
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE gateway_projects (
  id text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 128),
  tenant_id text NOT NULL REFERENCES gateway_tenants(id),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
  enabled boolean NOT NULL DEFAULT true,
  revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
  policy jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(policy)='object'),
  models text[], providers text[],
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gateway_projects_tenant_idx ON gateway_projects(tenant_id);
CREATE TABLE gateway_principals (
  id text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 128),
  project_id text NOT NULL REFERENCES gateway_projects(id),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
  enabled boolean NOT NULL DEFAULT true,
  revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
  policy jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(policy)='object'),
  models text[], providers text[],
  allow_agent boolean NOT NULL DEFAULT false,
  server_tools text[] NOT NULL DEFAULT '{}',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gateway_principals_project_idx ON gateway_principals(project_id);
CREATE TABLE gateway_keys (
  id text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 128),
  principal_id text NOT NULL REFERENCES gateway_principals(id),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
  digest text NOT NULL UNIQUE CHECK (digest ~ '^[a-f0-9]{64}$'),
  prefix text NOT NULL CHECK (length(prefix)<=24),
  enabled boolean NOT NULL DEFAULT true,
  expires_at timestamptz,
  revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
  policy jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(policy)='object'),
  models text[], providers text[],
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gateway_keys_principal_idx ON gateway_keys(principal_id);
CREATE TABLE gateway_revisions (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
  state text NOT NULL CHECK (state IN ('draft','published')),
  document jsonb NOT NULL CHECK (jsonb_typeof(document)='object'),
  source_revision bigint REFERENCES gateway_revisions(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  published_at timestamptz
);
CREATE FUNCTION gateway_revision_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.state='published' THEN RAISE EXCEPTION 'published revision is immutable'; END IF;
 RETURN NEW;
END;
$$;
CREATE TRIGGER gateway_revision_immutable_trigger BEFORE UPDATE OR DELETE ON gateway_revisions
 FOR EACH ROW EXECUTE FUNCTION gateway_revision_immutable();
CREATE TABLE gateway_state (
  id smallint PRIMARY KEY CHECK (id=1),
  revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
  desired_revision bigint NOT NULL REFERENCES gateway_revisions(id),
  bootstrap_digest text NOT NULL CHECK (length(bootstrap_digest)=64),
  resource_epoch text NOT NULL,
  draining boolean NOT NULL DEFAULT false,
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE gateway_instances (
  id text PRIMARY KEY,
  applied_revision bigint,
  resource_epoch text NOT NULL,
  error_code text NOT NULL DEFAULT '',
  heartbeat_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE gateway_requests (
  id text PRIMARY KEY,
  tenant_id text NOT NULL,
  project_id text NOT NULL,
  principal_id text NOT NULL,
  key_id text NOT NULL,
  route text NOT NULL,
  model text NOT NULL DEFAULT '',
  config_revision bigint NOT NULL,
  run_id text NOT NULL DEFAULT '',
  status text NOT NULL DEFAULT 'running' CHECK (status IN ('running','completed','failed','cancelled','unknown')),
  delivery text NOT NULL DEFAULT 'not_started',
  http_status integer NOT NULL DEFAULT 0,
  error_code text NOT NULL DEFAULT '',
  stream boolean NOT NULL DEFAULT false,
  started_at timestamptz NOT NULL DEFAULT now(),
  deadline_at timestamptz NOT NULL,
  ended_at timestamptz
);
CREATE INDEX gateway_requests_project_time_idx ON gateway_requests(project_id,started_at DESC,id);
CREATE INDEX gateway_requests_principal_idx ON gateway_requests(principal_id,started_at DESC);
CREATE TABLE gateway_attempts (
  id text PRIMARY KEY CHECK (id ~ '^[a-f0-9]{32}$'),
  request_id text NOT NULL REFERENCES gateway_requests(id),
  principal_id text NOT NULL,
  run_id text NOT NULL DEFAULT '',
  operation_id text NOT NULL DEFAULT '',
  model text NOT NULL,
  deployment text NOT NULL,
  provider text NOT NULL,
  resource text NOT NULL,
  phase text NOT NULL CHECK (phase IN ('direct','decision','work','respond','embedding')),
  config_revision bigint NOT NULL,
  state text NOT NULL CHECK (state IN ('prepared','dispatched','settled','unknown','aborted')),
  version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
  spec jsonb NOT NULL CHECK (jsonb_typeof(spec)='object'),
  result jsonb,
  estimated_tokens bigint NOT NULL CHECK (estimated_tokens>=0),
  reserved_cost_micros bigint CHECK (reserved_cost_micros>=0),
  cost_micros bigint CHECK (cost_micros>=0),
  usage_known boolean NOT NULL DEFAULT false,
  input_tokens bigint NOT NULL DEFAULT 0 CHECK (input_tokens>=0),
  output_tokens bigint NOT NULL DEFAULT 0 CHECK (output_tokens>=0),
  error_code text NOT NULL DEFAULT '',
  duration_ns bigint NOT NULL DEFAULT 0,
  first_token_ns bigint NOT NULL DEFAULT 0,
  deadline_at timestamptz NOT NULL,
  started_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gateway_attempts_request_idx ON gateway_attempts(request_id,started_at,id);
CREATE INDEX gateway_attempts_run_idx ON gateway_attempts(run_id);
CREATE INDEX gateway_attempts_pending_idx ON gateway_attempts(deadline_at) WHERE state IN ('prepared','dispatched');
CREATE INDEX gateway_attempts_deployment_time_idx ON gateway_attempts(deployment,started_at DESC);
CREATE TABLE gateway_accounts (
  scope_type text NOT NULL,
  scope_id text NOT NULL,
  metric text NOT NULL CHECK (metric IN ('requests','attempts','tokens','cost')),
  window_start timestamptz NOT NULL,
  used bigint NOT NULL DEFAULT 0 CHECK (used>=0),
  reserved bigint NOT NULL DEFAULT 0 CHECK (reserved>=0),
  PRIMARY KEY(scope_type,scope_id,metric,window_start)
);
CREATE TABLE gateway_reservations (
  attempt_id text NOT NULL REFERENCES gateway_attempts(id),
  scope_type text NOT NULL,
  scope_id text NOT NULL,
  metric text NOT NULL,
  window_start timestamptz NOT NULL,
  amount bigint NOT NULL CHECK (amount>=0),
  actual bigint CHECK (actual>=0),
  state text NOT NULL DEFAULT 'reserved' CHECK (state IN ('reserved','settled','released','unknown')),
  PRIMARY KEY(attempt_id,scope_type,scope_id,metric),
  FOREIGN KEY(scope_type,scope_id,metric,window_start) REFERENCES gateway_accounts(scope_type,scope_id,metric,window_start)
);
CREATE TABLE gateway_ledger (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  attempt_id text NOT NULL REFERENCES gateway_attempts(id),
  event_key text NOT NULL UNIQUE,
  kind text NOT NULL,
  data jsonb NOT NULL CHECK (jsonb_typeof(data)='object'),
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gateway_ledger_attempt_idx ON gateway_ledger(attempt_id,id);
CREATE TABLE gateway_sessions (
  id text NOT NULL UNIQUE,
  digest text PRIMARY KEY CHECK (length(digest)=64),
  csrf_digest text NOT NULL CHECK (length(csrf_digest)=64),
  credential_epoch text NOT NULL CHECK (length(credential_epoch)=64),
  created_at timestamptz NOT NULL DEFAULT now(),
  idle_until timestamptz NOT NULL,
  expires_at timestamptz NOT NULL,
  revoked boolean NOT NULL DEFAULT false
);
CREATE INDEX gateway_sessions_expiry_idx ON gateway_sessions(expires_at);
CREATE TABLE gateway_login_attempts (
  scope text NOT NULL,
  window_start timestamptz NOT NULL,
  attempts integer NOT NULL CHECK (attempts>0),
  PRIMARY KEY(scope,window_start)
);
CREATE TABLE gateway_audit (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  actor text NOT NULL,
  action text NOT NULL,
  target text NOT NULL,
  data jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(data)='object'),
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gateway_audit_time_idx ON gateway_audit(created_at DESC,id);
CREATE TABLE gateway_usage_daily (
  day date NOT NULL,
  project_id text NOT NULL,
  model text NOT NULL,
  attempts bigint NOT NULL DEFAULT 0,
  input_tokens bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cost_micros bigint NOT NULL DEFAULT 0,
  unknown_count bigint NOT NULL DEFAULT 0,
  unpriced_count bigint NOT NULL DEFAULT 0,
  PRIMARY KEY(day,project_id,model)
);
COMMIT;
