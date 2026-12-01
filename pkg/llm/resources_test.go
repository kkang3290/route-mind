package llm_test

import (
	"context"
	"github.com/kkang3290/route-mind/pkg/llm"
	"testing"
	"time"
)

func TestRegisteredResourceCapacityCannotBeMultipliedByDeploymentsOrViews(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	calls := 0
	p := provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		entered <- struct{}{}
		<-release
		return answer(), nil
	}}
	model := func(id, p string) llm.Model {
		return llm.Model{ID: id, MaxInputBytes: 4096, MaxOutputTokens: 4096, Deployments: []llm.Deployment{{ID: id, Provider: p, Upstream: "native", Resource: "shared"}}}
	}
	cat, _ := llm.NewCatalog([]llm.Model{model("small", "p"), model("other", "q")})
	g, e := llm.NewGateway(cat, map[string]llm.Provider{"p": p, "q": p}, llm.GatewayOptions{ProviderConcurrent: 1, ProviderResources: map[string]string{"p": "shared", "q": "shared"}})
	if e != nil {
		t.Fatal(e)
	}
	view, e := g.View(cat)
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { _, err := g.Generate(context.Background(), request()); done <- err }()
	select {
	case <-entered:
		calls++
	case <-time.After(time.Second):
		t.Fatal("provider not called")
	}
	r := request()
	r.Model = "other"
	_, e = view.Generate(context.Background(), r)
	if e == nil || !llm.AsError(e).Control {
		t.Fatalf("split resource admitted: %v", e)
	}
	close(release)
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	select {
	case <-entered:
		calls++
	default:
	}
	if calls != 1 {
		t.Fatalf("capacity bypass: calls=%d", calls)
	}
}
func TestKnownOpenDeploymentIsSkippedWithoutConsumingDispatchBudget(t *testing.T) {
	calls := 0
	p := provider{generate: func(_ context.Context, r llm.Request) (llm.Response, error) {
		calls++
		if r.Model == "bad" {
			return llm.Response{}, &llm.Error{Code: "upstream", Status: 502, Retryable: true}
		}
		return answer(), nil
	}}
	cat, _ := llm.NewCatalog([]llm.Model{{ID: "small", MaxInputBytes: 4096, MaxOutputTokens: 4096, Deployments: []llm.Deployment{{ID: "bad", Provider: "p", Upstream: "bad", Priority: 0}, {ID: "good", Provider: "p", Upstream: "good", Priority: 1}}}})
	g, e := llm.NewGateway(cat, map[string]llm.Provider{"p": p}, llm.GatewayOptions{Retries: 1, CircuitFailures: 1})
	if e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if _, e = g.Generate(context.Background(), request()); e != nil {
			t.Fatal(e)
		}
	}
	if calls != 3 {
		t.Fatalf("open deployment replayed instead of prefiltered: calls=%d", calls)
	}
}
