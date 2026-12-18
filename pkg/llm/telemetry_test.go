package llm_test

import (
	"bytes"
	"context"
	"github.com/kkang3290/route-mind/pkg/llm"
	"strings"
	"testing"
	"time"
)

// These exercise real admission boundaries: a refusal must be observable without
// pretending a Provider call or duration observation occurred.
func requireRejection(t *testing.T, g *llm.Gateway, deployment, code string, attempts int64) {
	t.Helper()
	var out bytes.Buffer
	g.WritePrometheus(&out)
	want := `route_mind_dispatch_rejections_total{model="small",deployment="` + deployment + `",phase="direct",error="` + code + `"} 1`
	if !strings.Contains(out.String(), want) {
		t.Fatalf("missing rejection %s in metrics:\n%s", want, out.String())
	}
	if got := g.Metrics.Attempts.Load(); got != attempts {
		t.Fatalf("rejection counted as dispatch: attempts=%d want=%d", got, attempts)
	}
}

func TestTelemetryRecordsCapacityDenialBeforeAttemptSetup(t *testing.T) {
	entered, unblock := make(chan struct{}), make(chan struct{})
	g := gateway(t, provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		close(entered)
		<-unblock
		return answer(), nil
	}}, llm.GatewayOptions{MaxConcurrent: 1})
	done := make(chan struct{})
	go func() { defer close(done); _, _ = g.Generate(context.Background(), request()) }()
	defer func() { close(unblock); <-done }()
	<-entered
	if _, e := g.Generate(context.Background(), request()); llm.AsError(e).Code != "overloaded" {
		t.Fatalf("expected capacity denial: %v", e)
	}
	requireRejection(t, g, "small@p", "overloaded", 1)
}

func TestTelemetryRecordsControllerDenialWithoutDispatch(t *testing.T) {
	g := gateway(t, provider{}, llm.GatewayOptions{Controller: controllerFunc(func(context.Context, string) (llm.Permit, error) {
		return nil, &llm.Error{Control: true, Code: "coordination_unavailable", Status: 503}
	})})
	if _, e := g.Generate(context.Background(), request()); llm.AsError(e).Code != "coordination_unavailable" {
		t.Fatalf("expected controller denial: %v", e)
	}
	requireRejection(t, g, "small@p", "coordination_unavailable", 0)
}

func TestTelemetryRecordsBusinessBudgetDenialWithoutDispatch(t *testing.T) {
	g := gateway(t, provider{}, llm.GatewayOptions{})
	ctx := llm.WithObserver(context.Background(), llm.ObserverFuncs{BeforeFunc: func(context.Context, llm.Request) error {
		return llm.Failure("budget_exhausted", "private reason must not be a label", 429)
	}})
	if _, e := g.Generate(ctx, request()); llm.AsError(e).Status != 429 {
		t.Fatalf("expected budget denial: %v", e)
	}
	requireRejection(t, g, "small@p", "budget_exhausted", 0)
}

func TestTelemetryRecordsAllOpenCircuitDenialWithoutAttempt(t *testing.T) {
	g := gateway(t, provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{}, &llm.Error{Status: 503, Code: "upstream_error"}
	}}, llm.GatewayOptions{CircuitFailures: 1, CircuitCooldown: time.Hour})
	_, _ = g.Generate(context.Background(), request())
	if _, e := g.Generate(context.Background(), request()); llm.AsError(e).Code != "circuit_open" {
		t.Fatalf("expected known-open circuit denial: %v", e)
	}
	requireRejection(t, g, "__none__", "circuit_open", 1)
}

func TestAttemptTelemetryHasBoundedLabelsHistogramsAndNoContent(t *testing.T) {
	var spans []llm.AttemptTrace
	cat, _ := llm.NewCatalog([]llm.Model{{ID: "small", Provider: "p", Upstream: "native", MaxInputBytes: 4096, MaxOutputTokens: 4096}})
	g, e := llm.NewGateway(cat, map[string]llm.Provider{"p": provider{generate: func(c context.Context, _ llm.Request) (llm.Response, error) {
		if value := llm.TraceParent(c); !strings.HasPrefix(value, "00-0123456789abcdef0123456789abcdef-") {
			t.Fatalf("outbound trace context missing: %s", value)
		}
		v := answer()
		v.UpstreamRequestID = "req-native"
		return v, nil
	}}}, llm.GatewayOptions{Trace: func(_ context.Context, s llm.AttemptTrace) { spans = append(spans, s) }})
	if e != nil {
		t.Fatal(e)
	}
	ctx := llm.WithCallMetadata(context.Background(), llm.CallMetadata{RequestID: "0123456789abcdef0123456789abcdef"})
	req := request()
	req.Messages[0].Content[0].Text = "secret-prompt-content"
	if _, e = g.Generate(ctx, req); e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	g.WritePrometheus(&out)
	for _, name := range []string{"# TYPE route_mind_attempt_duration_seconds histogram", "route_mind_attempt_duration_seconds_bucket", "route_mind_attempt_duration_seconds_count", "phase=\"direct\"", "error=\"none\""} {
		if !strings.Contains(out.String(), name) {
			t.Fatalf("missing %s in %s", name, out.String())
		}
	}
	if len(spans) != 1 || spans[0].TraceID != "0123456789abcdef0123456789abcdef" || len(spans[0].SpanID) != 16 || spans[0].UpstreamRequestID != "req-native" {
		t.Fatalf("uncorrelated span: %+v", spans)
	}
	if strings.Contains(out.String(), "0123456789abcdef") || strings.Contains(out.String(), "secret-prompt-content") {
		t.Fatal("content or request identity leaked into metric labels")
	}
}
