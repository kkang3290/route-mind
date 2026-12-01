package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kkang3290/route-mind/internal/config"
)

const valid = `server:
  address: 127.0.0.1:8000
principals:
  - id: alice
    key_env: GATEWAY_KEY
    allow_agent: true
    models: [small]
    providers: [p]
providers:
  - id: p
    format: openai
    base_url: https://provider.example/v1
    key_env: PROVIDER_KEY
models:
  - id: small
    provider: p
    upstream: native
    max_input_bytes: 262144
    max_output_tokens: 4096
    stream: true
agent:
  decision_model: small
  models: [small]
  providers: [p]
database:
  url_env: DATABASE_URL
  schema: public
  allow_insecure: true
`

func environment(name string) string {
	switch name {
	case "GATEWAY_KEY":
		return "gateway-test-key"
	case "PROVIDER_KEY":
		return "provider-test-key"
	case "DATABASE_URL":
		return "postgres://user:local-only@127.0.0.1/route_mind_test?sslmode=disable"
	}
	return ""
}
func load(t *testing.T, text string, env func(string) string) (*config.Runtime, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if e := os.WriteFile(path, []byte(text), 0600); e != nil {
		t.Fatal(e)
	}
	return config.Load(path, env)
}
func TestManagedServingDoesNotReadBootstrapInferenceSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if e := os.WriteFile(path, []byte(valid), 0600); e != nil {
		t.Fatal(e)
	}
	r, e := config.LoadServing(path, func(name string) string {
		if name == "GATEWAY_KEY" {
			t.Fatal("serving reread retired bootstrap inference secret")
		}
		return environment(name)
	})
	if e != nil || len(r.Keys) != 0 {
		t.Fatalf("managed serving credentials: %+v %v", r, e)
	}
	if _, e = config.Load(path, func(name string) string {
		if name == "GATEWAY_KEY" {
			return ""
		}
		return environment(name)
	}); e == nil {
		t.Fatal("bootstrap accepted missing inference import secret")
	}
}

func TestConfigurationAcceptsDeploymentOnlyAliases(t *testing.T) {
	text := strings.Replace(valid, "    provider: p\n    upstream: native", "    deployments:\n      - id: primary\n        provider: p\n        upstream: native\n        stream: true\n      - id: secondary\n        provider: p\n        upstream: alternate\n        stream: true", 1)
	r, e := load(t, text, environment)
	if e != nil {
		t.Fatal(e)
	}
	model, _ := r.Catalog.Get("small")
	if len(model.Deployments) != 2 {
		t.Fatal("deployments not preserved")
	}
}
func TestGatewayModeDoesNotReadDatabaseCredentials(t *testing.T) {
	text := "app:\n  mode: gateway\n" + strings.Replace(valid, "agent:\n  decision_model: small\n  models: [small]\n  providers: [p]\n", "", 1)
	r, e := load(t, text, func(name string) string {
		if name == "DATABASE_URL" {
			t.Fatal("static gateway read a database secret")
		}
		return environment(name)
	})
	if e != nil {
		t.Fatal(e)
	}
	if r.DatabaseURL != "" || r.Config.Principals[0].AllowAgent {
		t.Fatal("gateway mode retained database or agent capability")
	}
}
func TestMetadataRetentionDefaultsAndBounds(t *testing.T) {
	r, e := load(t, valid, environment)
	if e != nil {
		t.Fatal(e)
	}
	if r.Config.Retention.DetailDays != 30 || r.Config.Retention.AuditDays != 90 {
		t.Fatalf("retention defaults: %+v", r.Config.Retention)
	}
	if _, e = load(t, "retention:\n  detail_days: -1\n"+valid, environment); e == nil {
		t.Fatal("negative metadata TTL accepted")
	}
}

