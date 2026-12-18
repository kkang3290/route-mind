package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
)

type ManagedDB interface {
	DB
	Query(context.Context, string, ...any) (pgx.Rows, error)
}
type Managed struct {
	Analytics    *Warehouse
	db           ManagedDB
	schema       string
	registry     cp.Registry
	epoch        string
	estimator    llm.TokenEstimator
	analysisDays int
}

type ManagedOptions struct {
	DetailDays int
	Estimator  llm.TokenEstimator
}

func NewManaged(db ManagedDB, schema string, registry cp.Registry, epoch string, options ...ManagedOptions) (*Managed, error) {
	if db == nil || !safeSchema.MatchString(schema) || epoch == "" || len(options) > 1 {
		return nil, llm.Invalid("invalid managed store configuration")
	}
	b, _ := json.Marshal(registry)
	var copy cp.Registry
	if e := json.Unmarshal(b, &copy); e != nil {
		return nil, e
	}
	var estimator llm.TokenEstimator
	days := 30
	if len(options) == 1 {
		estimator = options[0].Estimator
		if d := options[0].DetailDays; d > 0 {
			days = min(days, d)
		}
	}
	return &Managed{analysisDays: days, db: db, schema: schema, registry: copy, epoch: epoch, estimator: estimator}, nil
}
func (m *Managed) table(name string) string { return pgx.Identifier{m.schema, name}.Sanitize() }
func (m *Managed) Registry() cp.Registry {
	b, _ := json.Marshal(m.registry)
	var r cp.Registry
	_ = json.Unmarshal(b, &r)
	return r
}
func managedErr(e error) error {
	if e == nil {
		return nil
	}
	var known *llm.Error
	if errors.As(e, &known) {
		return e
	}
	var pe *pgconn.PgError
	if errors.As(e, &pe) {
		switch pe.Code {
		case "RM429":
			return quotaExhausted()
		case "23505":
			return llm.Failure("conflict", "resource already exists or revision changed", 409)
		case "23503", "23514", "22003":
			return llm.Invalid("resource references or values are invalid")
		}
	}
	return &llm.Error{Control: true, Code: "storage_unavailable", Message: "managed storage is unavailable; external operations are not replayed", Status: 503, Cause: e}
}
func (m *Managed) tx(parent context.Context, f func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	tx, e := m.db.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return managedErr(e)
	}
	defer tx.Rollback(context.Background())
	if e = f(ctx, tx); e != nil {
		return managedErr(e)
	}
	return managedErr(tx.Commit(ctx))
}
func audit(ctx context.Context, tx pgx.Tx, table, actor, action, target string, data any) error {
	if actor == "" {
		actor = "operator"
	}
	b, e := json.Marshal(data)
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, "INSERT INTO "+table+" (actor,action,target,data) VALUES($1,$2,$3,$4)", actor, action, target, b)
	return e
}
func (m *Managed) ValidateDocument(d cp.Document) error {
	c, e := llm.NewCatalog(d.Models)
	if e != nil {
		return e
	}
	if len(d.Models) > 256 {
		return llm.Invalid("too many logical models")
	}
	for _, model := range c.Models() {
		if !cp.ValidID(model.ID) {
			return llm.Invalid("invalid model identifier")
		}
		for _, deployment := range model.Deployments {
			found := false
			for _, p := range m.registry.Connections {
				if p.ID == deployment.Provider {
					if model.Kind == "embedding" && p.Format != "openai" {
						return llm.Invalid("embedding deployments require the OpenAI embedding adapter")
					}
					if deployment.JSONMode || deployment.JSONSchema {
						if p.Format != "openai" || deployment.StructuredProfile != llm.StructuredProfileOpenAI || model.Kind != "chat" {
							return llm.Invalid("structured output requires a verified native chat adapter profile")
						}
					}
					resource := p.Resource
					if resource == "" {
						resource = p.ID
					}
					if deployment.Resource != resource {
						return llm.Invalid("deployment quota-resource binding requires an operator drain/restart")
					}
					found = true
				}
			}
			if !found {
				return llm.Invalid("deployment references a provider outside the bootstrap registry")
			}
		}
	}
	decision, ok := c.Get(d.Agent.DecisionModel)
	if !ok || decision.Kind != "chat" || decision.MaxOutputTokens < agent.NormalizeLimits(d.Agent.Limits).DecisionTokens {
		return llm.Invalid("a capable concrete decision model is required")
	}
	if len(d.Agent.Models) == 0 || len(d.Agent.Providers) == 0 {
		return llm.Invalid("agent routing allowlists are required")
	}
	if !decision.Permits(d.Agent.Providers) {
		return llm.Invalid("decision provider is outside the agent allowlist")
	}
	for _, id := range d.Agent.Models {
		model, ok := c.Get(id)
		if !ok || model.Kind != "chat" || !model.Permits(d.Agent.Providers) {
			return llm.Invalid("invalid agent model allowlist")
		}
	}
	limits := agent.NormalizeLimits(d.Agent.Limits)
	if limits.MaxSteps > 64 || limits.MaxCalls > 256 || limits.DeadlineSeconds > 3600 || limits.MaxHistoryBytes > 1<<20 || limits.RetentionSeconds < limits.DeadlineSeconds {
		return llm.Invalid("invalid agent limits")
	}
	return nil
}
func (m *Managed) Bootstrap(parent context.Context, s cp.BootstrapSpec) error {
	if e := m.ValidateDocument(s.Document); e != nil {
		return e
	}
	if !hashPattern.MatchString(s.Digest) || s.ResourceEpoch != m.epoch || len(s.Principals) == 0 || len(s.Principals) > 128 {
		return llm.Invalid("invalid bootstrap manifest")
	}
	return m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", m.schema+":bootstrap"); e != nil {
			return e
		}
		var old string
		e := tx.QueryRow(ctx, "SELECT bootstrap_digest FROM "+m.table("gateway_state")+" WHERE id=1").Scan(&old)
		if e == nil {
			if old != s.Digest {
				return llm.Failure("bootstrap_conflict", "managed state already exists; bootstrap never overwrites it", 409)
			}
			return nil
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return e
		}
		if _, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_tenants")+" (id,name) VALUES('default','Default tenant'); INSERT INTO "+m.table("gateway_projects")+" (id,tenant_id,name) VALUES('default','default','Default project')"); e != nil {
			return e
		}
		for _, p := range s.Principals {
			if !cp.ValidID(p.ID) || !hashPattern.MatchString(p.KeyDigest) || len(p.Models) == 0 || len(p.Providers) == 0 {
				return llm.Invalid("invalid bootstrap principal")
			}
			if _, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_principals")+" (id,project_id,name,models,providers,allow_agent,server_tools) VALUES($1,'default',$1,$2,$3,$4,$5)", p.ID, p.Models, p.Providers, p.AllowAgent, nonNil(p.ServerTools)); e != nil {
				return e
			}
			prefix := p.KeyPrefix
			if len(prefix) > 24 {
				prefix = prefix[:24]
			}
			if _, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_keys")+" (id,principal_id,name,digest,prefix) VALUES($1,$2,'Imported bootstrap key',$3,$4)", "bootstrap_"+p.ID, p.ID, p.KeyDigest, prefix); e != nil {
				return e
			}
		}
		doc, _ := json.Marshal(s.Document)
		var revision int64
		if e = tx.QueryRow(ctx, "INSERT INTO "+m.table("gateway_revisions")+" (state,document,published_at) VALUES('published',$1,now()) RETURNING id", doc).Scan(&revision); e != nil {
			return e
		}
		if e = m.recordBindings(ctx, tx, s.Document); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_state")+" (id,desired_revision,bootstrap_digest,resource_epoch) VALUES(1,$1,$2,$3)", revision, s.Digest, s.ResourceEpoch); e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), "operator", "bootstrap", "gateway", map[string]any{"revision": revision, "principals": len(s.Principals)})
	})
}
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
func (m *Managed) Current(parent context.Context) (cp.State, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	var s cp.State
	e := m.db.QueryRow(ctx, "SELECT revision,desired_revision,resource_epoch,draining,updated_at FROM "+m.table("gateway_state")+" WHERE id=1").Scan(&s.Revision, &s.DesiredRevision, &s.ResourceEpoch, &s.Draining, &s.UpdatedAt)
	if errors.Is(e, pgx.ErrNoRows) {
		return s, llm.Failure("bootstrap_required", "managed state is uninitialized; run route-mind bootstrap after migrations", 503)
	}
	if e != nil {
		return s, managedErr(e)
	}
	if s.ResourceEpoch != m.epoch {
		return s, &llm.Error{Control: true, Code: "coordination_policy_mismatch", Message: "bootstrap resource registry differs from this instance", Status: 503}
	}
	return s, nil
}
func (m *Managed) Revision(parent context.Context, id int64) (cp.Revision, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	return m.revision(ctx, m.db, id)
}

