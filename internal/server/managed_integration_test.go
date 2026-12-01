//go:build integration

package server_test

import (
	"context"
	"encoding/json"
	"github.com/kkang3290/route-mind/internal/config"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/data/postgres"
	"github.com/kkang3290/route-mind/internal/migration"
	"github.com/kkang3290/route-mind/internal/server"
	"github.com/kkang3290/route-mind/internal/testutil"
	"github.com/kkang3290/route-mind/migrations"
	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/providers/openai"
	"github.com/kkang3290/route-mind/pkg/llm/providers/transport"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestManagedNativeStructuredAndEmbeddingAccountRealHTTPDispatches(t *testing.T) {
	ctx := context.Background()
	dsn, pool, schema := testutil.Database(t)
	migr, e := migration.Open(ctx, dsn, migration.Options{Schema: schema, Source: migrations.Files})
	if e != nil {
		t.Fatal(e)
	}
	defer migr.Close()
	if e = migr.Up(ctx); e != nil {
		t.Fatal(e)
	}
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			_, _ = w.Write([]byte(`{"model":"native","data":[{"index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"native","choices":[{"message":{"role":"assistant","content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
	}))
	defer upstream.Close()
	managed, e := postgres.NewManaged(pool, schema, cp.Registry{Connections: []cp.Connection{{ID: "p", Resource: "p", Format: "openai"}}}, "test")
	if e != nil {
		t.Fatal(e)
	}
	price := &llm.Price{Version: "test", InputMicros: 1000000, OutputMicros: 1000000, Demo: true}
	models := []llm.Model{{ID: "small", MaxInputBytes: 262144, MaxOutputTokens: 4096, Deployments: []llm.Deployment{{ID: "chat", Provider: "p", Upstream: "native", JSONMode: true, StructuredProfile: llm.StructuredProfileOpenAI, Price: price}}}, {ID: "embed", Kind: "embedding", MaxInputBytes: 32768, Deployments: []llm.Deployment{{ID: "embedding", Provider: "p", Upstream: "native", Dimensions: true, Price: price}}}}
	if e = managed.Bootstrap(ctx, cp.BootstrapSpec{Digest: cp.Digest("test"), ResourceEpoch: "test", Document: cp.Document{Models: models, Agent: cp.AgentSettings{DecisionModel: "small", Models: []string{"small"}, Providers: []string{"p"}}}, Principals: []cp.BootstrapPrincipal{{ID: "alice", KeyDigest: cp.Digest("alice-key"), Models: []string{"small", "embed"}, Providers: []string{"p"}, AllowAgent: true}}}); e != nil {
		t.Fatal(e)
	}
	cat, _ := llm.NewCatalog(models)
	client, e := openai.New(transport.Options{BaseURL: upstream.URL + "/v1", APIKey: "local-only", AllowHTTP: true})
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	g, e := llm.NewGateway(cat, map[string]llm.Provider{"p": client}, llm.GatewayOptions{Lifecycle: managed})
	if e != nil {
		t.Fatal(e)
	}
	en, e := agent.NewEngine(cat, g, agent.RuleDecider{}, nil)
	if e != nil {
		t.Fatal(e)
	}
	store, _ := postgres.New(pool, schema, postgres.Options{})
	h, e := server.New(server.Options{Managed: managed, Server: config.Server{Address: "127.0.0.1:0", RatePerMinute: 10000, Burst: 100}}, server.Dependencies{Catalog: cat, Gateway: g, Engine: en, Store: store, Policy: config.Agent{Models: []string{"small"}, Providers: []string{"p"}, Limits: agent.DefaultLimits()}})
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range []struct {
		path, body string
		status     int
	}{{"/v1/agent/runs", `{"input":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"stream":true,"response_format":{"type":"json_object"}}`, 400}} {
		before := calls.Load()
		w := nativeRequest(h, "POST", v.path, v.body, "alice-key", "structured-stream-rejected")
		if w.Code != v.status || calls.Load() != before {
			t.Fatalf("structured streaming performed work: %d calls=%d %s", w.Code, calls.Load()-before, w.Body.String())
		}
	}
	for _, v := range []struct {
		path, body string
		status     int
	}{{"/v1/embeddings", `{"model":"embed","input":"hi","dimensions":2}`, 200}, {"/v1/chat/completions", `{"model":"small","messages":[{"role":"user","content":"hi"}],"max_tokens":32,"response_format":{"type":"json_object"}}`, 200}, {"/v1/agent/runs", `{"input":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"response_format":{"type":"json_object"}}`, 201}} {
		w := nativeRequest(h, "POST", v.path, v.body, "alice-key", "native-structured")
		if w.Code != v.status {
			t.Fatalf("%s: %d %s", v.path, w.Code, w.Body.String())
		}
	}
	var attempts, known, requests int64
	if e = pool.QueryRow(ctx, "SELECT count(*),count(*) FILTER (WHERE usage_known AND state='settled' AND cost_micros>0) FROM "+schema+".gateway_attempts").Scan(&attempts, &known); e != nil {
		t.Fatal(e)
	}
	if e = pool.QueryRow(ctx, "SELECT count(*) FROM "+schema+".gateway_requests WHERE status='completed'").Scan(&requests); e != nil {
		t.Fatal(e)
	}
	if attempts != calls.Load() || known != attempts || requests != 3 || attempts < 3 {
		t.Fatalf("dispatch/settlement mismatch: calls=%d attempts=%d known=%d requests=%d", calls.Load(), attempts, known, requests)
	}
}

func TestManagedLedgerCoversDirectAutoNativeAndDuplicateHTTP(t *testing.T) {
	ctx := context.Background()
	dsn, pool, schema := testutil.Database(t)
	migr, e := migration.Open(ctx, dsn, migration.Options{Schema: schema, Source: migrations.Files})
	if e != nil {
		t.Fatal(e)
	}
	defer migr.Close()
	if e = migr.Up(ctx); e != nil {
		t.Fatal(e)
	}
	managed, e := postgres.NewManaged(pool, schema, cp.Registry{Connections: []cp.Connection{{ID: "p", Resource: "p", Format: "openai"}}}, "test")
	if e != nil {
		t.Fatal(e)
	}
	models := []llm.Model{{ID: "small", Provider: "p", Upstream: "native", MaxInputBytes: 262144, MaxOutputTokens: 4096, Tools: true, ForcedTools: true, Stream: true}}
	if e = managed.Bootstrap(ctx, cp.BootstrapSpec{Digest: cp.Digest("test"), ResourceEpoch: "test", Document: cp.Document{Models: models, Agent: cp.AgentSettings{DecisionModel: "small", Models: []string{"small"}, Providers: []string{"p"}}}, Principals: []cp.BootstrapPrincipal{{ID: "alice", KeyDigest: cp.Digest("alice-key"), Models: []string{"small"}, Providers: []string{"p"}, AllowAgent: true}}}); e != nil {
		t.Fatal(e)
	}
	c, _ := llm.NewCatalog(models)
	p := &nativeProvider{}
	g, _ := llm.NewGateway(c, map[string]llm.Provider{"p": p}, llm.GatewayOptions{Lifecycle: managed})
	en, _ := agent.NewEngine(c, g, agent.RuleDecider{}, nil)
	store, _ := postgres.New(pool, schema, postgres.Options{})
	h, e := server.New(server.Options{Managed: managed, Server: config.Server{Address: "127.0.0.1:0", RatePerMinute: 10000, Burst: 100}}, server.Dependencies{Catalog: c, Gateway: g, Engine: en, Store: store, Policy: config.Agent{Models: []string{"small"}, Providers: []string{"p"}, Limits: agent.DefaultLimits()}})
	if e != nil {
		t.Fatal(e)
	}
	for _, model := range []string{"small", "auto"} {
		w := nativeRequest(h, "POST", "/v1/chat/completions", `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}],"max_tokens":32}`, "alice-key", "")
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", model, w.Code, w.Body.String())
		}
	}
	body := `{"input":[{"role":"user","content":[{"type":"text","text":"ask client"}]}],"tools":[{"executor":"client","name":"local","parameters":{"type":"object"}}],"tool_choice":{"mode":"required"}}`
	w := nativeRequest(h, "POST", "/v1/agent/runs", body, "alice-key", "create-1")
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var snapshot struct {
		ID           string `json:"id"`
		Revision     int64  `json:"revision"`
		PendingTools []struct {
			ID string `json:"id"`
		} `json:"required_actions"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &snapshot); e != nil {
		t.Fatal(e)
	}
	before := p.calls.Load()
	dup := nativeRequest(h, "POST", "/v1/agent/runs", body, "alice-key", "create-1")
	if dup.Code != 200 || p.calls.Load() != before {
		t.Fatalf("duplicate dispatched: %d %s", dup.Code, dup.Body.String())
	}
	// The persisted public snapshot deliberately remaps provider tool IDs.
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(w.Body.Bytes(), &raw)
	if len(snapshot.PendingTools) != 1 {
		t.Fatalf("missing client batch: %s", w.Body.String())
	}
	resume, _ := json.Marshal(map[string]any{"revision": snapshot.Revision, "results": []map[string]any{{"call_id": snapshot.PendingTools[0].ID, "content": "client ok"}}})
	w = nativeRequest(h, "POST", "/v1/agent/runs/"+snapshot.ID+"/tool-results", string(resume), "alice-key", "resume-1")
	if w.Code != 200 {
		t.Fatalf("resume: %d %s", w.Code, w.Body.String())
	}
	var attempts, requests, uncorrelated int64
	for query, dest := range map[string]*int64{"SELECT count(*) FROM " + schema + ".gateway_attempts": &attempts, "SELECT count(*) FROM " + schema + ".gateway_requests": &requests, "SELECT count(*) FROM " + schema + ".gateway_attempts WHERE phase IN ('work','respond') AND run_id=''": &uncorrelated} {
		if e = pool.QueryRow(ctx, query).Scan(dest); e != nil {
			t.Fatal(e)
		}
	}
	if attempts != p.calls.Load() || requests != 5 || uncorrelated != 0 {
		t.Fatalf("ledger gap: attempts=%d upstream=%d requests=%d uncorrelated=%d", attempts, p.calls.Load(), requests, uncorrelated)
	}
}
