package llm_test

import (
	"context"
	"github.com/kkang3290/route-mind/pkg/llm"
	"testing"
)

func TestGatewayConstructionAndViewsRejectTheSameInvalidBindings(t *testing.T) {
	g := gateway(t, provider{}, llm.GatewayOptions{})
	for _, deployment := range []llm.Deployment{
		{ID: "unknown", Provider: "absent", Upstream: "native", Resource: "absent", MaxInputBytes: 4096, MaxOutputTokens: 1024},
		{ID: "rebound", Provider: "p", Upstream: "native", Resource: "other-pool", MaxInputBytes: 4096, MaxOutputTokens: 1024},
	} {
		t.Run(deployment.ID, func(t *testing.T) {
			c, err := llm.NewCatalog([]llm.Model{{ID: "other", MaxInputBytes: 4096, MaxOutputTokens: 1024, Deployments: []llm.Deployment{deployment}}})
			if err != nil {
				t.Fatal(err)
			}
			_, initial := llm.NewGateway(c, map[string]llm.Provider{"p": provider{}}, llm.GatewayOptions{})
			_, view := g.View(c)
			if initial == nil || view == nil || initial.Error() != view.Error() {
				t.Fatalf("binding validation differs: constructor=%v view=%v", initial, view)
			}
		})
	}
}

func TestGatewayViewsShareCapacityAndMetrics(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	g := gateway(t, provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		close(entered)
		<-release
		return answer(), nil
	}}, llm.GatewayOptions{MaxConcurrent: 1})
	c, e := llm.NewCatalog([]llm.Model{{ID: "other", Provider: "p", Upstream: "native", MaxInputBytes: 4096, MaxOutputTokens: 1024}})
	if e != nil {
		t.Fatal(e)
	}
	v, e := g.View(c)
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { _, e := g.Generate(context.Background(), request()); done <- e }()
	<-entered
	r := request()
	r.Model = "other"
	_, e = v.Generate(context.Background(), r)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if e == nil || llm.AsError(e).Code != "overloaded" {
		t.Fatalf("new revision bypassed existing capacity: %v", e)
	}
	if v.Metrics.Attempts.Load() != 1 || g.Metrics.Attempts.Load() != 1 {
		t.Fatal("revision metrics are not shared")
	}
	if g.Catalog.Models()[0].ID != "small" {
		t.Fatal("view mutated old revision")
	}
}
