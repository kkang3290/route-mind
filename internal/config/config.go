// Package config loads an operator-owned file; secrets are resolved only through
// explicit environment-variable references, never supplied by API callers.
package config

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/kkang3290/route-mind/internal/reliability"
	"github.com/kkang3290/route-mind/internal/tools"
	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
	"gopkg.in/yaml.v3"
)

type Server struct {
	LocalConcurrent        int    `yaml:"local_concurrent" json:"-"`
	Address                string `yaml:"address"`
	AllowInsecureLocal     bool   `yaml:"allow_insecure_local"`
	MaxBodyBytes           int    `yaml:"max_body_bytes"`
	RequestSeconds         int    `yaml:"request_seconds"`
	WriteSeconds           int    `yaml:"write_seconds"`
	MaxConcurrent          int    `yaml:"max_concurrent"`
	PerPrincipalConcurrent int    `yaml:"per_principal_concurrent"`
	RatePerMinute          int    `yaml:"rate_per_minute"`
	Burst                  int    `yaml:"burst"`
}
type Principal struct {
	ID          string   `yaml:"id"`
	KeyEnv      string   `yaml:"key_env"`
	AllowAgent  bool     `yaml:"allow_agent"`
	Models      []string `yaml:"models"`
	Providers   []string `yaml:"providers"`
	ServerTools []string `yaml:"server_tools"`
}
type Provider struct {
	Resource  string `yaml:"resource"`
	ID        string `yaml:"id"`
	Format    string `yaml:"format"`
	BaseURL   string `yaml:"base_url"`
	KeyEnv    string `yaml:"key_env"`
	AllowHTTP bool   `yaml:"allow_http"`
}
type Agent struct {
	DecisionModel string       `yaml:"decision_model"`
	Models        []string     `yaml:"models"`
	Providers     []string     `yaml:"providers"`
	Limits        agent.Limits `yaml:"limits"`
}
type Database struct {
	URLEnv              string `yaml:"url_env"`
	Schema              string `yaml:"schema"`
	AllowInsecure       bool   `yaml:"allow_insecure"`
	MaxConnections      int32  `yaml:"max_connections"`
	MaxRuns             int    `yaml:"max_runs"`
	MaxRunsPerPrincipal int    `yaml:"max_runs_per_principal"`
}
type Gateway struct {
	LocalConcurrent        int `yaml:"local_concurrent" json:"-"`
	MaxConcurrent          int `yaml:"max_concurrent"`
	ProviderConcurrent     int `yaml:"provider_concurrent"`
	Retries                int `yaml:"retries"`
	CircuitFailures        int `yaml:"circuit_failures"`
	CircuitCooldownSeconds int `yaml:"circuit_cooldown_seconds"`
}

type App struct {
	Role      string `yaml:"role"`
	Analytics bool   `yaml:"analytics"`

	Mode string `yaml:"mode"`
}

func (a Admin) ProxyNetworks() ([]netip.Prefix, error) {
	var nets []netip.Prefix
	for _, raw := range a.TrustedProxyCIDRs {
		p, err := netip.ParsePrefix(raw)
		if err != nil || p.Bits() == 0 || p != p.Masked() {
			return nil, fmt.Errorf("admin.trusted_proxy_cidrs must contain explicit network prefixes")
		}
		nets = append(nets, p)
	}
	return nets, nil
}

