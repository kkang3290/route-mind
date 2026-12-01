//go:build integration

package postgres_test

import (
	"context"
	"github.com/kkang3290/route-mind/pkg/llm"
	"sync"
	"sync/atomic"
	"testing"
)

func TestManagedPublicationCASAndRollbackAreImmutable(t *testing.T) {
	m, _ := managed(t)
	ctx := context.Background()
	state, e := m.Current(ctx)
	if e != nil {
		t.Fatal(e)
	}
	original, e := m.Revision(ctx, state.DesiredRevision)
	if e != nil {
		t.Fatal(e)
	}
	draft, e := m.CreateDraft(ctx, original.Document, original.ID, "operator")
	if e != nil {
		t.Fatal(e)
	}
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, e := m.Publish(ctx, draft.ID, draft.Version, state.Revision, "operator"); e == nil {
				won.Add(1)
			} else if llm.AsError(e).Status != 409 {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("publication won %d times", won.Load())
	}
	published, e := m.Revision(ctx, draft.ID)
	if e != nil || published.State != "published" {
		t.Fatalf("publish: %+v %v", published, e)
	}
	if _, e = m.SaveDraft(ctx, draft.ID, published.Version, published.Document, "operator"); e == nil {
		t.Fatal("published revision mutated")
	}
	current, e := m.Current(ctx)
	if e != nil {
		t.Fatal(e)
	}
	rolled, e := m.Rollback(ctx, original.ID, current.Revision, "operator")
	if e != nil {
		t.Fatal(e)
	}
	if rolled.DesiredRevision == original.ID || rolled.DesiredRevision == draft.ID {
		t.Fatal("rollback rewound history instead of creating a revision")
	}
	still, e := m.Revision(ctx, draft.ID)
	if e != nil || still.State != "published" {
		t.Fatal("rollback changed published history")
	}
}
func TestManagedPublicationCannotRewriteDeploymentBinding(t *testing.T) {
	m, _ := managed(t)
	ctx := context.Background()
	state, e := m.Current(ctx)
	if e != nil {
		t.Fatal(e)
	}
	original, e := m.Revision(ctx, state.DesiredRevision)
	if e != nil {
		t.Fatal(e)
	}
	catalog, e := llm.NewCatalog(original.Document.Models)
	if e != nil {
		t.Fatal(e)
	}
	original.Document.Models = catalog.Models()
	original.Document.Models[0].Deployments[0].Upstream = "different-account-model"
	draft, e := m.CreateDraft(ctx, original.Document, original.ID, "operator")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.Publish(ctx, draft.ID, draft.Version, state.Revision, "operator"); e == nil || llm.AsError(e).Status != 409 {
		t.Fatalf("binding changed under stable ID: %v", e)
	}
	original.Document.Models[0].Deployments[0].ID = "replacement"
	draft, e = m.CreateDraft(ctx, original.Document, original.ID, "operator")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.Publish(ctx, draft.ID, draft.Version, state.Revision, "operator"); e != nil {
		t.Fatalf("new deployment on existing connection required a drain: %v", e)
	}
}