type rowQuery interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (m *Managed) revision(ctx context.Context, q rowQuery, id int64) (cp.Revision, error) {
	var r cp.Revision
	var document []byte
	e := q.QueryRow(ctx, "SELECT id,version,state,document,source_revision,created_at,published_at FROM "+m.table("gateway_revisions")+" WHERE id=$1", id).Scan(&r.ID, &r.Version, &r.State, &document, &r.SourceRevision, &r.CreatedAt, &r.PublishedAt)
	if errors.Is(e, pgx.ErrNoRows) {
		return r, llm.Failure("not_found", "configuration revision not found", 404)
	}
	if e != nil {
		return r, managedErr(e)
	}
	if e = json.Unmarshal(document, &r.Document); e != nil {
		return r, managedErr(e)
	}
	return r, nil
}
func (m *Managed) Authenticate(parent context.Context, key string) (cp.Identity, error) {
	if len(key) == 0 || len(key) > 8192 {
		return cp.Identity{}, llm.Failure("unauthorized", "invalid API credentials", 401)
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	return m.identity(ctx, m.db, cp.Digest(key), false, false)
}
func (m *Managed) identity(ctx context.Context, q rowQuery, value string, byID, lock bool) (cp.Identity, error) {
	var id cp.Identity
	var enabled, personal bool
	var tenant, project, principal, key string
	var tm, pm, nm, km, tp, pp, np, kp []string
	var policies [4][]byte
	where := "k.digest=$1"
	if byID {
		where = "k.id=$1"
	}
	query := "SELECT t.id,p.id,n.id,k.id,(t.enabled AND p.enabled AND n.enabled AND k.enabled AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp())),t.models,p.models,n.models,k.models,t.providers,p.providers,n.providers,k.providers,t.policy,p.policy,n.policy,k.policy,n.allow_agent,n.server_tools,EXISTS(SELECT FROM " + m.table("gateway_members") + " WHERE principal_id=n.id) FROM " + m.table("gateway_keys") + " k JOIN " + m.table("gateway_principals") + " n ON n.id=k.principal_id JOIN " + m.table("gateway_projects") + " p ON p.id=n.project_id JOIN " + m.table("gateway_tenants") + " t ON t.id=p.tenant_id WHERE " + where
	if lock {
		query += " FOR SHARE OF t,p,n,k"
	}
	e := q.QueryRow(ctx, query, value).Scan(&tenant, &project, &principal, &key, &enabled, &tm, &pm, &nm, &km, &tp, &pp, &np, &kp, &policies[0], &policies[1], &policies[2], &policies[3], &id.AllowAgent, &id.ServerTools, &personal)
	if errors.Is(e, pgx.ErrNoRows) || e == nil && !enabled {
		return id, llm.Failure("unauthorized", "invalid or inactive API credentials", 401)
	}
	if e != nil {
		return id, managedErr(e)
	}
	if personal {
		var group string
		var gm, gp []string
		var allow bool
		var data []byte
		sql := "SELECT g.id,g.models,g.providers,g.policy,g.allow_agent FROM " + m.table("gateway_members") + " b JOIN " + m.table("gateway_groups") + " g ON g.id=b.group_id JOIN " + m.table("gateway_users") + " u ON b.user_id=u.id JOIN " + m.table("gateway_bindings") + " a ON a.group_id=g.id JOIN " + m.table("gateway_roles") + " r ON r.id=a.role_id WHERE b.principal_id=$1 AND b.active AND g.project_id=$2 AND g.enabled AND u.enabled AND u.password_hash IS NOT NULL AND 'inference.use'=ANY(r.permissions) LIMIT 1"
		if lock {
			sql += " FOR SHARE OF b,g,u,a,r"
		}
		e = q.QueryRow(ctx, sql, principal, project).Scan(&group, &gm, &gp, &data, &allow)
		if errors.Is(e, pgx.ErrNoRows) {
			return id, llm.Failure("permission_denied", "inactive membership", 403)
		}
		if e != nil {
			return id, managedErr(e)
		}
		var policy cp.Policy
		if e = json.Unmarshal(data, &policy); e != nil {
			return id, managedErr(e)
		}
		id.Scopes = append(id.Scopes, cp.Scope{Kind: "group", ID: group, Policy: policy})
		id.AllowAgent = id.AllowAgent && allow
		nm = cp.Intersect(nm, gm)
		np = cp.Intersect(np, gp)
	}
	id.Models = cp.Intersect(nm, tm, pm, km)
	id.Providers = cp.Intersect(np, tp, pp, kp)
	if len(id.Models) == 0 || len(id.Providers) == 0 {
		return id, llm.Failure("permission_denied", "no permitted model route", 403)
	}
	ids := []string{tenant, project, principal, key}
	kinds := []string{"tenant", "project", "principal", "key"}
	for i, b := range policies {
		var policy cp.Policy
		if e = json.Unmarshal(b, &policy); e != nil {
			return id, managedErr(e)
		}
		id.Scopes = append(id.Scopes, cp.Scope{Kind: kinds[i], ID: ids[i], Policy: policy})
	}
	id.Metadata = llm.CallMetadata{TenantID: tenant, ProjectID: project, PrincipalID: principal, KeyID: key, AllowedModels: append([]string(nil), id.Models...), AllowedProviders: append([]string(nil), id.Providers...), Restricted: true}
	return id, nil
}
func (m *Managed) authorizeAttempt(ctx context.Context, tx pgx.Tx, s llm.AttemptSpec) (cp.Identity, error) {
	id, e := m.identity(ctx, tx, s.Metadata.KeyID, true, true)
	if e != nil {
		if llm.AsError(e).Status == 401 {
			return id, &llm.Error{Control: true, Code: "permission_denied", Message: "credential was revoked or disabled", Status: 403}
		}
		return id, e
	}
	if id.Metadata.PrincipalID != s.Metadata.PrincipalID || id.Metadata.ProjectID != s.Metadata.ProjectID || id.Metadata.TenantID != s.Metadata.TenantID || !slices.Contains(id.Providers, s.Deployment.Provider) {
		return id, &llm.Error{Control: true, Code: "permission_denied", Message: "attempt violates current routing permissions", Status: 403}
	}
	if s.Purpose == "decision" {
		r, e := m.revision(ctx, tx, s.Metadata.Revision)
		if e != nil {
			return id, e
		}
		if !id.AllowAgent || r.Document.Agent.DecisionModel != s.Model {
			return id, llm.Failure("permission_denied", "decision model is not authorized", 403)
		}
	} else if !slices.Contains(id.Models, s.Model) {
		return id, &llm.Error{Control: true, Code: "permission_denied", Message: "model permission was revoked", Status: 403}
	}
	if s.Purpose == "work" || s.Purpose == "respond" {
		if !id.AllowAgent {
			return id, llm.Failure("permission_denied", "agent permission was revoked", 403)
		}
	}
	return id, nil
}