type Admin struct {
	TrustedProxyCIDRs  []string `yaml:"trusted_proxy_cidrs"`
	Enabled            bool     `yaml:"enabled"`
	Origin             string   `yaml:"origin"`
	KeyEnv             string   `yaml:"key_env"`
	AllowInsecureLocal bool     `yaml:"allow_insecure_local"`
	SessionSeconds     int      `yaml:"session_seconds"`
	IdleSeconds        int      `yaml:"idle_seconds"`
}
type Retention struct {
	DetailDays int `yaml:"detail_days"`
	AuditDays  int `yaml:"audit_days"`
}
type Config struct {
	Retention    Retention            `yaml:"retention"`
	App          App                  `yaml:"app"`
	Admin        Admin                `yaml:"admin"`
	Coordination reliability.Settings `yaml:"coordination"`
	Gateway      Gateway              `yaml:"gateway"`
	Server       Server               `yaml:"server"`
	Principals   []Principal          `yaml:"principals"`
	Providers    []Provider           `yaml:"providers"`
	Models       []llm.Model          `yaml:"models"`
	Agent        Agent                `yaml:"agent"`
	Database     Database             `yaml:"database"`
}
type Runtime struct {
	RequestShards []string `yaml:"-" json:"-"`
	AdminSecret   string   `json:"-" yaml:"-"`
	Config        Config
	Catalog       *llm.Catalog
	Keys          map[string]string `json:"-" yaml:"-"`
	ProviderKeys  map[string]string `json:"-" yaml:"-"`
	RedisURL      string            `json:"-" yaml:"-"`
	DatabaseURL   string            `json:"-" yaml:"-"`
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
var schemaName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

func defaultInt(v *int, d int) {
	if *v == 0 {
		*v = d
	}
}
func secret(env func(string) string, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("credential environment reference is required")
	}
	v := env(name)
	if strings.TrimSpace(v) == "" || len(v) > 8192 || strings.ContainsAny(v, "\r\n") {
		return "", fmt.Errorf("credential environment variable %s is missing or invalid", name)
	}
	return v, nil
}
func Load(path string, env func(string) string) (*Runtime, error) {
	return loadConfiguration(path, env, true)
}

