package llm_test

import (
	"context"
	"math"
	"reflect"
	"testing"

	"github.com/kkang3290/route-mind/pkg/llm"
)

type embeddingProvider struct {
	provider
	calls  int
	result llm.EmbeddingResponse
	err    error
}

func (p *embeddingProvider) Embed(_ context.Context, r llm.EmbeddingRequest) (llm.EmbeddingResponse, error) {
	p.calls++
	if r.Model != "native" {
		panic("logical alias leaked upstream")
	}
	return p.result, p.err
}
func TestEmbeddingsUseCommonAccountingAndRejectInvalidVectors(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		t.Run(map[bool]string{false: "valid", true: "nonfinite"}[invalid], func(t *testing.T) {
			c, e := llm.NewCatalog([]llm.Model{{ID: "small", Kind: "embedding", Provider: "p", Upstream: "native", MaxInputBytes: 4096}})
			if e != nil {
				t.Fatal(e)
			}
			p := &embeddingProvider{result: llm.EmbeddingResponse{Data: []llm.Embedding{{Index: 0, Embedding: []float64{0.5, 1}}}, Usage: llm.Usage{Known: true, InputTokens: 3}}}
			if invalid {
				p.result.Data[0].Embedding[0] = math.NaN()
			}
			var events []string
			l := &lifecycle{events: &events}
			g, e := llm.NewGateway(c, map[string]llm.Provider{"p": p}, llm.GatewayOptions{Lifecycle: l, Retries: 2})
			if e != nil {
				t.Fatal(e)
			}
			out, e := g.Embed(context.Background(), llm.EmbeddingRequest{Model: "small", Input: []string{"hello"}})
			if (e != nil) != invalid {
				t.Fatalf("embedding validation=%v", e)
			}
			if p.calls != 1 || !l.result.Usage.Known || l.result.Usage.InputTokens != 3 || !reflect.DeepEqual(events, []string{"prepare", "dispatch", "finalize"}) {
				t.Fatalf("embedding bypassed lifecycle: calls=%d result=%+v events=%v", p.calls, l.result, events)
			}
			if !invalid && out.Model != "small" {
				t.Fatalf("upstream alias exposed: %+v", out)
			}
		})
	}
}
func TestEmbeddingsEnforcePermissionKindAndDimensionsBeforeDispatch(t *testing.T) {
	c, e := llm.NewCatalog([]llm.Model{{ID: "small", Kind: "embedding", Provider: "p", Upstream: "native", MaxInputBytes: 4096}, {ID: "chat", Provider: "p", Upstream: "native", MaxInputBytes: 4096, MaxOutputTokens: 128}})
	if e != nil {
		t.Fatal(e)
	}
	p := &embeddingProvider{}
	g, e := llm.NewGateway(c, map[string]llm.Provider{"p": p}, llm.GatewayOptions{})
	if e != nil {
		t.Fatal(e)
	}
	for _, r := range []llm.EmbeddingRequest{{Model: "auto", Input: []string{"hi"}}, {Model: "chat", Input: []string{"hi"}}, {Model: "small", Input: []string{"hi"}, Dimensions: 3}, {Model: "small"}} {
		if _, e = g.Embed(context.Background(), r); e == nil {
			t.Fatalf("invalid embedding accepted: %+v", r)
		}
	}
	ctx := llm.RestrictCall(context.Background(), []string{"chat"}, []string{"p"})
	if _, e = g.Embed(ctx, llm.EmbeddingRequest{Model: "small", Input: []string{"hi"}}); e == nil {
		t.Fatal("model permission bypassed")
	}
	if p.calls != 0 {
		t.Fatalf("invalid input dispatched %d times", p.calls)
	}
}