func TestOperatorResourcesNormalizeDeploymentBindings(t *testing.T) {
	text := strings.Replace(valid, "    format: openai", "    resource: shared\n    format: openai", 1)
	r, e := load(t, text, environment)
	if e != nil {
		t.Fatal(e)
	}
	m, _ := r.Catalog.Get("small")
	if r.Config.Providers[0].Resource != "shared" || m.Deployments[0].Resource != "shared" {
		t.Fatalf("resource binding not normalized: %+v", m.Deployments)
	}
	bad := strings.Replace(text, "    upstream: native", "    deployments:\n      - id: d\n        provider: p\n        upstream: native\n        resource: invented", 1)
	if _, e = load(t, bad, environment); e == nil {
		t.Fatal("deployment escaped registered pool")
	}
}

func TestGatewayModeSupportsEmbeddingOnlyWithoutDecisionModel(t *testing.T) {
	text := "app:\n  mode: gateway\n" + strings.Replace(valid, "    max_output_tokens: 4096", "    kind: embedding\n    max_output_tokens: 0", 1)
	if _, e := load(t, text, environment); e != nil {
		t.Fatalf("static embedding route incorrectly required chat decision: %v", e)
	}
}
func TestStaticProtocolProfilesAreValidatedBeforeServing(t *testing.T) {
	for _, scenario := range []string{"unverified_schema", "anthropic_embedding"} {
		t.Run(scenario, func(t *testing.T) {
			text := "app:\n  mode: gateway\n" + valid
			if scenario == "unverified_schema" {
				text = strings.Replace(text, "    provider: p\n    upstream: native", "    deployments:\n      - id: d\n        provider: p\n        upstream: native\n        json_schema: true", 1)
			} else {
				text = strings.Replace(text, "format: openai", "format: anthropic", 1)
				text = strings.Replace(text, "    max_output_tokens: 4096", "    kind: embedding\n    max_output_tokens: 4096", 1)
			}
			if _, e := load(t, text, environment); e == nil {
				t.Fatal("unsupported protocol profile accepted")
			}
		})
	}
}

func TestAdminRequiresCanonicalSecureOriginAndIndependentSecret(t *testing.T) {
	for _, origin := range []string{"http://admin.example", "https://admin.example/path", "https://admin.example?x=1"} {
		_, e := load(t, "admin:\n  enabled: true\n  origin: "+origin+"\n  key_env: ADMIN_KEY\n"+valid, func(name string) string {
			if name == "ADMIN_KEY" {
				return "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			}
			return environment(name)
		})
		if e == nil {
			t.Fatalf("unsafe origin accepted: %s", origin)
		}
	}
}
func TestSecureConfigurationAndSecretReferences(t *testing.T) {
	r, e := load(t, valid, environment)
	if e != nil {
		t.Fatal(e)
	}
	if r.Config.Server.RequestSeconds <= 1 || r.ProviderKeys["p"] != "provider-test-key" || r.Keys["alice"] != "gateway-test-key" {
		t.Fatal("runtime config not resolved")
	}
	if _, e = load(t, valid, func(name string) string {
		if name == "GATEWAY_KEY" {
			return ""
		}
		return environment(name)
	}); e == nil || strings.Contains(e.Error(), "provider-test-key") {
		t.Fatal("missing gateway credential not rejected safely")
	}
}
func TestServerToolAllowlistUsesRegisteredTools(t *testing.T) {
	for _, names := range []string{"sum", "lookup", "sum, lookup", "unknown"} {
		t.Run(names, func(t *testing.T) {
			text := strings.Replace(valid, "    providers: [p]", "    providers: [p]\n    server_tools: ["+names+"]", 1)
			_, e := load(t, text, environment)
			if (e != nil) != (names == "unknown") {
				t.Fatalf("server_tools=%s: %v", names, e)
			}
		})
	}
}

func TestConfigurationRejectsRecursiveRoutingAndUnknownFields(t *testing.T) {
	for _, text := range []string{strings.Replace(valid, "decision_model: small", "decision_model: auto", 1), strings.Replace(valid, "address: 127.0.0.1:8000", "address: 0.0.0.0:8000\n  allow_insecure_local: true", 1), valid + "typo_option: true\n", strings.Replace(valid, "id: small", "id: auto", 1)} {
		if _, e := load(t, text, environment); e == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
}
