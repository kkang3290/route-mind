package agent_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func TestValidateRunIncompatibleDoesNotMutateOrCheckpointRun(t *testing.T) {
	cat, _ := llm.NewCatalog([]llm.Model{{ID: "small", Provider: "p", Upstream: "u", MaxInputBytes: 4096, MaxOutputTokens: 1024}})
	g, _ := llm.NewGateway(cat, map[string]llm.Provider{"p": providerFunc(func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{Content: []llm.Block{{Type: "text", Text: "ok"}}, FinishReason: "stop", Usage: llm.Usage{Known: true}}, nil
	})}, llm.GatewayOptions{})
	reg, _ := agent.NewToolRegistry(nil)
	eng, _ := agent.NewEngine(cat, g, agent.RuleDecider{}, reg)

	run, err := agent.NewRun(llm.Request{Model: "auto", Messages: []llm.Message{llm.TextMessage("user", "hi")}, MaxTokens: 64}, agent.RunOptions{Owner: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	run.SchemaVersion = 999
	checkpoints := 0
	err = eng.Advance(context.Background(), run, nil, func(context.Context, *agent.Run) error {
		checkpoints++
		return nil
	})
	if llm.AsError(err).Code != "incompatible_run" {
		t.Fatalf("expected incompatible_run, got %v", err)
	}
	if checkpoints != 0 || run.Status == "failed" {
		t.Fatalf("incompatible run was mutated or checkpointed: status=%s checkpoints=%d", run.Status, checkpoints)
	}
}

func TestSameJSONTreatsZeroAndZeroPointZeroAsEqual(t *testing.T) {
	cat, _ := llm.NewCatalog([]llm.Model{{ID: "small", Provider: "p", Upstream: "u", MaxInputBytes: 4096, MaxOutputTokens: 1024}})
	g, _ := llm.NewGateway(cat, map[string]llm.Provider{"p": providerFunc(func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{Content: []llm.Block{{Type: "text", Text: "ok"}}, FinishReason: "stop", Usage: llm.Usage{Known: true}}, nil
	})}, llm.GatewayOptions{})
	reg, err := agent.NewToolRegistry([]agent.ServerTool{{
		Spec: agent.ToolSpec{
			Executor:   "server",
			Version:    "1",
			Definition: llm.Tool{Name: "t", Parameters: json.RawMessage(`{"type":"object","properties":{"n":{"type":"number","minimum":0}}}`)},
		},
		Execute: func(context.Context, json.RawMessage) (string, error) { return "ok", nil },
	}})
	if err != nil {
		t.Fatal(err)
	}
	eng, _ := agent.NewEngine(cat, g, agent.RuleDecider{}, reg)
	run, err := agent.NewRun(llm.Request{Model: "auto", Messages: []llm.Message{llm.TextMessage("user", "hi")}, MaxTokens: 64}, agent.RunOptions{
		Owner: "owner",
		Tools: []agent.ToolSpec{{
			Executor:   "server",
			Version:    "1",
			Definition: llm.Tool{Name: "t", Parameters: json.RawMessage(`{"type":"object","properties":{"n":{"type":"number","minimum":0.0}}}`)},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.ValidateRun(run); err != nil {
		t.Fatalf("0 vs 0.0 falsely flagged as incompatible: %v", err)
	}
}

func TestLLMDeciderStripsInternalDeploymentTopology(t *testing.T) {
	var prompt string
	decider, err := agent.NewLLMDecider(invokerFunc(func(_ context.Context, r llm.Request) (llm.Response, error) {
		prompt = r.Messages[len(r.Messages)-1].Content[0].Text
		return llm.Response{Content: []llm.Block{{Type: "text", Text: `{"action":"respond","model_id":"small","instruction":""}`}}, FinishReason: "stop", Usage: llm.Usage{Known: true}}, nil
	}), "decision", 256)
	if err != nil {
		t.Fatal(err)
	}
	_, err = decider.Decide(context.Background(), agent.View{
		Candidates: []agent.Candidate{{
			Model: llm.Model{
				ID:       "small",
				Provider: "secret-provider",
				Upstream: "secret-upstream-id",
				Deployments: []llm.Deployment{{
					ID:       "dep-secret",
					Provider: "secret-provider",
					Upstream: "secret-upstream-id",
					Resource: "secret-pool",
					Price:    &llm.Price{InputMicros: 12345},
				}},
			},
			Actions: []string{"respond"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"secret-provider", "secret-upstream-id", "dep-secret", "secret-pool", "12345"} {
		if strings.Contains(prompt, secret) {
			t.Fatalf("internal topology %q leaked into decider prompt: %s", secret, prompt)
		}
	}
}

type providerFunc func(context.Context, llm.Request) (llm.Response, error)

func (f providerFunc) Generate(c context.Context, r llm.Request) (llm.Response, error) {
	return f(c, r)
}
func (f providerFunc) Stream(context.Context, llm.Request, llm.Sink) (llm.Response, error) {
	return llm.Response{}, llm.Invalid("unused")
}

type invokerFunc func(context.Context, llm.Request) (llm.Response, error)

func (f invokerFunc) Generate(c context.Context, r llm.Request) (llm.Response, error) {
	return f(c, r)
}
func (f invokerFunc) Stream(context.Context, llm.Request, llm.Sink) (llm.Response, error) {
	return llm.Response{}, llm.Invalid("unused")
}
