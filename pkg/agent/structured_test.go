package agent_test

import (
	"context"
	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
	"testing"
)

func TestAgentAppliesOutputFormatOnlyToEligibleFinalResponse(t *testing.T) {
	c, e := llm.NewCatalog([]llm.Model{{ID: "plain", Provider: "p", Upstream: "work", MaxInputBytes: 65536, MaxOutputTokens: 4096}, {ID: "json", MaxInputBytes: 65536, MaxOutputTokens: 4096, Deployments: []llm.Deployment{{ID: "json-d", Provider: "p", Upstream: "final", JSONMode: true, StructuredProfile: llm.StructuredProfileOpenAI}}}})
	if e != nil {
		t.Fatal(e)
	}
	work, final := 0, 0
	p := fakeProvider{generate: func(r llm.Request) (llm.Response, error) {
		if r.Purpose == "work" {
			work++
			if r.ResponseFormat != nil {
				t.Error("public format leaked into hidden work")
			}
			return response("facts"), nil
		}
		final++
		if r.ResponseFormat == nil || r.ResponseFormat.Type != "json_object" {
			t.Error("final output format lost")
		}
		return response(`{"ok":true}`), nil
	}}
	g, e := llm.NewGateway(c, map[string]llm.Provider{"p": p}, llm.GatewayOptions{})
	if e != nil {
		t.Fatal(e)
	}
	steps := 0
	d := agent.DeciderFunc(func(_ context.Context, v agent.View) (agent.Decision, error) {
		for _, cand := range v.Candidates {
			if cand.Model.ID == "plain" {
				for _, a := range cand.Actions {
					if a == "respond" {
						t.Error("model without structured deployment offered for final response")
					}
				}
			}
		}
		steps++
		if steps == 1 {
			return agent.Decision{Action: "work", Model: "plain"}, nil
		}
		return agent.Decision{Action: "respond", Model: "json"}, nil
	})
	eng, e := agent.NewEngine(c, g, d, nil)
	if e != nil {
		t.Fatal(e)
	}
	in := input()
	in.ResponseFormat = &llm.ResponseFormat{Type: "json_object"}
	run, e := agent.NewRun(in, agent.RunOptions{Owner: "alice", AllowedModels: []string{"plain", "json"}, AllowedProviders: []string{"p"}})
	if e != nil {
		t.Fatal(e)
	}
	if e = eng.Advance(context.Background(), run, nil, nil); e != nil || work != 1 || final != 1 || run.Output == nil || run.Output.Text() != `{"ok":true}` {
		t.Fatalf("structured agent: work=%d final=%d error=%v", work, final, e)
	}
}
