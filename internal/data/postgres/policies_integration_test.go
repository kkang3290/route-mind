//go:build integration

package postgres_test

import (
	"context"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
	"testing"
)

func TestManagedLivePolicyCASPreservesAlreadyConsumedBudget(t *testing.T) {
	m, id := managed(t)
	ctx, s := startAttempt(t, m, id, 1)
	h, e := m.Prepare(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	if e = h.Dispatch(ctx); e != nil {
		t.Fatal(e)
	}
	if e = h.Finalize(ctx, llm.AttemptResult{Dispatched: true, Usage: llm.Usage{Known: true, InputTokens: 2, OutputTokens: 1}}); e != nil {
		t.Fatal(e)
	}
	old, e := m.Policy(context.Background(), "projects", "default")
	if e != nil {
		t.Fatal(e)
	}
	updated, e := m.UpdatePolicy(ctx, "projects", "default", old.Revision, cp.Policy{Limits: cp.Limits{MonthlyBudgetMicros: 2}}, "admin")
	if e != nil || updated.Revision != old.Revision+1 {
		t.Fatalf("policy update: %+v %v", updated, e)
	}
	if _, e = m.UpdatePolicy(ctx, "projects", "default", old.Revision, cp.Policy{}, "admin"); e == nil || llm.AsError(e).Status != 409 {
		t.Fatalf("stale policy overwrote update: %v", e)
	}
	ctx, s = startAttempt(t, m, id, 1)
	if _, e = m.Prepare(ctx, s); e == nil || llm.AsError(e).Status != 429 {
		t.Fatalf("policy reset consumed budget: %v", e)
	}
}
