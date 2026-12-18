package llm_test

import (
	"bytes"
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kkang3290/route-mind/pkg/llm"
)

func TestIndependentModelAndProviderRestrictions(t *testing.T) {
	cat, err := llm.NewCatalog([]llm.Model{
		{
			ID: "small", Kind: "chat", MaxInputBytes: 4096, MaxOutputTokens: 1024,
			Fallbacks: []string{"strong"},
			Deployments: []llm.Deployment{
				{ID: "d-anth", Provider: "anthropic", Upstream: "c", Priority: 0, Weight: 1, MaxInputBytes: 4096, MaxOutputTokens: 1024},
				{ID: "d-oa", Provider: "openai", Upstream: "g", Priority: 1, Weight: 1, MaxInputBytes: 4096, MaxOutputTokens: 1024},
			},
		},
		{ID: "strong", Provider: "openai", Upstream: "g-strong", MaxInputBytes: 4096, MaxOutputTokens: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	var called []string
	g, err := llm.NewGateway(cat, map[string]llm.Provider{
		"anthropic": provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
			called = append(called, "anthropic")
			return answer(), nil
		}},
		"openai": provider{generate: func(_ context.Context, r llm.Request) (llm.Response, error) {
			called = append(called, "openai:"+r.Model)
			if r.Model == "g" {
				return llm.Response{}, &llm.Error{Code: "upstream_unavailable", Status: 503, Retryable: true}
			}
			return answer(), nil
		}},
	}, llm.GatewayOptions{Retries: 1})
	if err != nil {
		t.Fatal(err)
	}

	// Only RestrictProviders set: must skip priority-0 anthropic and use openai.
	ctx := llm.RestrictProviders(context.Background(), []string{"openai"})
	_, _ = g.Generate(ctx, request())
	for _, c := range called {
		if c == "anthropic" {
			t.Fatalf("provider restriction bypassed: %v", called)
		}
	}

	// Only RestrictModels set: must not fail over to disallowed fallback "strong".
	called = nil
	ctx = llm.RestrictModels(context.Background(), []string{"small"})
	_, _ = g.Generate(llm.RestrictProviders(ctx, []string{"openai"}), request())
	for _, c := range called {
		if c == "openai:g-strong" {
			t.Fatalf("model restriction bypassed via fallback: %v", called)
		}
	}
}

type stubLifecycle struct {
	dispatchFunc func(context.Context) error
	abortCalled  atomic.Int32
	finalCalled  atomic.Int32
	finalUsage   llm.Usage
}

func (s *stubLifecycle) Prepare(context.Context, llm.AttemptSpec) (llm.AttemptHandle, error) {
	return s, nil
}
func (s *stubLifecycle) Dispatch(ctx context.Context) error { return s.dispatchFunc(ctx) }
func (s *stubLifecycle) Abort(context.Context, error) error {
	s.abortCalled.Add(1)
	return nil
}
func (s *stubLifecycle) Finalize(_ context.Context, r llm.AttemptResult) error {
	s.finalCalled.Add(1)
	s.finalUsage = r.Usage
	return nil
}

func TestDispatchCommittedThenCanceledSettlesInsteadOfAbort(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	lc := &stubLifecycle{dispatchFunc: func(context.Context) error {
		cancel()
		return nil
	}}
	g := gateway(t, provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		t.Fatal("provider should not be called after context cancel")
		return answer(), nil
	}}, llm.GatewayOptions{Lifecycle: lc})
	if _, err := g.Generate(ctx, request()); err == nil {
		t.Fatal("expected cancellation error")
	}
	if lc.abortCalled.Load() != 0 {
		t.Fatalf("Abort must not be called after Dispatch succeeded: abort=%d", lc.abortCalled.Load())
	}
	if lc.finalCalled.Load() != 1 || !lc.finalUsage.Known || lc.finalUsage.InputTokens != 0 || lc.finalUsage.OutputTokens != 0 {
		t.Fatalf("expected clean zero-usage Finalize, got calls=%d usage=%+v", lc.finalCalled.Load(), lc.finalUsage)
	}
}

func TestRetryAfterOverflowDoesNotTriggerImmediateRetry(t *testing.T) {
	calls := 0
	g := gateway(t, provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		calls++
		return llm.Response{}, &llm.Error{Code: "rate_limited", Status: 429, Retryable: true, RetryAfter: "10000000000"}
	}}, llm.GatewayOptions{Retries: 1})
	if _, err := g.Generate(context.Background(), request()); err == nil {
		t.Fatal("expected 429 error")
	}
	if calls != 1 {
		t.Fatalf("Retry-After overflow triggered immediate retry: calls=%d", calls)
	}
}

func TestModelRefusalDoesNotTripCircuitBreaker(t *testing.T) {
	calls := 0
	g := gateway(t, provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		calls++
		return llm.Response{}, llm.Failure("model_refusal", "refused", 502)
	}}, llm.GatewayOptions{CircuitFailures: 1, CircuitCooldown: time.Hour})
	for range 3 {
		_, err := g.Generate(context.Background(), request())
		if llm.AsError(err).Code != "model_refusal" {
			t.Fatalf("unexpected error (circuit tripped?): %v", err)
		}
	}
	if calls != 3 {
		t.Fatalf("expected all 3 calls to dispatch without tripping circuit: calls=%d", calls)
	}
}

func TestWritePrometheusGroupsFamiliesContiguouslyAndLowercasesTraceID(t *testing.T) {
	cat, _ := llm.NewCatalog([]llm.Model{
		{ID: "m1", Provider: "p", Upstream: "u1", MaxInputBytes: 4096, MaxOutputTokens: 1024},
		{ID: "m2", Provider: "p", Upstream: "u2", MaxInputBytes: 4096, MaxOutputTokens: 1024},
	})
	var seenTrace string
	g, err := llm.NewGateway(cat, map[string]llm.Provider{"p": provider{generate: func(c context.Context, _ llm.Request) (llm.Response, error) {
		seenTrace = llm.TraceParent(c)
		return answer(), nil
	}}}, llm.GatewayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := llm.WithCallMetadata(context.Background(), llm.CallMetadata{RequestID: "ABCDEF0123456789ABCDEF0123456789"})
	r1 := request()
	r1.Model = "m1"
	r2 := request()
	r2.Model = "m2"
	if _, err := g.Generate(ctx, r1); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Generate(ctx, r2); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(seenTrace, "00-abcdef0123456789abcdef0123456789-") {
		t.Fatalf("traceparent not lowercase hex: %s", seenTrace)
	}
	var out bytes.Buffer
	g.WritePrometheus(&out)
	seenFamilies := map[string]bool{}
	currentFamily := ""
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.HasPrefix(line, "# TYPE ") {
			parts := strings.Fields(line)
			fam := parts[2]
			if seenFamilies[fam] {
				t.Fatalf("interleaved metric family %s:\n%s", fam, out.String())
			}
			seenFamilies[fam] = true
			currentFamily = fam
			continue
		}
		if currentFamily == "" || !strings.HasPrefix(line, currentFamily) {
			t.Fatalf("metric sample %q does not belong to active family %q", line, currentFamily)
		}
	}
}
