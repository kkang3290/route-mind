package llm_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/kkang3290/route-mind/pkg/llm"
)

type lifecycle struct {
	events  *[]string
	fail    string
	result  llm.AttemptResult
	purpose string
}

func (l *lifecycle) Prepare(_ context.Context, s llm.AttemptSpec) (llm.AttemptHandle, error) {
	l.purpose = s.Purpose
	*l.events = append(*l.events, "prepare")
	if s.ID == "" || s.Model != "small" || s.Deployment.Upstream != "native" {
		return nil, errors.New("missing attempt identity")
	}
	if l.fail == "prepare" {
		return nil, llm.Failure("storage_unavailable", "prepare failed", 503)
	}
	return l, nil
}
func (l *lifecycle) Dispatch(context.Context) error {
	*l.events = append(*l.events, "dispatch")
	if l.fail == "dispatch" {
		return llm.Failure("storage_unavailable", "dispatch marker failed", 503)
	}
	return nil
}
func (l *lifecycle) Abort(context.Context, error) error {
	*l.events = append(*l.events, "abort")
	return nil
}
func (l *lifecycle) Finalize(_ context.Context, r llm.AttemptResult) error {
	*l.events = append(*l.events, "finalize")
	l.result = r
	if l.fail == "finalize" {
		return llm.Failure("storage_unavailable", "settlement failed", 503)
	}
	return nil
}

func TestAccountingLifecycleDoesNotReplaceAgentObserver(t *testing.T) {
	var events []string
	l := &lifecycle{events: &events}
	obs := llm.ObserverFuncs{BeforeFunc: func(context.Context, llm.Request) error { events = append(events, "before"); return nil }, AfterFunc: func(context.Context, llm.Request, llm.Response, error) error {
		events = append(events, "after")
		return nil
	}}
	g := gateway(t, provider{generate: func(context.Context, llm.Request) (llm.Response, error) {
		events = append(events, "provider")
		return answer(), nil
	}}, llm.GatewayOptions{Lifecycle: l})
	if _, e := g.Generate(llm.WithObserver(context.Background(), obs), request()); e != nil {
		t.Fatal(e)
	}
	if want := []string{"prepare", "before", "dispatch", "provider", "finalize", "after"}; !reflect.DeepEqual(events, want) {
		t.Fatalf("events=%v want=%v", events, want)
	}
	if l.purpose != "direct" {
		t.Fatalf("default purpose = %q", l.purpose)
	}
	if !l.result.Usage.Known || l.result.Usage.InputTokens != 2 || !l.result.Dispatched {
		t.Fatalf("usage lost: %+v", l.result)
	}
}

func TestAccountingFailuresNeverDispatchOrReplayAndPairObserver(t *testing.T) {
	for _, stage := range []string{"prepare", "before", "dispatch", "finalize"} {
		t.Run(stage, func(t *testing.T) {
			var events []string
			l := &lifecycle{events: &events, fail: stage}
			calls, before, after := 0, 0, 0
			obs := llm.ObserverFuncs{BeforeFunc: func(context.Context, llm.Request) error {
				before++
				if stage == "before" {
					return llm.Failure("storage_unavailable", "checkpoint failed", 503)
				}
				return nil
			}, AfterFunc: func(context.Context, llm.Request, llm.Response, error) error { after++; return nil }}
			g := gateway(t, provider{generate: func(context.Context, llm.Request) (llm.Response, error) { calls++; return answer(), nil }}, llm.GatewayOptions{Lifecycle: l, Retries: 2})
			if _, e := g.Generate(llm.WithObserver(context.Background(), obs), request()); e == nil {
				t.Fatal("accounting failure accepted")
			}
			wantCalls, wantBefore, wantAfter := 0, 1, 1
			if stage == "prepare" {
				wantBefore, wantAfter = 0, 0
			}
			if stage == "before" {
				wantAfter = 0
			}
			if stage == "finalize" {
				wantCalls = 1
			}
			if calls != wantCalls || before != wantBefore || after != wantAfter {
				t.Fatalf("calls/before/after=%d/%d/%d want=%d/%d/%d", calls, before, after, wantCalls, wantBefore, wantAfter)
			}
		})
	}
}

func TestAccountingFinalizesAndReleasesObserverOnProviderPanic(t *testing.T) {
	var events []string
	l := &lifecycle{events: &events}
	after := 0
	g := gateway(t, provider{generate: func(context.Context, llm.Request) (llm.Response, error) { panic("untrusted provider panic") }}, llm.GatewayOptions{Lifecycle: l})
	ctx := llm.WithObserver(context.Background(), llm.ObserverFuncs{AfterFunc: func(context.Context, llm.Request, llm.Response, error) error { after++; return nil }})
	_, e := g.Generate(ctx, request())
	if e == nil || after != 1 || !l.result.Dispatched || l.result.Usage.Known {
		t.Fatalf("panic cleanup: after=%d result=%+v error=%v", after, l.result, e)
	}
}
