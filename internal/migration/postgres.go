package migration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"time"

	gm "github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
	pgdriver "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/kkang3290/route-mind/migrations"
)

var schemaName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

type Options struct {
	Schema           string
	Source           fs.FS
	LockTimeout      time.Duration
	StatementTimeout time.Duration
}
type Runner struct {
	m *gm.Migrate
}

func Open(ctx context.Context, dsn string, o Options) (*Runner, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.Schema == "" {
		o.Schema = "public"
	}
	if !schemaName.MatchString(o.Schema) {
		return nil, fmt.Errorf("invalid database schema name")
	}
	if o.Source == nil {
		o.Source = migrations.Files
	}
	if o.LockTimeout <= 0 {
		o.LockTimeout = 5 * time.Second
	}
	if o.StatementTimeout <= 0 {
		o.StatementTimeout = 30 * time.Second
	}
	config, e := pgx.ParseConfig(dsn)
	if e != nil {
		return nil, fmt.Errorf("invalid migration database configuration")
	}
	config.ConnectTimeout = 5 * time.Second
	config.RuntimeParams["search_path"] = o.Schema
	config.RuntimeParams["application_name"] = "route-mind-migrate"
	config.RuntimeParams["statement_timeout"] = strconv.FormatInt(o.StatementTimeout.Milliseconds(), 10)
	config.RuntimeParams["lock_timeout"] = strconv.FormatInt(o.LockTimeout.Milliseconds(), 10)
	db := stdlib.OpenDB(*config)
	db.SetMaxOpenConns(1)
	if e = db.PingContext(ctx); e != nil {
		db.Close()
		return nil, fmt.Errorf("migration database unavailable")
	}
	driver, e := pgdriver.WithInstance(db, &pgdriver.Config{SchemaName: o.Schema, MigrationsTable: "schema_migrations", StatementTimeout: o.StatementTimeout})
	if e != nil {
		db.Close()
		return nil, fmt.Errorf("initialize migration metadata: %w", e)
	}
	source, e := iofs.New(o.Source, ".")
	if e != nil {
		driver.Close()
		return nil, e
	}
	m, e := gm.NewWithInstance("iofs", source, "pgx5", rollbackDriver{driver})
	if e != nil {
		source.Close()
		driver.Close()
		return nil, e
	}
	m.LockTimeout = o.LockTimeout
	return &Runner{m: m}, nil
}

// Explicit BEGIN scripts leave a failed transaction open on their pinned session.
// Roll it back without clearing migrate's independently committed dirty marker.
type rollbackDriver struct{ database.Driver }

func (d rollbackDriver) Run(r io.Reader) error {
	e := d.Driver.Run(r)
	if e != nil {
		_ = d.Driver.Run(strings.NewReader("ROLLBACK;"))
	}
	return e
}
func (r *Runner) Close() { r.m.Close() }
func (r *Runner) execute(ctx context.Context, operation func() error) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	done := make(chan error, 1)
	go func() { done <- operation() }()
	select {
	case e := <-done:
		if errors.Is(e, gm.ErrNoChange) {
			return nil
		}
		return e
	case <-ctx.Done():
		select {
		case r.m.GracefulStop <- true:
		default:
		}
		<-done
		return ctx.Err()
	}
}
func (r *Runner) Up(ctx context.Context) error { return r.execute(ctx, r.m.Up) }
func (r *Runner) Down(ctx context.Context, steps int) error {
	if steps <= 0 {
		return fmt.Errorf("explicit positive down step count required")
	}
	return r.execute(ctx, func() error { return r.m.Steps(-steps) })
}

// Force only changes migration metadata. The CLI requires explicit operator acknowledgement.
func (r *Runner) Force(ctx context.Context, version int) error {
	return r.execute(ctx, func() error { return r.m.Force(version) })
}

type State struct {
	Version uint `json:"version"`
	Dirty   bool `json:"dirty"`
	Exists  bool `json:"metadata_exists"`
}

func Status(ctx context.Context, pool *pgxpool.Pool, schema string) (State, error) {
	var s State
	if !schemaName.MatchString(schema) {
		return s, fmt.Errorf("invalid schema")
	}
	query := "SELECT version,dirty FROM " + pgx.Identifier{schema, "schema_migrations"}.Sanitize() + " LIMIT 1"
	e := pool.QueryRow(ctx, query).Scan(&s.Version, &s.Dirty)
	if errors.Is(e, pgx.ErrNoRows) {
		s.Exists = true
		return s, nil
	}
	var pe *pgconn.PgError
	if errors.As(e, &pe) && pe.Code == "42P01" {
		return s, nil
	}
	if e != nil {
		return s, fmt.Errorf("cannot read migration metadata")
	}
	s.Exists = true
	return s, nil
}

