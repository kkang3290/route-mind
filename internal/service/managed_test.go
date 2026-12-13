package service

import (
	"context"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

type managedBoundary struct {
	denyAuth, denyStart, denyEnd bool
	starts, ends                 int
	request                      cp.RequestStart
	end                          cp.RequestEnd
}

func (m *managedBoundary) Authenticate(_ context.Context, key string) (cp.Identity, error) {
	if m.denyAuth || key != "dynamic-key" {
		return cp.Identity{}, llm.Failure("unauthorized", "inactive", 401)
	}
	return cp.Identity{Metadata: llm.CallMetadata{PrincipalID: "alice", KeyID: "dynamic", TenantID: "t", ProjectID: "p"}, Models: []string{"small"}, Providers: []string{"p"}}, nil
}
func (m *managedBoundary) Current(context.Context) (cp.State, error) {
	return cp.State{DesiredRevision: 42}, nil
}
func (m *managedBoundary) StartRequest(_ context.Context, _ cp.Identity, r cp.RequestStart) error {
	m.starts++
	m.request = r
	if m.denyStart {
		return llm.Failure("budget_exhausted", "quota", 429)
	}
	return nil
}
func (m *managedBoundary) EndRequest(_ context.Context, _ string, result cp.RequestEnd) error {
	m.end = result
	m.ends++
	if m.denyEnd {
		return llm.Failure("storage_unavailable", "unconfirmed", 503)
	}
	return nil
}
func TestHTTPMetricsIncludeAttemptHistogramsWithoutRequestContent(t *testing.T) {
	h, _ := boundary(t, nil)
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"small","messages":[{"role":"user","content":"never-in-metrics"}],"max_tokens":32}`))
	r.Header.Set("Authorization", "Bearer boundary-test")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	r = httptest.NewRequest("GET", "/metrics", nil)
	r.Header.Set("Authorization", "Bearer boundary-test")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "route_mind_attempt_duration_seconds_bucket") || strings.Contains(w.Body.String(), "never-in-metrics") {
		t.Fatalf("missing or unsafe attempt telemetry: %d %s", w.Code, w.Body.String())
	}
}

func TestModelListingUsesDeploymentPermissionIntersection(t *testing.T) {
	raw, _ := boundary(t, nil)
	h := raw.(*Handler)
	c, e := llm.NewCatalog([]llm.Model{{ID: "pool", MaxInputBytes: 4096, MaxOutputTokens: 1024, Deployments: []llm.Deployment{{ID: "q", Provider: "q", Upstream: "n"}, {ID: "p", Provider: "p", Upstream: "n"}}}})
	if e != nil {
		t.Fatal(e)
	}
	h.app.Catalog = c
	h.options.Principals[0].Models = []string{"pool"}
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer boundary-test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"pool"`) {
		t.Fatalf("available alias hidden by legacy provider: %d %s", w.Code, w.Body.String())
	}
}

type brokenDelivery struct{ *httptest.ResponseRecorder }

