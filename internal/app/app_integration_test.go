//go:build integration

package app_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kkang3290/route-mind/internal/app"
	"github.com/kkang3290/route-mind/internal/config"
	"github.com/kkang3290/route-mind/internal/migration"
	"github.com/kkang3290/route-mind/internal/testutil"
	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func runtimeConfig(t *testing.T) (*config.Runtime, *atomic.Int64) {
	t.Helper()
	calls := new(atomic.Int64)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"up","model":"native","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
	}))
	t.Cleanup(mock.Close)
	models := []llm.Model{{ID: "small", Provider: "p", Upstream: "native", MaxInputBytes: 262144, MaxOutputTokens: 4096, Stream: true}}
	c, _ := llm.NewCatalog(models)
	return &config.Runtime{Catalog: c, Keys: map[string]string{"alice": "inference-test"}, ProviderKeys: map[string]string{"p": "provider-test"}, Config: config.Config{App: config.App{Mode: "full"}, Server: config.Server{Address: "127.0.0.1:0", RatePerMinute: 10000, Burst: 100}, Models: models, Providers: []config.Provider{{ID: "p", Format: "openai", BaseURL: mock.URL + "/v1", KeyEnv: "PROVIDER_KEY", AllowHTTP: true}}, Principals: []config.Principal{{ID: "alice", Models: []string{"small"}, Providers: []string{"p"}, AllowAgent: true}}, Agent: config.Agent{DecisionModel: "small", Models: []string{"small"}, Providers: []string{"p"}, Limits: agent.DefaultLimits()}, Gateway: config.Gateway{MaxConcurrent: 4, ProviderConcurrent: 2, CircuitCooldownSeconds: 15}, Database: config.Database{MaxConnections: 8, MaxRuns: 64, MaxRunsPerPrincipal: 16}}}, calls
}
func infer(t *testing.T, r *app.Runtime, model string) int {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}],"max_tokens":32}`))
	req.Header.Set("Authorization", "Bearer inference-test")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.HTTP.ServeHTTP(w, req)
	return w.Code
}
func TestFullStartupRequiresBootstrapAndNeverResurrectsRevokedKey(t *testing.T) {
	ctx := context.Background()
	dsn, pool, schema := testutil.Database(t)
	m, e := migration.Open(ctx, dsn, migration.Options{Schema: schema})
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	if e = m.Up(ctx); e != nil {
		t.Fatal(e)
	}
	cfg, calls := runtimeConfig(t)
	cfg.DatabaseURL = dsn
	cfg.Config.Database.Schema = schema
	cfg.Config.Admin = config.Admin{Enabled: true, Origin: "https://admin.example", SessionSeconds: 28800, IdleSeconds: 1800}
	cfg.AdminSecret = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if r, e := app.Open(ctx, cfg, nil); e == nil {
		r.Close()
		t.Fatal("full mode started without explicit bootstrap")
	}
	if e = app.Bootstrap(ctx, cfg); e != nil {
		t.Fatal(e)
	}
	r, e := app.Open(ctx, cfg, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	var applied int64
	if e = pool.QueryRow(ctx, "SELECT applied_revision FROM "+schema+".gateway_instances WHERE heartbeat_at>clock_timestamp()-interval '10 seconds'").Scan(&applied); e != nil || applied <= 0 {
		t.Fatalf("instance applied state missing: revision=%d error=%v", applied, e)
	}
	uiRequest := httptest.NewRequest("GET", "https://admin.example/admin/models", nil)
	uiRequest.Header.Set("Accept", "text/html")
	uiResponse := httptest.NewRecorder()
	r.HTTP.ServeHTTP(uiResponse, uiRequest)
	if uiResponse.Code != 200 && !(uiResponse.Code == 503 && strings.Contains(uiResponse.Body.String(), "console_not_built")) {
		t.Fatalf("console route requires inference auth or is absent: %d %s", uiResponse.Code, uiResponse.Body.String())
	}
	login := httptest.NewRequest("POST", "https://admin.example/admin/api/v1/auth/login", strings.NewReader(`{"credential":"`+cfg.AdminSecret+`"}`))
	login.Header.Set("Origin", "https://admin.example")
	login.Header.Set("Content-Type", "application/json")
	logged := httptest.NewRecorder()
	r.HTTP.ServeHTTP(logged, login)
	if logged.Code != 200 || len(logged.Result().Cookies()) != 1 {
		t.Fatalf("admin not mounted: %d %s", logged.Code, logged.Body.String())
	}
	cookieRequest := httptest.NewRequest("GET", "https://admin.example/v1/models", nil)
	cookieRequest.AddCookie(logged.Result().Cookies()[0])
	cookieOnly := httptest.NewRecorder()
	r.HTTP.ServeHTTP(cookieOnly, cookieRequest)
	if cookieOnly.Code != 401 {
		t.Fatal("admin session authenticated inference")
	}
	if status := infer(t, r, "small"); status != 200 {
		t.Fatalf("managed inference status %d", status)
	}
	var attempts int
	if e = pool.QueryRow(ctx, "SELECT count(*) FROM "+schema+".gateway_attempts WHERE state='settled'").Scan(&attempts); e != nil || attempts != 1 {
		t.Fatalf("runtime bypassed ledger: attempts %d err %v", attempts, e)
	}
	if _, e = pool.Exec(ctx, "UPDATE "+schema+".gateway_keys SET enabled=false,revision=revision+1"); e != nil {
		t.Fatal(e)
	}
	if e = app.Bootstrap(ctx, cfg); e != nil {
		t.Fatal(e)
	}
	if status := infer(t, r, "small"); status != 401 || calls.Load() != 1 {
		t.Fatalf("bootstrap resurrected credential: %d calls %d", status, calls.Load())
	}
}
func TestGatewayRuntimeDoesNotRequirePostgresAndDisablesAuto(t *testing.T) {
	cfg, calls := runtimeConfig(t)
	cfg.Config.App.Mode = "gateway"
	cfg.DatabaseURL = ""
	r, e := app.Open(context.Background(), cfg, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	if status := infer(t, r, "small"); status != 200 {
		t.Fatalf("static status %d", status)
	}
	if status := infer(t, r, "auto"); status != 501 || calls.Load() != 1 {
		t.Fatalf("gateway enabled agent: status %d calls %d", status, calls.Load())
	}
}