// CheckManagedSchema verifies the additive product contract without changing the
// legacy RunStore/library contract checked by CheckSchema.
func CheckManagedSchema(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	if e := CheckSchema(ctx, pool, schema); e != nil {
		return e
	}
	s, e := Status(ctx, pool, schema)
	if e != nil {
		return e
	}
	if s.Version < 20261218000100 {
		return fmt.Errorf("managed schema is outdated; run migrations and reviewed DML grants")
	}
	contracts := map[string]map[string]string{
		"gateway_users":               {"login": "text"},
		"gateway_roles":               {"name": "text"},
		"gateway_groups":              {"name": "text"},
		"gateway_members":             {"user_id": "text"},
		"gateway_bindings":            {"role_id": "text"},
		"gateway_invitations":         {"digest": "text"},
		"gateway_request_ids":         {"id": "text"},
		"gateway_attempt_ids":         {"id": "text"},
		"gateway_budget_credits":      {"available": "bigint"},
		"gateway_holds":               {"attempt_id": "text"},
		"gateway_exports":             {"owner_id": "text", "status": "text", "lease_id": "text", "available_at": "timestamp with time zone"},
		"gateway_minute_accounts":     {"used": "bigint", "reserved": "bigint"},
		"gateway_outbox_quarantine":   {"entity_id": "text"},
		"gateway_outbox":              {"entity": "text", "available_at": "timestamp with time zone", "lease_id": "text"},
		"gateway_run_slots":           {"total": "bigint"},
		"gateway_deployment_bindings": {"deployment_id": "text", "provider": "text", "upstream": "text", "resource": "text"},
		"gateway_tenants":             {"id": "text", "policy": "jsonb", "revision": "bigint"},
		"gateway_projects":            {"tenant_id": "text", "policy": "jsonb"},
		"gateway_principals":          {"project_id": "text", "allow_agent": "boolean"},
		"gateway_keys":                {"digest": "text", "principal_id": "text", "expires_at": "timestamp with time zone"},
		"gateway_revisions":           {"document": "jsonb", "state": "text", "version": "bigint"},
		"gateway_state":               {"platform_initialized": "boolean", "desired_revision": "bigint", "resource_epoch": "text"},
		"gateway_instances":           {"applied_revision": "bigint", "heartbeat_at": "timestamp with time zone"},
		"gateway_requests":            {"fact_revision": "bigint", "id": "text", "deadline_at": "timestamp with time zone"},
		"gateway_attempts":            {"request_id": "text", "spec": "jsonb", "state": "text", "version": "bigint"},
		"gateway_accounts":            {"used": "bigint", "reserved": "bigint", "bucket": "smallint"},
		"gateway_reservations":        {"amount": "bigint", "state": "text"},
		"gateway_ledger":              {"event_key": "text", "data": "jsonb"},
		"gateway_sessions":            {"digest": "text", "csrf_digest": "text", "credential_epoch": "text"},
		"gateway_login_attempts":      {"window_start": "timestamp with time zone", "attempts": "integer"},
		"gateway_audit":               {"actor": "text", "data": "jsonb"},
		"gateway_usage_daily":         {"cost_micros": "bigint", "unknown_count": "bigint"},
	}
	tables := make([]string, 0, len(contracts))
	for table := range contracts {
		tables = append(tables, table)
	}
	// Batch column contract verification in one round-trip.
	actual := map[string]map[string]string{}
	rows, e := pool.Query(ctx, "SELECT table_name,column_name,data_type FROM information_schema.columns WHERE table_schema=$1 AND table_name=ANY($2::text[])", schema, tables)
	if e != nil {
		return fmt.Errorf("cannot read managed schema contract")
	}
	for rows.Next() {
		var t, col, kind string
		if e = rows.Scan(&t, &col, &kind); e != nil {
			rows.Close()
			return fmt.Errorf("cannot read managed schema contract")
		}
		if actual[t] == nil {
			actual[t] = map[string]string{}
		}
		actual[t][col] = kind
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return fmt.Errorf("cannot read managed schema contract")
	}
	for table, columns := range contracts {
		for name, kind := range columns {
			if actual[table][name] != kind {
				return fmt.Errorf("managed schema contract is incompatible: %s.%s", table, name)
			}
		}
	}
	// Batch DML privilege verification in one round-trip.
	qualified := make([]string, len(tables))
	for i, table := range tables {
		qualified[i] = pgx.Identifier{schema, table}.Sanitize()
	}
	pRows, e := pool.Query(ctx, "SELECT t, has_table_privilege(current_user,q,'SELECT') AND has_table_privilege(current_user,q,'INSERT') AND has_table_privilege(current_user,q,'UPDATE') AND has_table_privilege(current_user,q,'DELETE') FROM unnest($1::text[], $2::text[]) AS u(t,q)", tables, qualified)
	if e != nil {
		return fmt.Errorf("cannot check managed DML grants")
	}
	for pRows.Next() {
		var t string
		var allowed bool
		if e = pRows.Scan(&t, &allowed); e != nil {
			pRows.Close()
			return fmt.Errorf("cannot check managed DML grants")
		}
		if !allowed {
			pRows.Close()
			return fmt.Errorf("managed DML grants are missing for %s", t)
		}
	}
	e = pRows.Err()
	pRows.Close()
	if e != nil {
		return fmt.Errorf("cannot check managed DML grants")
	}
	for _, view := range []string{"gateway_facts", "gateway_delivery_facts", "gateway_report_facts"} {
		var allowed bool
		if e = pool.QueryRow(ctx, "SELECT has_table_privilege(current_user,$1,'SELECT')", pgx.Identifier{schema, view}.Sanitize()).Scan(&allowed); e != nil || !allowed {
			return fmt.Errorf("managed read grant is missing for %s", view)
		}
	}
	var creditOK bool
	creditSig := pgx.Identifier{schema, "gateway_credit"}.Sanitize() + "(text,text,timestamptz,smallint,bigint,bigint)"
	if e = pool.QueryRow(ctx, "SELECT has_function_privilege(current_user,$1,'EXECUTE')", creditSig).Scan(&creditOK); e != nil || !creditOK {
		return fmt.Errorf("managed execute grant is missing for gateway_credit")
	}
	return nil
}

