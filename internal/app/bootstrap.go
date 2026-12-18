package app

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kkang3290/route-mind/internal/config"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/data/postgres"
	"github.com/kkang3290/route-mind/internal/migration"
)

func openPool(ctx context.Context, r *config.Runtime) (*pgxpool.Pool, error) {
	db, e := pgxpool.ParseConfig(r.DatabaseURL)
	if e != nil {
		return nil, errors.New("invalid database connection configuration")
	}
	if r.Config.App.Analytics {
		db.ConnConfig.RuntimeParams["route_mind.analytics"] = "on"
	}
	db.MaxConns = r.Config.Database.MaxConnections
	db.MinConns = 0
	db.ConnConfig.ConnectTimeout = 5 * time.Second
	db.MaxConnIdleTime = 5 * time.Minute
	db.MaxConnLifetime = 30 * time.Minute
	db.ConnConfig.RuntimeParams["search_path"] = r.Config.Database.Schema
	db.ConnConfig.RuntimeParams["application_name"] = "route-mind"
	db.ConnConfig.RuntimeParams["statement_timeout"] = "5000"
	db.ConnConfig.RuntimeParams["lock_timeout"] = "1000"
	db.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "5000"
	return pgxpool.NewWithConfig(ctx, db)
}
func bootstrapManifest(r *config.Runtime) (cp.Registry, cp.BootstrapSpec) {
	var registry cp.Registry
	resources := map[string][]string{}
	for _, p := range r.Config.Providers {
		resource := p.Resource
		if resource == "" {
			resource = p.ID
		}
		registry.Connections = append(registry.Connections, cp.Connection{ID: p.ID, Format: p.Format, BaseURL: p.BaseURL, CredentialRef: p.KeyEnv, Resource: resource})
		resources[resource] = append(resources[resource], p.ID)
	}
	for id, providers := range resources {
		sort.Strings(providers)
		registry.Resources = append(registry.Resources, cp.QuotaResource{ID: id, Providers: providers})
	}
	sort.Slice(registry.Resources, func(i, j int) bool { return registry.Resources[i].ID < registry.Resources[j].ID })
	sort.Slice(registry.Connections, func(i, j int) bool { return registry.Connections[i].ID < registry.Connections[j].ID })
	infrastructure := r.Config.Gateway
	infrastructure.Retries = 0 // Retry bounds do not define a shared capacity pool.
	resource, _ := json.Marshal(struct {
		ProtocolVersion                           int
		Registry                                  cp.Registry
		Gateway                                   config.Gateway
		RequestLimit, PrincipalLimit, Rate, Burst int
		Coordination                              any
	}{2, registry, infrastructure, r.Config.Server.MaxConcurrent, r.Config.Server.PerPrincipalConcurrent, r.Config.Server.RatePerMinute, r.Config.Server.Burst, r.Config.Coordination})
	spec := cp.BootstrapSpec{Document: cp.Document{Models: r.Config.Models, Agent: cp.AgentSettings{DecisionModel: r.Config.Agent.DecisionModel, Models: r.Config.Agent.Models, Providers: r.Config.Agent.Providers, Limits: r.Config.Agent.Limits}}, ResourceEpoch: cp.Digest(string(resource))}
	for _, p := range r.Config.Principals {
		key := r.Keys[p.ID]
		prefix := "bootstrap"
		if len(key) >= 32 {
			prefix = key[:11]
		}
		spec.Principals = append(spec.Principals, cp.BootstrapPrincipal{ID: p.ID, Models: p.Models, Providers: p.Providers, ServerTools: p.ServerTools, AllowAgent: p.AllowAgent, KeyDigest: cp.Digest(key), KeyPrefix: prefix})
	}
	b, _ := json.Marshal(spec)
	spec.Digest = cp.Digest(string(b))
	return registry, spec
}

// InstallResources changes only the offline resource epoch; identities, policies,
// published routing history and all accounting holds remain untouched.
func InstallResources(ctx context.Context, r *config.Runtime, expected int64, previous string) (cp.State, error) {
	if r == nil || r.Config.App.Mode == "gateway" {
		return cp.State{}, errors.New("resource installation requires full mode")
	}
	pool, e := openPool(ctx, r)
	if e != nil {
		return cp.State{}, e
	}
	defer pool.Close()
	if e = migration.CheckManagedSchema(ctx, pool, r.Config.Database.Schema); e != nil {
		return cp.State{}, e
	}
	registry, spec := bootstrapManifest(r)
	m, e := postgres.NewManaged(pool, r.Config.Database.Schema, registry, spec.ResourceEpoch)
	if e != nil {
		return cp.State{}, e
	}
	// After all old processes have stopped, expiry recovery changes only durable
	// states: it never replays calls or releases uncertain usage holds.
	for range 64 {
		if e = m.ReapAccounting(ctx, 256); e != nil {
			return cp.State{}, e
		}
		var remaining int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{r.Config.Database.Schema, "gateway_attempts"}.Sanitize()+" WHERE state IN ('prepared','dispatched') AND deadline_at<clock_timestamp()").Scan(&remaining); err != nil || remaining == 0 {
			break
		}
	}
	return m.InstallResourceEpoch(ctx, expected, previous, "operator-cli")
}

// Bootstrap is explicit and idempotent; startup never imports or overwrites policy.
func Bootstrap(ctx context.Context, r *config.Runtime) error {
	if r == nil || r.Config.App.Mode == "gateway" {
		return errors.New("bootstrap requires validated full-mode configuration")
	}
	pool, e := openPool(ctx, r)
	if e != nil {
		return e
	}
	defer pool.Close()
	if e = migration.CheckManagedSchema(ctx, pool, r.Config.Database.Schema); e != nil {
		return e
	}
	registry, spec := bootstrapManifest(r)
	m, e := postgres.NewManaged(pool, r.Config.Database.Schema, registry, spec.ResourceEpoch)
	if e != nil {
		return e
	}
	return m.Bootstrap(ctx, spec)
}
