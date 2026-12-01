//go:build integration

package postgres_test

import (
	"context"
	"testing"

	"github.com/kkang3290/route-mind/internal/data/postgres"
	"github.com/kkang3290/route-mind/pkg/llm"
)

// The transaction really commits in PostgreSQL, then its acknowledgement is
// lost. Readback uses the same durable ID; no second reservation is created.
func TestManagedPrepareAndSettlementReconcileLostCommitAcknowledgements(t *testing.T) {
	m, id, pool, schema := managedFixture(t)
	faulty, e := postgres.NewManaged(commitFaultPool{pool}, schema, m.Registry(), "fixture-epoch")
	if e != nil {
		t.Fatal(e)
	}
	ctx, s := startAttempt(t, m, id, 1)
	h, e := faulty.Prepare(ctx, s)
	if e != nil {
		t.Fatalf("committed prepare not reconciled: %v", e)
	}
	// Use the ordinary store for dispatch. Re-preparing the same ID must not
	// reserve twice even when a prepared record already exists.
	normal, e := m.Prepare(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	if e = normal.Dispatch(ctx); e != nil {
		t.Fatal(e)
	}
	result := llm.AttemptResult{Dispatched: true, Usage: llm.Usage{Known: true, InputTokens: 2, OutputTokens: 1}}
	if e = h.Finalize(ctx, result); e != nil {
		t.Fatalf("committed settlement not reconciled: %v", e)
	}
	if e = h.Finalize(ctx, result); e != nil {
		t.Fatalf("idempotent settlement failed: %v", e)
	}
	policy, e := m.Policy(context.Background(), "projects", "default")
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, a := range policy.Accounts {
		if a.Metric == "cost" {
			found = true
			if a.Used != 3 || a.Reserved != 0 {
				t.Fatalf("ACK loss charged twice or lost usage: %+v", a)
			}
		}
	}
	if !found {
		t.Fatal("missing money account")
	}
}

func TestManagedLostDispatchAcknowledgementDoesNotAuthorizeReplayOrRefund(t *testing.T) {
	m, id, pool, schema := managedFixture(t)
	faulty, e := postgres.NewManaged(commitFaultPool{pool}, schema, m.Registry(), "fixture-epoch")
	if e != nil {
		t.Fatal(e)
	}
	ctx, s := startAttempt(t, m, id, 1)
	h, e := faulty.Prepare(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	if e = h.Dispatch(ctx); e == nil || llm.AsError(e).Code != "storage_unavailable" {
		t.Fatalf("uncertain dispatch was treated as confirmed: %v", e)
	}
	if e = h.Abort(ctx, context.Canceled); e == nil {
		t.Fatal("uncertain dispatch was refunded")
	}
	if e = h.Dispatch(ctx); e == nil {
		t.Fatal("dispatch intent replayed")
	}
	a, e := m.Attempt(ctx, s.ID)
	if e != nil || a.State != "dispatched" || a.UsageKnown {
		t.Fatalf("lost durable intent: %+v %v", a, e)
	}
	policy, e := m.Policy(context.Background(), "projects", "default")
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, a := range policy.Accounts {
		if a.Metric == "cost" {
			found = true
			if a.Reserved != 66 {
				t.Fatalf("uncertain intent lost hold: %+v", a)
			}
		}
	}
	if !found {
		t.Fatal("missing money account")
	}
}
