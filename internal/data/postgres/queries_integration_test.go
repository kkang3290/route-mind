//go:build integration

package postgres_test

import (
	"context"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
	"testing"
)

func TestManagedProjectFilterUsesProjectIdentityNotTenantParent(t *testing.T) {
	m, _ := managed(t)
	ctx := context.Background()
	if _, e := m.PutEntity(ctx, "projects", "", cp.EntityInput{ID: "project-x", ParentID: "default", Name: "X"}, "test"); e != nil {
		t.Fatal(e)
	}
	projects, e := m.Entities(ctx, "projects", cp.Query{ProjectID: "project-x"})
	if e != nil || len(projects.Data) != 1 || projects.Data[0].ID != "project-x" {
		t.Fatalf("project filter selected tenant_id instead: %+v %v", projects, e)
	}
	tenants, e := m.Entities(ctx, "tenants", cp.Query{ProjectID: "missing"})
	if e != nil || len(tenants.Data) != 0 {
		t.Fatalf("tenant filter leaked unrelated rows: %+v %v", tenants, e)
	}
}

func TestManagedUsageSeparatesUnknownUnpricedAndKnownCosts(t *testing.T) {
	m, id := managed(t)
	for i := range 3 {
		ctx, s := startAttempt(t, m, id, 1)
		if i == 2 {
			s.Deployment.Price = nil
		}
		h, e := m.Prepare(ctx, s)
		if e != nil {
			t.Fatal(e)
		}
		if e = h.Dispatch(ctx); e != nil {
			t.Fatal(e)
		}
		r := llm.AttemptResult{Dispatched: true}
		if i != 1 {
			r.Usage = llm.Usage{Known: true, InputTokens: 2, OutputTokens: 1}
		}
		if e = h.Finalize(ctx, r); e != nil {
			t.Fatal(e)
		}
		if e = m.EndRequest(ctx, s.Metadata.RequestID, cp.RequestEnd{Status: "completed", Delivery: "unconfirmed", HTTPStatus: 200}); e != nil {
			t.Fatal(e)
		}
	}
	ctx, _ := startAttempt(t, m, id, 1)
	report, e := m.Usage(ctx, cp.Query{})
	if e != nil {
		t.Fatal(e)
	}
	if report.Totals.Attempts != 3 || report.Totals.CostMicros != 3 || report.Totals.UnknownCount != 1 || report.Totals.UnpricedCount != 1 || report.Totals.InputTokens != 4 {
		t.Fatalf("unknown/unpriced presented as free usage: %+v", report)
	}
	page, e := m.Attempts(ctx, cp.Query{Limit: 1})
	if e != nil || len(page.Data) != 1 || page.NextCursor == "" {
		t.Fatalf("attempt pagination: %+v %v", page, e)
	}
	events, e := m.LedgerEvents(ctx, page.Data[0].ID, cp.Query{})
	if e != nil || len(events.Data) < 3 {
		t.Fatalf("original observations missing: %+v %v", events, e)
	}
	next, e := m.Attempts(ctx, cp.Query{Limit: 1, Cursor: page.NextCursor})
	if e != nil || len(next.Data) != 1 || next.Data[0].ID == page.Data[0].ID {
		t.Fatalf("cursor duplicated or lost attempt: %+v %v", next, e)
	}
	requests, e := m.Requests(ctx, cp.Query{ProjectID: "missing"})
	if e != nil || len(requests.Data) != 0 {
		t.Fatalf("project filter ignored: %+v %v", requests, e)
	}
	request, e := m.Request(ctx, page.Data[0].RequestID)
	if e != nil || request.ProjectID != "default" {
		t.Fatalf("request detail: %+v %v", request, e)
	}
}