// CheckSchema never constructs a migration driver, creates metadata, or executes DDL.
func CheckSchema(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	s, e := Status(ctx, pool, schema)
	if e != nil {
		return e
	}
	if !s.Exists || s.Version < migrations.InitialVersion || s.Dirty {
		return fmt.Errorf("database schema is missing, outdated or dirty; run the migration job")
	}
	contracts := map[string]map[string]string{"agent_runs": {"public_id": "uuid", "revision": "bigint", "state": "jsonb", "operation_id": "uuid", "deadline_at": "timestamp with time zone"}, "agent_steps": {"run_id": "bigint", "attempt": "integer", "usage": "jsonb"}, "agent_tool_calls": {"call_id": "text", "arguments": "jsonb", "result": "jsonb"}, "request_idempotency": {"principal": "text", "key_digest": "text", "request_digest": "text"}}
	tables := []string{"agent_runs", "agent_steps", "agent_tool_calls", "request_idempotency"}
	actual := map[string]map[string]string{}
	rows, e := pool.Query(ctx, "SELECT table_name,column_name,data_type FROM information_schema.columns WHERE table_schema=$1 AND table_name=ANY($2::text[])", schema, tables)
	if e != nil {
		return fmt.Errorf("database schema contract is incompatible; check migrations")
	}
	for rows.Next() {
		var t, col, kind string
		if e = rows.Scan(&t, &col, &kind); e != nil {
			rows.Close()
			return fmt.Errorf("database schema contract is incompatible; check migrations")
		}
		if actual[t] == nil {
			actual[t] = map[string]string{}
		}
		actual[t][col] = kind
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return fmt.Errorf("database schema contract is incompatible; check migrations")
	}
	for table, columns := range contracts {
		for name, kind := range columns {
			if actual[table][name] != kind {
				return fmt.Errorf("database schema contract is incompatible; check migrations")
			}
		}
	}
	var validCount int
	wantConstraints := []string{"agent_runs_public_id_key", "agent_steps_pkey", "agent_tool_calls_pkey", "request_idempotency_pkey"}
	if e = pool.QueryRow(ctx, "SELECT count(*) FROM pg_constraint c JOIN pg_namespace n ON n.oid=c.connamespace WHERE n.nspname=$1 AND c.conname=ANY($2::text[]) AND c.convalidated", schema, wantConstraints).Scan(&validCount); e != nil || validCount != len(wantConstraints) {
		return fmt.Errorf("database constraint contract is incompatible")
	}
	return nil
}
