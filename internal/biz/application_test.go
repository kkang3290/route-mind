package biz_test

import (
	"context"
	"github.com/kkang3290/route-mind/internal/biz"
	"github.com/kkang3290/route-mind/internal/config"
	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
	"testing"
)

type allowedProvider struct {
	calls     int
	forbidden bool
}

func (p *allowedProvider) Generate(_ context.Context, r llm.Request) (llm.Response, error) {
	if p.forbidden {
		panic("context sent to forbidden provider")
	}
	p.calls++
	return llm.Response{Content: []llm.Block{{Type: "text", Text: "ok"}}, FinishReason: "stop", Usage: llm.Usage{Known: true}}, nil
}
func (p *allowedProvider) Stream(c context.Context, r llm.Request, s llm.Sink) (llm.Response, error) {
	return p.Generate(c, r)
}
func TestModelPermissionUsesAvailableDeploymentIntersectionEverywhere(t *testing.T) {
	c, e := llm.NewCatalog([]llm.Model{{ID: "pool", MaxInputBytes: 262144, MaxOutputTokens: 4096, Deployments: []llm.Deployment{{ID: "a", Provider: "a", Upstream: "native"}, {ID: "b", Provider: "b", Upstream: "native"}}}})
	if e != nil {
		t.Fatal(e)
	}
	b := &allowedProvider{}
	g, e := llm.NewGateway(c, map[string]llm.Provider{"a": &allowedProvider{forbidden: true}, "b": b}, llm.GatewayOptions{})
	if e != nil {
		t.Fatal(e)
	}
	en, _ := agent.NewEngine(c, g, agent.RuleDecider{}, nil)
	a := biz.Application{Catalog: c, Gateway: g, Engine: en, Policy: config.Agent{DecisionModel: "pool", Models: []string{"pool"}, Providers: []string{"a", "b"}, Limits: agent.DefaultLimits()}}
	p := config.Principal{ID: "alice", AllowAgent: true, Models: []string{"pool"}, Providers: []string{"b"}}
	r := llm.Request{Model: "pool", Messages: []llm.Message{llm.TextMessage("user", "hi")}, MaxTokens: 32}
	if _, e = a.Execute(context.Background(), p, r, nil); e != nil {
		t.Fatalf("direct intersection: %v", e)
	}
	r.Model = "auto"
	if _, e = a.Execute(context.Background(), p, r, nil); e != nil {
		t.Fatalf("agent intersection: %v", e)
	}
	if b.calls != 2 {
		t.Fatalf("permitted provider calls %d", b.calls)
	}
	decider, _ := agent.NewLLMDecider(g, "pool", 1024)
	a.Engine, _ = agent.NewEngine(c, g, decider, nil)
	if _, e = a.NewRun(p, r, nil, nil, nil, agent.DefaultLimits(), true); e != nil {
		t.Fatalf("decision intersection: %v", e)
	}
}
