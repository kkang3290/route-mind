//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/data/postgres"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func TestManagedRetentionRollsUpSettledOnlyAndNeverResetsEnforcement(t *testing.T) {
	m, id, pool, schema := managedFixture(t)
	ctx := context.Background()
	var known, unknown string
	for _, settled := range []bool{true, false} {
		c, s := startAttempt(t, m, id)
		h, e := m.Prepare(c, s)
		if e != nil {
			t.Fatal(e)
		}
		if e = h.Dispatch(c); e != nil {
			t.Fatal(e)
		}
		r := llm.AttemptResult{Dispatched: true}
		if settled {
			r.Usage = llm.Usage{Known: true, InputTokens: 2, OutputTokens: 1}
			known = s.ID
		} else {
			unknown = s.ID
		}
		if e = h.Finalize(c, r); e != nil {
			t.Fatal(e)
		}
		if e = m.EndRequest(c, s.Metadata.RequestID, cp.RequestEnd{Status: "completed", Delivery: "unconfirmed", HTTPStatus: 200}); e != nil {
			t.Fatal(e)
		}
	}
	for _, table := range []string{"gateway_attempts", "gateway_requests"} {
		column := "updated_at"
		if table == "gateway_requests" {
			column = "ended_at"
		}
		if _, e := pool.Exec(ctx, "UPDATE "+schema+"."+table+" SET started_at=now()-interval '2 days',"+column+"=now()-interval '2 days'"); e != nil {
			t.Fatal(e)
		}
	}
	var beforeUsed, beforeReserved int64
	if e := pool.QueryRow(ctx, "SELECT sum(used),sum(reserved) FROM "+schema+".gateway_accounts WHERE metric='cost'").Scan(&beforeUsed, &beforeReserved); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e := m.RetainMetadata(ctx, postgres.Retention{DetailDays: 1, AuditDays: 1}, 32); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := m.Attempt(ctx, known); e == nil {
		t.Fatal("settled detail not removed")
	}
	a, e := m.Attempt(ctx, unknown)
	if e != nil || a.State != "unknown" {
		t.Fatalf("unknown evidence deleted: %+v %v", a, e)
	}
	var used, reserved int64
	if e = pool.QueryRow(ctx, "SELECT sum(used),sum(reserved) FROM "+schema+".gateway_accounts WHERE metric='cost'").Scan(&used, &reserved); e != nil {
		t.Fatal(e)
	}
	if used != beforeUsed || reserved != beforeReserved || reserved == 0 {
		t.Fatalf("retention reset accounts: before %d/%d after %d/%d", beforeUsed, beforeReserved, used, reserved)
	}
	report, e := m.Usage(ctx, cp.Query{From: time.Now().Add(-3 * 24 * time.Hour), To: time.Now()})
	if e != nil {
		t.Fatal(e)
	}
	if report.Totals.Attempts != 2 || report.Totals.CostMicros != 3 || report.Totals.UnknownCount != 1 {
		t.Fatalf("retained usage missing or double counted: %+v", report)
	}
	archive, err := m.Analyze(ctx, cp.Session{Platform: true}, cp.Analysis{ProjectID: "default", Dimension: "archive", Days: 1})
	if err != nil || len(archive.Rows) != 1 || archive.Rows[0].Cost != "3" || archive.Rows[0].Attempts != 1 {
		t.Fatalf("archive %+v %v", archive, err)
	}
	events, e := m.LedgerEvents(ctx, unknown, cp.Query{})
	if e != nil || len(events.Data) < 3 {
		t.Fatalf("unknown reconciliation evidence lost: %+v %v", events, e)
	}
}