func (w brokenDelivery) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestManagedInterruptedStreamRecordsDeliveryFailure(t *testing.T) {
	raw, _ := boundary(t, nil)
	h := raw.(*Handler)
	m := &managedBoundary{}
	h.options.Managed = m
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"small","messages":[{"role":"user","content":"hi"}],"max_tokens":32,"stream":true}`))
	r.Header.Set("Authorization", "Bearer dynamic-key")
	r.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(brokenDelivery{httptest.NewRecorder()}, r)
	metrics := httptest.NewRecorder()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))
	get := httptest.NewRequest("GET", "/metrics", nil)
	get.Header.Set("Authorization", "Bearer dynamic-key")
	h.ServeHTTP(metrics, get)
	if !strings.Contains(metrics.Body.String(), `route_mind_inference_requests_total{outcome="delivery_failed"} 1`) {
		t.Error("missing terminal delivery metric")
	}
	if m.end.Delivery != "failed" || m.end.Status != "failed" {
		t.Fatalf("interrupted stream reported as delivered: %+v", m.end)
	}
}

type terminalFailWriter struct{ *httptest.ResponseRecorder }

func (w terminalFailWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "event: run.completed") {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(p)
}

// Only Save is used by advanceRun; other store operations remain deliberately
// unavailable so this fixture cannot silently manufacture a resumed Run.
type checkpointStore struct {
	agent.RunStore
	saves int
}

func (s *checkpointStore) Save(context.Context, *agent.Run) error { s.saves++; return nil }
func TestManagedNativeTerminalWriteFailureIsNotDelivered(t *testing.T) {
	raw, calls := boundary(t, nil)
	h := raw.(*Handler)
	m := &managedBoundary{}
	h.options.Managed = m
	store := &checkpointStore{}
	h.app.Store = store
	run, e := agent.NewRun(llm.Request{Model: "auto", Messages: []llm.Message{llm.TextMessage("user", "hi")}, MaxTokens: 32}, agent.RunOptions{Owner: "alice", AllowedModels: []string{"small"}, AllowedProviders: []string{"p"}})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.WithValue(context.Background(), recordKey{}, &requestRecord{id: "request", started: true})
	r := httptest.NewRequest("POST", "/v1/agent/runs", nil).WithContext(ctx)
	w := terminalFailWriter{httptest.NewRecorder()}
	h.advanceRun(w, r, run, false, true, 201)
	if !strings.Contains(w.Body.String(), "run.output_delta") || strings.Contains(w.Body.String(), "run.completed") || calls.Load() != 1 || store.saves == 0 || run.Status != "completed" {
		t.Fatalf("wrong execution/delivery boundary: status=%s calls=%d saves=%d body=%s", run.Status, calls.Load(), store.saves, w.Body.String())
	}
	if m.end.Delivery != "failed" || m.end.Status != "failed" {
		t.Fatalf("failed terminal write claimed delivery: %+v", m.end)
	}
}

func TestManagedNativeSnapshotRecordsDeliveryFailure(t *testing.T) {
	raw, _ := boundary(t, nil)
	h := raw.(*Handler)
	m := &managedBoundary{}
	h.options.Managed = m
	ctx := context.WithValue(context.Background(), recordKey{}, &requestRecord{id: "request", started: true})
	r := httptest.NewRequest("POST", "/v1/agent/runs", nil).WithContext(ctx)
	h.advanceRun(brokenDelivery{httptest.NewRecorder()}, r, &agent.Run{ID: "run"}, true, false, 200)
	if m.end.Delivery != "failed" || m.end.Status != "failed" {
		t.Fatalf("native snapshot write failure lost: %+v", m.end)
	}
}
func TestManagedHTTPNeverFallsBackToBootstrapKey(t *testing.T) {
	raw, calls := boundary(t, nil)
	h := raw.(*Handler)
	m := &managedBoundary{denyAuth: true}
	h.options.Managed = m
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"small","messages":[{"role":"user","content":"hi"}],"max_tokens":32}`))
	r.Header.Set("Authorization", "Bearer boundary-test")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 || calls.Load() != 0 {
		t.Fatalf("bootstrap credential resurrected: status %d calls %d", w.Code, calls.Load())
	}
}
func TestManagedHTTPBusinessAdmissionAndDurableCompletionGate(t *testing.T) {
	for _, stage := range []string{"success", "start", "end"} {
		t.Run(stage, func(t *testing.T) {
			raw, calls := boundary(t, nil)
			h := raw.(*Handler)
			m := &managedBoundary{denyStart: stage == "start", denyEnd: stage == "end"}
			h.options.Managed = m
			h.options.Resolve = func(context.Context, cp.State) (Dependencies, error) { return h.app, nil }
			r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"small","messages":[{"role":"user","content":"hi"}],"max_tokens":32,"stream":true}`))
			r.Header.Set("Authorization", "Bearer dynamic-key")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if stage == "start" {
				if calls.Load() != 0 || w.Code != 429 {
					t.Fatalf("budget bypass: %d %d", calls.Load(), w.Code)
				}
				return
			}
			if calls.Load() != 1 || m.starts != 1 || m.ends < 1 || m.request.Revision != 42 || m.request.ID == "" {
				t.Fatalf("missing managed request: calls=%d starts=%d ends=%d request=%+v body=%s", calls.Load(), m.starts, m.ends, m.request, w.Body.String())
			}
			terminal := strings.Contains(w.Body.String(), "[DONE]")
			if stage == "success" && !terminal || stage == "end" && terminal {
				t.Fatalf("durable completion gate: %s", w.Body.String())
			}
		})
	}
}
