//go:build integration

package postgres_test

import (
	"context"
	"testing"

	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/data/postgres"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func TestResourceInstallationRequiresDrainedStoppedReplicasAndPreservesHolds(t *testing.T) {
	old, id, pool, schema := managedFixture(t)
	ctx := context.Background()
	next, err := postgres.NewManaged(pool, schema, cp.Registry{Connections: []cp.Connection{{ID: "p", Format: "openai", Resource: "p"}}}, "next-epoch")
	if err != nil {
		t.Fatal(err)
	}
	state, err := old.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = next.InstallResourceEpoch(ctx, state.Revision, "fixture-epoch", "operator"); err == nil {
		t.Fatal("installed without drain")
	}
	c, spec := startAttempt(t, old, id, 1)
	hold, err := old.Prepare(c, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = hold.Dispatch(c); err != nil {
		t.Fatal(err)
	}
	if err = hold.Finalize(c, llm.AttemptResult{Dispatched: true}); err != nil {
		t.Fatal(err)
	}
	state, err = old.SetDraining(ctx, state.Revision, true, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = next.InstallResourceEpoch(ctx, state.Revision, "fixture-epoch", "operator"); err == nil {
		t.Fatal("installed with running request")
	}
	if err = old.EndRequest(c, spec.Metadata.RequestID, cp.RequestEnd{Status: "unknown", Delivery: "unknown", HTTPStatus: 503}); err != nil {
		t.Fatal(err)
	}
	revision := state.DesiredRevision
	if err = old.Heartbeat(ctx, cp.Instance{ID: "old-replica", ResourceEpoch: "fixture-epoch", AppliedRevision: &revision}); err != nil {
		t.Fatal(err)
	}
	if _, err = next.InstallResourceEpoch(ctx, state.Revision, "fixture-epoch", "operator"); err == nil {
		t.Fatal("installed while old replica heartbeats")
	}
	if _, err = pool.Exec(ctx, "UPDATE "+schema+".gateway_instances SET heartbeat_at=now()-interval '10 minutes'"); err != nil {
		t.Fatal(err)
	}
	var before int64
	if err = pool.QueryRow(ctx, "SELECT coalesce(sum(reserved),0) FROM "+schema+".gateway_accounts").Scan(&before); err != nil {
		t.Fatal(err)
	}
	installed, err := next.InstallResourceEpoch(ctx, state.Revision, "fixture-epoch", "operator")
	if err != nil {
		t.Fatal(err)
	}
	if !installed.Draining || installed.ResourceEpoch != "next-epoch" || installed.DesiredRevision != state.DesiredRevision {
		t.Fatalf("unsafe installed state: %+v", installed)
	}
	if _, err = old.Current(ctx); err == nil {
		t.Fatal("old resource runtime remained eligible")
	}
	var after int64
	if err = pool.QueryRow(ctx, "SELECT coalesce(sum(reserved),0) FROM "+schema+".gateway_accounts").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before <= 0 || after != before {
		t.Fatalf("holds reset: %d -> %d", before, after)
	}
	attempt, err := next.Attempt(ctx, spec.ID)
	if err != nil || attempt.State != "unknown" {
		t.Fatalf("lost evidence: %+v %v", attempt, err)
	}
	if _, err = next.InstallResourceEpoch(ctx, state.Revision, "fixture-epoch", "operator"); err == nil {
		t.Fatal("stale CAS accepted")
	}
}
