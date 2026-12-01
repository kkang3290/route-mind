// Package app assembles the service; schema changes remain a separate DDL job.
package app

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v2/transport/http"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kkang3290/route-mind/internal/config"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/data/postgres"
	rediscoordination "github.com/kkang3290/route-mind/internal/data/redis"
	"github.com/kkang3290/route-mind/internal/migration"
	"github.com/kkang3290/route-mind/internal/server"
	"github.com/kkang3290/route-mind/internal/tools"
	"github.com/kkang3290/route-mind/internal/webui"
	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/providers/anthropic"
	"github.com/kkang3290/route-mind/pkg/llm/providers/openai"
	"github.com/kkang3290/route-mind/pkg/llm/providers/transport"
)

type Runtime struct {
	HTTP         *kratoshttp.Server
	pool         *pgxpool.Pool
	providers    []*transport.Client
	coordination *rediscoordination.Coordinator
	cancel       context.CancelFunc
	done         chan struct{}
	once         sync.Once
}

func Open(parent context.Context, r *config.Runtime, logger *slog.Logger) (runtime *Runtime, resultErr error) {
	if r == nil || r.Catalog == nil {
		return nil, errors.New("validated runtime configuration is required")
	}
	ctx, cancel := context.WithCancel(parent)
	runtime = &Runtime{cancel: cancel, done: make(chan struct{})}
	defer func() {
		if resultErr != nil {
			cancel()
			if runtime.coordination != nil {
				_ = runtime.coordination.Close()
			}
			if runtime.pool != nil {
				runtime.pool.Close()
			}
			for _, p := range runtime.providers {
				p.Close()
			}
		}
	}()
	cfg := r.Config
	var store *postgres.Store
	var managed *postgres.Managed
	var appliedRevision int64
	var resourceEpoch string
	var resolve func(context.Context, cp.State) (server.Dependencies, error)
	var reportInstance func(context.Context) error
	catalog, policy := r.Catalog, cfg.Agent
	if cfg.App.Mode != "gateway" {
		var e error
		runtime.pool, e = openPool(ctx, r)
		if e != nil {
			return runtime, e
		}
		startup, stop := context.WithTimeout(ctx, 10*time.Second)
		e = migration.CheckManagedSchema(startup, runtime.pool, cfg.Database.Schema)
		stop()
		if e != nil {
			return runtime, errors.New("database schema unavailable or incompatible; run the separate migration and grant jobs")
		}
		store, e = postgres.New(runtime.pool, cfg.Database.Schema, postgres.Options{MaxRuns: cfg.Database.MaxRuns, MaxRunsPerPrincipal: cfg.Database.MaxRunsPerPrincipal})
		if e != nil {
			return runtime, e
		}
		registry, spec := bootstrapManifest(r)
		resourceEpoch = spec.ResourceEpoch
		managed, e = postgres.NewManaged(runtime.pool, cfg.Database.Schema, registry, spec.ResourceEpoch)
		if e != nil {
			return runtime, e
		}
		state, e := managed.Current(ctx)
		if e != nil {
			return runtime, e
		}
		rev, e := managed.Revision(ctx, state.DesiredRevision)
		if e != nil {
			return runtime, e
		}
		if e = managed.ValidateDocument(rev.Document); e != nil {
			return runtime, e
		}
		catalog, e = llm.NewCatalog(rev.Document.Models)
		if e != nil {
			return runtime, e
		}
		a := rev.Document.Agent
		appliedRevision = rev.ID
		policy = config.Agent{DecisionModel: a.DecisionModel, Models: a.Models, Providers: a.Providers, Limits: a.Limits}
	}
	clients := map[string]llm.Provider{}
	for _, p := range cfg.Providers {
		opts := transport.Options{BaseURL: p.BaseURL, APIKey: r.ProviderKeys[p.ID], AllowHTTP: p.AllowHTTP}
		var client *transport.Client
		var e error
		if p.Format == "openai" {
			client, e = openai.New(opts)
		} else {
			client, e = anthropic.New(opts)
		}
		if e != nil {
			return runtime, e
		}
		clients[p.ID] = client
		runtime.providers = append(runtime.providers, client)
	}
	options := llm.GatewayOptions{MaxConcurrent: cfg.Gateway.MaxConcurrent, ProviderConcurrent: cfg.Gateway.ProviderConcurrent, Retries: cfg.Gateway.Retries, CircuitFailures: cfg.Gateway.CircuitFailures, CircuitCooldown: time.Duration(cfg.Gateway.CircuitCooldownSeconds) * time.Second}
	if logger != nil {
		options.Trace = func(c context.Context, s llm.AttemptTrace) {
			logger.InfoContext(c, "upstream_span", "trace_id", s.TraceID, "span_id", s.SpanID, "request_id", s.RequestID, "attempt_id", s.AttemptID, "model", s.Model, "deployment", s.Deployment, "provider", s.Provider, "resource", s.Resource, "phase", s.Phase, "error_code", s.ErrorCode, "upstream_request_id", s.UpstreamRequestID, "duration_ms", s.Duration.Milliseconds(), "first_token_ms", s.FirstToken.Milliseconds(), "usage_known", s.UsageKnown, "delivery_failed", s.DeliveryFailed)
		}
	}
	options.ProviderResources = map[string]string{}
	for _, p := range cfg.Providers {
		resource := p.Resource
		if resource == "" {
			resource = p.ID
		}
		options.ProviderResources[p.ID] = resource
	}
	if managed != nil {
		options.Lifecycle = managed
	}
	if cfg.Coordination.Mode == "redis" {
		identities := make([]rediscoordination.ProviderIdentity, 0, len(cfg.Providers))
		for _, p := range cfg.Providers {
			identities = append(identities, rediscoordination.ProviderIdentity{ID: p.ID, Format: p.Format, Endpoint: p.BaseURL})
		}
		resourcePolicy := rediscoordination.Policy{Resources: options.ProviderResources, RequestLimit: cfg.Server.MaxConcurrent, PrincipalLimit: cfg.Server.PerPrincipalConcurrent, RatePerMinute: cfg.Server.RatePerMinute, Burst: cfg.Server.Burst, UpstreamLimit: cfg.Gateway.MaxConcurrent, ProviderLimit: cfg.Gateway.ProviderConcurrent, CircuitFailures: cfg.Gateway.CircuitFailures, CircuitCooldown: options.CircuitCooldown, Providers: identities}
		var e error
		runtime.coordination, e = rediscoordination.New(ctx, r.RedisURL, cfg.Coordination, resourcePolicy)
		if e != nil {
			return runtime, e
		}
		options.Controller = runtime.coordination.Upstream()
	}
	gateway, e := llm.NewGateway(catalog, clients, options)
	if e != nil {
		return runtime, e
	}
	var registry *agent.ToolRegistry
	var engine *agent.Engine
	if cfg.App.Mode != "gateway" {
		registry, e = tools.Registry()
		if e != nil {
			return runtime, e
		}
		decider, err := agent.NewLLMDecider(gateway, policy.DecisionModel, policy.Limits.DecisionTokens)
		if err != nil {
			return runtime, err
		}
		engine, e = agent.NewEngine(catalog, gateway, decider, registry)
		if e != nil {
			return runtime, e
		}
	}
	dependencies := server.Dependencies{Catalog: catalog, Gateway: gateway, Engine: engine, Tools: registry, Policy: policy, GatewayOnly: cfg.App.Mode == "gateway"}
	if store != nil {
		dependencies.Store = store
	}
	dependencies.Ready = func(c context.Context) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if managed != nil {
			state, err := managed.Current(c)
			if err != nil {
				return err
			}
			if state.Draining {
				return llm.Failure("not_ready", "gateway is draining", 503)
			}
			if resolve != nil {
				if _, err = resolve(c, state); err != nil {
					return err
				}
			} else if _, err = managed.Revision(c, state.DesiredRevision); err != nil {
				return err
			}
		}
		if runtime.coordination != nil {
			return runtime.coordination.Ready(c)
		}
		return nil
	}
	credentials := []server.Credential{}
	if managed == nil {
		for _, p := range cfg.Principals {
			credentials = append(credentials, server.Credential{Principal: p, Key: r.Keys[p.ID]})
		}
	}
	httpOptions := server.Options{Server: cfg.Server, Principals: credentials, Logger: logger}
	if runtime.coordination != nil {
		httpOptions.Admission = runtime.coordination.Admission()
		httpOptions.CoordinationMetrics = runtime.coordination.WriteMetrics
	}
	if managed != nil {
		httpOptions.Managed = managed
		if cfg.Admin.Enabled {
			httpOptions.Admin = &server.AdminOptions{Store: managed, Config: cfg.Admin, Credential: r.AdminSecret}
			httpOptions.Console = webui.Handler()
		}
		var mu sync.Mutex
		cachedRevision := appliedRevision
		cached := dependencies
		resolve = func(c context.Context, state cp.State) (server.Dependencies, error) {
			mu.Lock()
			defer mu.Unlock()
			if state.DesiredRevision == cachedRevision {
				return cached, nil
			}
			rev, err := managed.Revision(c, state.DesiredRevision)
			if err != nil {
				return server.Dependencies{}, err
			}
			if rev.State != "published" {
				return server.Dependencies{}, llm.Failure("not_ready", "published revision unavailable", 503)
			}
			if err = managed.ValidateDocument(rev.Document); err != nil {
				return server.Dependencies{}, err
			}
			cat, err := llm.NewCatalog(rev.Document.Models)
			if err != nil {
				return server.Dependencies{}, err
			}
			view, err := gateway.View(cat)
			if err != nil {
				return server.Dependencies{}, err
			}
			a := rev.Document.Agent
			p := config.Agent{DecisionModel: a.DecisionModel, Models: a.Models, Providers: a.Providers, Limits: agent.NormalizeLimits(a.Limits)}
			d, err := agent.NewLLMDecider(view, p.DecisionModel, p.Limits.DecisionTokens)
			if err != nil {
				return server.Dependencies{}, err
			}
			en, err := agent.NewEngine(cat, view, d, registry)
			if err != nil {
				return server.Dependencies{}, err
			}
			cached = server.Dependencies{Catalog: cat, Gateway: view, Engine: en, Tools: registry, Store: store, Policy: p, Ready: dependencies.Ready}
			cachedRevision = rev.ID
			return cached, nil
		}
		httpOptions.Resolve = resolve
		instanceID := "instance_" + llm.NewAttemptID()
		reportInstance = func(c context.Context) error {
			state, err := managed.Current(c)
			if err == nil {
				_, err = resolve(c, state)
			}
			mu.Lock()
			revision := cachedRevision
			mu.Unlock()
			instance := cp.Instance{ID: instanceID, ResourceEpoch: resourceEpoch, AppliedRevision: &revision}
			if err != nil {
				instance.ErrorCode = llm.AsError(err).Code
			}
			heartbeatErr := managed.Heartbeat(c, instance)
			if err != nil {
				return err
			}
			return heartbeatErr
		}
		if e = reportInstance(ctx); e != nil {
			return runtime, e
		}
	}
	runtime.HTTP, e = server.New(httpOptions, dependencies)
	if e != nil {
		return runtime, e
	}
	runtime.HTTP.Server.BaseContext = func(net.Listener) context.Context { return ctx }
	runtime.HTTP.Server.RegisterOnShutdown(cancel)
	go func() {
		defer close(runtime.done)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		lastRetention := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if reportInstance != nil {
					if err := reportInstance(ctx); err != nil && ctx.Err() == nil && logger != nil {
						logger.Error("instance_refresh_failed", "code", llm.AsError(err).Code)
					}
				}
				if store != nil {
					if err := store.Reap(ctx, 64); err != nil && ctx.Err() == nil && logger != nil {
						logger.Error("run_maintenance_failed", "code", llm.AsError(err).Code)
					}
				}
				if managed != nil {
					if time.Since(lastRetention) >= time.Minute {
						lastRetention = time.Now()
						if err := managed.RetainMetadata(ctx, postgres.Retention{DetailDays: cfg.Retention.DetailDays, AuditDays: cfg.Retention.AuditDays}, 64); err != nil && ctx.Err() == nil && logger != nil {
							logger.Error("metadata_retention_failed", "code", llm.AsError(err).Code)
						}
					}
					if err := managed.ReapAccounting(ctx, 64); err != nil && ctx.Err() == nil && logger != nil {
						logger.Error("accounting_maintenance_failed", "code", llm.AsError(err).Code)
					}
				}
			}
		}
	}()
	return runtime, nil
}
func (r *Runtime) Close() {
	r.once.Do(func() {
		r.cancel()
		<-r.done
		if r.coordination != nil {
			_ = r.coordination.Close()
		}
		for _, p := range r.providers {
			p.Close()
		}
		if r.pool != nil {
			r.pool.Close()
		}
	})
}