// LoadServing omits retired bootstrap inference secrets in managed full mode.
// Static gateway mode still requires its configured inference keys.
func LoadServing(path string, env func(string) string) (*Runtime, error) {
	return loadConfiguration(path, env, false)
}
func loadConfiguration(path string, env func(string) string, importing bool) (*Runtime, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, fmt.Errorf("open configuration: %w", e)
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if e != nil || len(data) > 1<<20 {
		return nil, fmt.Errorf("configuration unreadable or exceeds 1 MiB")
	}
	c := Config{Coordination: reliability.DefaultSettings(), Gateway: Gateway{MaxConcurrent: 32, ProviderConcurrent: 8, Retries: 1, CircuitFailures: 5, CircuitCooldownSeconds: 15}}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if e = decoder.Decode(&c); e != nil {
		return nil, fmt.Errorf("invalid configuration YAML: %w", e)
	}
	var extra any
	if e = decoder.Decode(&extra); e != io.EOF {
		return nil, fmt.Errorf("configuration must contain exactly one YAML document")
	}
	if env == nil {
		env = os.Getenv
	}
	if c.App.Mode == "" {
		c.App.Mode = "full"
	}
	if c.App.Mode != "full" && c.App.Mode != "gateway" {
		return nil, fmt.Errorf("app.mode must be full or gateway")
	}
	switch c.App.Role {
	case "", "all":
	case "admin", "worker", "inference":
		if c.App.Mode != "full" {
			return nil, fmt.Errorf("split roles require full mode")
		}
	default:
		return nil, fmt.Errorf("invalid app.role")
	}
	defaultInt(&c.Retention.DetailDays, 30)
	defaultInt(&c.Retention.AuditDays, 90)
	if c.Retention.DetailDays < 1 || c.Retention.DetailDays > 3650 || c.Retention.AuditDays < 1 || c.Retention.AuditDays > 3650 {
		return nil, fmt.Errorf("metadata retention must be between 1 and 3650 days")
	}
	s := &c.Server
	if s.Address == "" {
		s.Address = "127.0.0.1:8000"
	}
	host, _, e := net.SplitHostPort(s.Address)
	if e != nil {
		return nil, fmt.Errorf("invalid HTTP listen address")
	}
	isProd := strings.EqualFold(strings.TrimSpace(env("APP_ENV")), "production")
	ip := net.ParseIP(host)
	if s.AllowInsecureLocal && (isProd || ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("unauthenticated development mode requires a literal loopback listen address outside production")
	}
	defaultInt(&s.MaxBodyBytes, 1<<20)
	defaultInt(&s.RequestSeconds, 180)
	defaultInt(&s.WriteSeconds, 15)
	defaultInt(&s.MaxConcurrent, 32)
	defaultInt(&s.PerPrincipalConcurrent, 4)
	defaultInt(&s.RatePerMinute, 60)
	defaultInt(&s.Burst, 10)
	if s.MaxBodyBytes < 1024 || s.MaxBodyBytes > 2<<20 || s.RequestSeconds < 2 || s.RequestSeconds > 3600 || s.WriteSeconds < 1 || s.WriteSeconds > 300 || s.MaxConcurrent < 1 || s.MaxConcurrent > 1000000 || s.LocalConcurrent < 0 || s.LocalConcurrent > s.MaxConcurrent || s.PerPrincipalConcurrent < 1 || s.PerPrincipalConcurrent > s.MaxConcurrent || s.RatePerMinute < 1 || s.Burst < 1 {
		return nil, fmt.Errorf("invalid server resource limits")
	}
	catalog, e := llm.NewCatalog(c.Models)
	if e != nil {
		return nil, e
	}
	r := &Runtime{Catalog: catalog, Keys: map[string]string{}, ProviderKeys: map[string]string{}}
	if err := c.Coordination.Validate(); err != nil {
		return nil, err
	}
	g := c.Gateway
	if g.MaxConcurrent < 1 || g.MaxConcurrent > 1000000 || g.LocalConcurrent < 0 || g.LocalConcurrent > g.MaxConcurrent || g.ProviderConcurrent < 1 || g.ProviderConcurrent > g.MaxConcurrent || g.Retries < 0 || g.Retries > 3 || g.CircuitFailures < 0 || g.CircuitFailures > 1000 || g.CircuitCooldownSeconds < 1 || g.CircuitCooldownSeconds > 300 {
		return nil, fmt.Errorf("invalid gateway resource limits")
	}
	// Bound refill arithmetic and the amount of state an operator can reserve.
	if s.Burst > 1000000 || s.RatePerMinute > 100000000 {
		return nil, fmt.Errorf("server rate limits exceed supported bounds")
	}
	if c.Coordination.Mode == "redis" {
		if s.MaxConcurrent > 4096 && s.LocalConcurrent == 0 || g.MaxConcurrent > 4096 && g.LocalConcurrent == 0 {
			return nil, fmt.Errorf("large clusters require explicit local_concurrent caps")
		}
		if len(c.Coordination.ShardEnvs) > 32 || len(c.Coordination.ShardEnvs)*s.PerPrincipalConcurrent > s.MaxConcurrent {
			return nil, fmt.Errorf("invalid Redis request shard count")
		}
		seenShards := map[string]bool{}
		for _, key := range c.Coordination.ShardEnvs {
			if seenShards[key] || len(c.Coordination.Namespace) > 57 {
				return nil, fmt.Errorf("request shards require distinct environment names and a namespace of at most 57 characters")
			}
			seenShards[key] = true
			u, err := secret(env, key)
			if err != nil {
				return nil, err
			}
			if err = reliability.ValidateRedisURL(u, c.Coordination.AllowInsecureLocal, env("APP_ENV") == "production"); err != nil {
				return nil, err
			}
			r.RequestShards = append(r.RequestShards, u)
		}
		r.RedisURL, e = secret(env, c.Coordination.URLEnv)
		if e != nil {
			return nil, e
		}
		if e = reliability.ValidateRedisURL(r.RedisURL, c.Coordination.AllowInsecureLocal, env("APP_ENV") == "production"); e != nil {
			return nil, e
		}
	}
	if c.Coordination.Mode == "local" && (s.MaxConcurrent > 4096 || g.MaxConcurrent > 4096 || s.LocalConcurrent > 0 || g.LocalConcurrent > 0 || len(c.Coordination.ShardEnvs) > 0) {
		return nil, fmt.Errorf("distributed capacity requires Redis")
	}
	providerIDs := map[string]bool{}
	providerFormats := map[string]string{}
	providerResources := map[string]string{}
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Resource == "" {
			p.Resource = p.ID
		}
		if !identifier.MatchString(p.Resource) {
			return nil, fmt.Errorf("invalid provider quota resource")
		}
		if !identifier.MatchString(p.ID) || providerIDs[p.ID] || (p.Format != "openai" && p.Format != "anthropic") {
			return nil, fmt.Errorf("invalid or duplicate provider")
		}
		providerIDs[p.ID] = true
		providerFormats[p.ID] = p.Format
		providerResources[p.ID] = p.Resource
		if p.BaseURL != "" {
			u, e := url.Parse(p.BaseURL)
			if e != nil || u.Opaque != "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				return nil, fmt.Errorf("invalid provider base URL")
			}
			if u.Scheme != "https" {
				ip := net.ParseIP(u.Hostname())
				if u.Scheme != "http" || !p.AllowHTTP || isProd || (u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())) {
					return nil, fmt.Errorf("provider requires HTTPS; plaintext is explicit loopback development only")
				}
			}
		}
		if c.App.Role == "admin" || c.App.Role == "worker" {
			// Non-inference roles never call upstream providers and should not hold provider secrets.
			if p.KeyEnv == "" {
				return nil, fmt.Errorf("missing provider credential reference")
			}
			continue
		}
		key, e := secret(env, p.KeyEnv)
		if e != nil {
			return nil, e
		}
		r.ProviderKeys[p.ID] = key
	}
	c.Models = catalog.Models()
	for i := range c.Models {
		m := &c.Models[i]
		for j := range m.Deployments {
			deployment := &m.Deployments[j]
			if deployment.Resource == deployment.Provider {
				deployment.Resource = providerResources[deployment.Provider]
			}
			if deployment.Resource != providerResources[deployment.Provider] {
				return nil, fmt.Errorf("deployment must use its registered provider quota resource")
			}
			if !providerIDs[deployment.Provider] {
				return nil, fmt.Errorf("deployment references an unknown provider")
			}
			format := providerFormats[deployment.Provider]
			if m.Kind == "embedding" && format != "openai" {
				return nil, fmt.Errorf("embedding deployments require an OpenAI connection")
			}
			if (deployment.JSONMode || deployment.JSONSchema) && (m.Kind != "chat" || format != "openai" || deployment.StructuredProfile != llm.StructuredProfileOpenAI) {
				return nil, fmt.Errorf("structured output requires a verified OpenAI chat profile")
			}
		}
	}
	catalog, e = llm.NewCatalog(c.Models)
	if e != nil {
		return nil, e
	}
	r.Catalog = catalog
	if c.App.Mode == "gateway" {
		c.Agent.Models = nil
		c.Agent.Providers = nil
		for _, m := range catalog.Models() {
			c.Agent.Models = append(c.Agent.Models, m.ID)
		}
		for _, p := range c.Providers {
			c.Agent.Providers = append(c.Agent.Providers, p.ID)
		}
		c.Agent.DecisionModel = catalog.Models()[0].ID
		for i := range c.Principals {
			c.Principals[i].AllowAgent = false
		}
	}
	c.Agent.Limits = agent.NormalizeLimits(c.Agent.Limits)
	if c.Agent.Limits.RetentionSeconds < c.Agent.Limits.DeadlineSeconds || c.Agent.Limits.DeadlineSeconds > 3600 || c.Agent.Limits.MaxSteps > 64 || c.Agent.Limits.MaxCalls > 256 || c.Agent.Limits.MaxHistoryBytes > 1<<20 {
		return nil, fmt.Errorf("invalid agent limits")
	}
	decision, ok := catalog.Get(c.Agent.DecisionModel)
	if c.App.Mode != "gateway" {
		if !ok || decision.Kind != "chat" || c.Agent.DecisionModel == "auto" || decision.MaxOutputTokens < c.Agent.Limits.DecisionTokens {
			return nil, fmt.Errorf("a concrete, capable decision model is required")
		}
		if len(c.Agent.Models) == 0 || len(c.Agent.Providers) == 0 {
			return nil, fmt.Errorf("agent model and provider allowlists are required")
		}
		for _, p := range c.Agent.Providers {
			if !providerIDs[p] {
				return nil, fmt.Errorf("unknown agent provider")
			}
		}
		if !decision.Permits(c.Agent.Providers) {
			return nil, fmt.Errorf("decision provider is outside the agent data-flow allowlist")
		}
		for _, id := range c.Agent.Models {
			m, ok := catalog.Get(id)
			if !ok || m.Kind != "chat" || !m.Permits(c.Agent.Providers) {
				return nil, fmt.Errorf("invalid agent execution candidate")
			}
		}
	}
	registry, e := tools.Registry()
	if e != nil {
		return nil, e
	}
	ids := map[string]bool{}
	keys := map[string]bool{}
	if len(c.Principals) == 0 && !s.AllowInsecureLocal && (importing || c.App.Mode == "gateway") {
		return nil, fmt.Errorf("at least one authenticated principal is required")
	}
	if len(c.Principals) > 128 {
		return nil, fmt.Errorf("too many principals")
	}
	for i := range c.Principals {
		p := &c.Principals[i]
		if !identifier.MatchString(p.ID) || ids[p.ID] || p.ID == "local-development" {
			return nil, fmt.Errorf("invalid or duplicate principal")
		}
		ids[p.ID] = true
		if importing || c.App.Mode == "gateway" {
			key, e := secret(env, p.KeyEnv)
			if e != nil {
				return nil, e
			}
			if keys[key] {
				return nil, fmt.Errorf("API keys must map to exactly one principal")
			}
			keys[key] = true
			r.Keys[p.ID] = key
		}
		if len(p.Models) == 0 {
			p.Models = append([]string(nil), c.Agent.Models...)
		}
		if len(p.Providers) == 0 {
			p.Providers = append([]string(nil), c.Agent.Providers...)
		}
		for _, id := range p.Models {
			m, ok := catalog.Get(id)
			if !ok || !m.Permits(p.Providers) {
				return nil, fmt.Errorf("principal references an unavailable model")
			}
		}
		for _, id := range p.Providers {
			if !providerIDs[id] {
				return nil, fmt.Errorf("principal references an unknown provider")
			}
		}
		if p.AllowAgent && !decision.Permits(p.Providers) {
			return nil, fmt.Errorf("principal cannot send agent context to the decision provider")
		}
		for _, name := range p.ServerTools {
			if _, ok := registry.Spec(name); !ok {
				return nil, fmt.Errorf("unknown built-in server tool")
			}
		}
	}
	if c.Admin.Enabled {
		if c.App.Mode != "full" {
			return nil, fmt.Errorf("administration requires full mode")
		}
		a := &c.Admin
		if _, err := a.ProxyNetworks(); err != nil {
			return nil, err
		}
		u, err := url.Parse(a.Origin)
		if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.String() != a.Origin {
			return nil, fmt.Errorf("admin origin must be an exact canonical origin without a path")
		}
		if u.Scheme != "https" {
			ip := net.ParseIP(u.Hostname())
			if u.Scheme != "http" || !a.AllowInsecureLocal || ip == nil || !ip.IsLoopback() || env("APP_ENV") == "production" {
				return nil, fmt.Errorf("administration requires HTTPS except explicit literal-loopback development")
			}
		}
		r.AdminSecret, e = secret(env, a.KeyEnv)
		if e != nil {
			return nil, e
		}
		if len(r.AdminSecret) < 32 {
			return nil, fmt.Errorf("admin credential must contain at least 32 random bytes of text")
		}
		for _, v := range r.Keys {
			if v == r.AdminSecret {
				return nil, fmt.Errorf("admin credential must be independent of inference keys")
			}
		}
		for _, v := range r.ProviderKeys {
			if v == r.AdminSecret {
				return nil, fmt.Errorf("admin credential must be independent of provider keys")
			}
		}
		defaultInt(&a.SessionSeconds, 28800)
		defaultInt(&a.IdleSeconds, 1800)
		if a.SessionSeconds < 300 || a.SessionSeconds > 86400 || a.IdleSeconds < 60 || a.IdleSeconds > a.SessionSeconds {
			return nil, fmt.Errorf("invalid admin session lifetime")
		}
	}
	if c.App.Mode == "gateway" {
		r.Config = c
		return r, nil
	}
	d := &c.Database
	if d.URLEnv == "" {
		d.URLEnv = "DATABASE_URL"
	}
	if d.Schema == "" {
		d.Schema = "public"
	}
	if !schemaName.MatchString(d.Schema) {
		return nil, fmt.Errorf("invalid database schema")
	}
	if d.MaxConnections == 0 {
		d.MaxConnections = 16
	}
	defaultInt(&d.MaxRuns, 4096)
	defaultInt(&d.MaxRunsPerPrincipal, 128)
	if d.MaxConnections < 1 || d.MaxConnections > 256 || d.MaxRuns < 1 || d.MaxRunsPerPrincipal < 1 {
		return nil, fmt.Errorf("invalid database limits")
	}
	r.DatabaseURL, e = secret(env, d.URLEnv)
	if e != nil {
		return nil, e
	}
	u, e := url.Parse(r.DatabaseURL)
	if e != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" {
		return nil, fmt.Errorf("database URL must be a PostgreSQL URL")
	}
	sslModes := u.Query()["sslmode"]
	if !d.AllowInsecure && (len(sslModes) != 1 || sslModes[0] != "verify-full") {
		return nil, fmt.Errorf("database TLS requires sslmode=verify-full unless explicitly configured for insecure development")
	}
	if d.AllowInsecure && isProd {
		return nil, fmt.Errorf("insecure database transport is forbidden in production")
	}
	r.Config = c
	return r, nil
}
