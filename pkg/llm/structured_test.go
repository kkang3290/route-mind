package llm_test

import (
	"context"
	"encoding/json"
	"github.com/kkang3290/route-mind/pkg/llm"
	"strings"
	"testing"
)

func TestStructuredSchemaCountsTowardInputAndPreventsOversizeDispatch(t *testing.T) {
	r := request()
	plain := r.InputBytes()
	r.ResponseFormat = &llm.ResponseFormat{Type: "json_schema", JSONSchema: &llm.JSONSchema{Name: "answer", Strict: true, Schema: json.RawMessage(`{"type":"object","description":"` + strings.Repeat("x", 2048) + `"}`)}}
	if r.InputBytes() < plain+2048 {
		t.Fatalf("schema excluded from context and token estimate: %d <= %d", r.InputBytes(), plain)
	}
	calls := 0
	c, e := llm.NewCatalog([]llm.Model{{ID: r.Model, MaxInputBytes: 1024, MaxOutputTokens: 4096, Deployments: []llm.Deployment{{ID: "d", Provider: "p", Upstream: "native", JSONSchema: true, StructuredProfile: llm.StructuredProfileOpenAI}}}})
	if e != nil {
		t.Fatal(e)
	}
	g, e := llm.NewGateway(c, map[string]llm.Provider{"p": provider{generate: func(context.Context, llm.Request) (llm.Response, error) { calls++; return answer(), nil }}}, llm.GatewayOptions{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = g.Generate(context.Background(), r); e == nil || calls != 0 {
		t.Fatalf("oversize schema dispatched: calls=%d err=%v", calls, e)
	}
}

func TestStructuredOutputIsCapabilityGatedAndInvalidOutputStillSettles(t *testing.T) {
	format := &llm.ResponseFormat{Type: "json_schema", JSONSchema: &llm.JSONSchema{Name: "answer", Strict: true, Schema: json.RawMessage(`{"type":"object","required":["ok"],"properties":{"ok":{"type":"boolean"}},"additionalProperties":false}`)}}
	for _, scenario := range []string{"valid", "invalid", "truncated", "unsupported", "stream"} {
		t.Run(scenario, func(t *testing.T) {
			var events []string
			l := &lifecycle{events: &events}
			calls := 0
			c, e := llm.NewCatalog([]llm.Model{{ID: "small", MaxInputBytes: 4096, MaxOutputTokens: 128, Stream: true, Deployments: []llm.Deployment{{ID: "d", Provider: "p", Upstream: "native", Stream: true, JSONSchema: scenario != "unsupported", StructuredProfile: "openai-chat-2024-08-06"}}}})
			if e != nil {
				t.Fatal(e)
			}
			p := provider{generate: func(_ context.Context, r llm.Request) (llm.Response, error) {
				calls++
				if r.ResponseFormat == nil {
					t.Fatal("format stripped upstream")
				}
				out := answer()
				out.Content = []llm.Block{{Type: "text", Text: `{"ok":true}`}}
				if scenario == "invalid" {
					out.Content[0].Text = `{"ok":"not boolean"}`
				}
				if scenario == "truncated" {
					out.FinishReason = "length"
				}
				return out, nil
			}}
			g, e := llm.NewGateway(c, map[string]llm.Provider{"p": p}, llm.GatewayOptions{Lifecycle: l, Retries: 2})
			if e != nil {
				t.Fatal(e)
			}
			r := request()
			r.MaxTokens = 64
			r.ResponseFormat = format
			if scenario == "stream" {
				_, e = g.Stream(context.Background(), r, func(llm.Event) error { return nil })
			} else {
				_, e = g.Generate(context.Background(), r)
			}
			if (e == nil) != (scenario == "valid") {
				t.Fatalf("structured output result: %v", e)
			}
			if scenario == "unsupported" || scenario == "stream" {
				if calls != 0 || len(events) != 0 {
					t.Fatal("unsupported format dispatched")
				}
			} else if g.Metrics.UnknownUsage.Load() != 0 {
				t.Fatal("known usage was counted as unknown because execution failed")
			} else if calls != 1 || !l.result.Usage.Known || l.result.Usage.InputTokens != 2 {
				t.Fatalf("invalid output replayed or usage lost: calls=%d result=%+v", calls, l.result)
			}
		})
	}
}
