package llm_test

import (
	"context"
	"github.com/kkang3290/route-mind/pkg/llm"
	"reflect"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
)

func routedModel() llm.Model {
	return llm.Model{ID: "pool", MaxInputBytes: 4096, MaxOutputTokens: 1024, Stream: true, Deployments: []llm.Deployment{{ID: "primary", Provider: "a", Upstream: "native-a", Resource: "a", Weight: 1, Stream: true}, {ID: "secondary", Provider: "b", Upstream: "native-b", Resource: "b", Weight: 1, Priority: 1, Stream: true}}}
}
func TestDeploymentFailoverHasOneSharedDispatchBudget(t *testing.T) {
	c, e := llm.NewCatalog([]llm.Model{routedModel()})
	if e != nil {
		t.Fatal(e)
	}
	var calls []string
	makeProvider := func(id string) llm.Provider {
		return provider{generate: func(_ context.Context, r llm.Request) (llm.Response, error) {
			calls = append(calls, id+":"+r.Model)
			if id == "a" {
				return llm.Response{}, &llm.Error{Code: "upstream_unavailable", Message: "busy", Status: 503, Retryable: true}
			}
			return answer(), nil
		}}
	}
	g, e := llm.NewGateway(c, map[string]llm.Provider{"a": makeProvider("a"), "b": makeProvider("b")}, llm.GatewayOptions{Retries: 1})
	if e != nil {
		t.Fatal(e)
	}
	r := request()
	r.Model = "pool"
	out, e := g.Generate(context.Background(), r)
	if e != nil || out.Model != "pool" || !reflect.DeepEqual(calls, []string{"a:native-a", "b:native-b"}) {
		t.Fatalf("failover: calls=%v out=%+v err=%v", calls, out, e)
	}
}
func TestDeploymentPermissionFilterCannotLeakToDisallowedProvider(t *testing.T) {
	c, e := llm.NewCatalog([]llm.Model{routedModel()})
	if e != nil {
		t.Fatal(e)
	}
	var a, b atomic.Int64
	g, e := llm.NewGateway(c, map[string]llm.Provider{"a": provider{generate: func(context.Context, llm.Request) (llm.Response, error) { a.Add(1); return answer(), nil }}, "b": provider{generate: func(context.Context, llm.Request) (llm.Response, error) { b.Add(1); return answer(), nil }}}, llm.GatewayOptions{})
	if e != nil {
		t.Fatal(e)
	}
	r := request()
	r.Model = "pool"
	ctx := llm.WithCallMetadata(context.Background(), llm.CallMetadata{Restricted: true, AllowedModels: []string{"pool"}, AllowedProviders: []string{"b"}, RequestID: "trusted"})
	if _, e = g.Generate(ctx, r); e != nil {
		t.Fatal(e)
	}
	if a.Load() != 0 || b.Load() != 1 {
		t.Fatalf("provider permission leaked: a=%d b=%d", a.Load(), b.Load())
	}
	r.Model = "other"
	if _, e = g.Generate(ctx, r); e == nil {
		t.Fatal("unregistered alias accepted")
	}
}
func TestAnyStreamEventPreventsDeploymentReplay(t *testing.T) {
	c, e := llm.NewCatalog([]llm.Model{routedModel()})
	if e != nil {
		t.Fatal(e)
	}
	var b atomic.Int64
	g, e := llm.NewGateway(c, map[string]llm.Provider{"a": provider{stream: func(_ context.Context, _ llm.Request, s llm.Sink) (llm.Response, error) {
		_ = s(llm.Event{Type: "usage"})
		return llm.Response{}, &llm.Error{Code: "upstream_unavailable", Message: "lost", Status: 503, Retryable: true}
	}}, "b": provider{stream: func(context.Context, llm.Request, llm.Sink) (llm.Response, error) { b.Add(1); return answer(), nil }}}, llm.GatewayOptions{Retries: 3})
	if e != nil {
		t.Fatal(e)
	}
	r := request()
	r.Model = "pool"
	if _, e = g.Stream(context.Background(), r, func(llm.Event) error { return nil }); e == nil || b.Load() != 0 {
		t.Fatalf("event replayed: %v b=%d", e, b.Load())
	}
}
func TestRendezvousIsStableAndRespectsWeights(t *testing.T) {
	model := routedModel()
	model.Deployments[1].Priority = 0
	model.Deployments[1].Weight = 9
	c, e := llm.NewCatalog([]llm.Model{model})
	if e != nil {
		t.Fatal(e)
	}
	var chosen string
	g, e := llm.NewGateway(c, map[string]llm.Provider{"a": provider{generate: func(context.Context, llm.Request) (llm.Response, error) { chosen = "a"; return answer(), nil }}, "b": provider{generate: func(context.Context, llm.Request) (llm.Response, error) { chosen = "b"; return answer(), nil }}}, llm.GatewayOptions{})
	if e != nil {
		t.Fatal(e)
	}
	b := 0
	r := request()
	r.Model = "pool"
	for i := range 400 {
		seed := "request-" + strconv.Itoa(i)
		first := ""
		for n := range 2 {
			ctx := llm.WithCallMetadata(context.Background(), llm.CallMetadata{RequestID: seed, Revision: 7})
			_, e = g.Generate(ctx, r)
			if e != nil {
				t.Fatal(e)
			}
			if n == 0 {
				first = chosen
				if chosen == "b" {
					b++
				}
			} else if chosen != first {
				t.Fatal("same trusted request seed changed order")
			}
		}
	}
	if b < 300 || b > 390 {
		t.Fatalf("weight 9 did not dominate: b=%d/400", b)
	}
}
func TestDecisionPurposeDoesNotBypassModelPermissions(t *testing.T) {
	g := gateway(t, provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		t.Fatal("unauthorized decision dispatched")
		return answer(), nil
	}}, llm.GatewayOptions{})
	r := request()
	r.Purpose = "decision"
	ctx := llm.WithCallMetadata(context.Background(), llm.CallMetadata{Restricted: true, AllowedModels: []string{"other"}, AllowedProviders: []string{"p"}})
	if _, e := g.Generate(ctx, r); e == nil {
		t.Fatal("decision purpose bypassed model allowlist without trusted decision contract")
	}
}
func TestExplicitCrossModelFallbackIsBoundedAndPermissionChecked(t *testing.T) {
	source := routedModel()
	source.Deployments = source.Deployments[:1]
	source.Fallbacks = []string{"backup"}
	backup := llm.Model{ID: "backup", Provider: "b", Upstream: "fallback-native", MaxInputBytes: 4096, MaxOutputTokens: 1024}
	c, e := llm.NewCatalog([]llm.Model{source, backup})
	if e != nil {
		t.Fatal(e)
	}
	var calls []string
	g, e := llm.NewGateway(c, map[string]llm.Provider{"a": provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		calls = append(calls, "a")
		return llm.Response{}, &llm.Error{Code: "upstream_unavailable", Status: 503, Retryable: true, Message: "busy"}
	}}, "b": provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		calls = append(calls, "b")
		return answer(), nil
	}}}, llm.GatewayOptions{Retries: 1})
	if e != nil {
		t.Fatal(e)
	}
	r := request()
	r.Model = "pool"
	denied := llm.WithCallMetadata(context.Background(), llm.CallMetadata{Restricted: true, AllowedModels: []string{"pool"}, AllowedProviders: []string{"a", "b"}})
	if _, e = g.Generate(denied, r); e == nil || slices.Contains(calls, "b") {
		t.Fatalf("fallback bypassed model permission: %v %v", calls, e)
	}
	calls = nil
	allowed := llm.WithCallMetadata(context.Background(), llm.CallMetadata{Restricted: true, AllowedModels: []string{"pool", "backup"}, AllowedProviders: []string{"a", "b"}})
	out, e := g.Generate(allowed, r)
	if e != nil || out.Model != "pool" || !reflect.DeepEqual(calls, []string{"a", "b"}) {
		t.Fatalf("explicit fallback: %+v %v %v", out, calls, e)
	}
	backup.Fallbacks = []string{"pool"}
	if _, e = llm.NewCatalog([]llm.Model{source, backup}); e == nil {
		t.Fatal("cyclic fallback accepted")
	}
}
func TestCatalogSnapshotCannotBeMutatedThroughDeploymentSlices(t *testing.T) {
	model := routedModel()
	c, e := llm.NewCatalog([]llm.Model{model})
	if e != nil {
		t.Fatal(e)
	}
	model.Deployments[0].Upstream = "evil"
	out, _ := c.Get("pool")
	out.Deployments[0].Provider = "evil"
	stored, _ := c.Get("pool")
	if stored.Deployments[0].Provider != "a" || stored.Deployments[0].Upstream != "native-a" {
		t.Fatal("immutable catalog aliased caller memory")
	}
}
