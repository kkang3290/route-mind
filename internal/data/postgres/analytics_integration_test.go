//go:build integration

package postgres_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/data/postgres"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func TestAnalyticsDeliveryReplayAndScope(t *testing.T) {
	ctx := context.Background()
	original, _, pool, schema := managedFixture(t)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	config := pool.Config()
	config.ConnConfig.RuntimeParams["route_mind.analytics"] = "on"
	db, e := pgxpool.NewWithConfig(ctx, config)
	must(e)
	defer db.Close()
	m, e := postgres.NewManaged(db, schema, original.Registry(), "fixture-epoch")
	must(e)
	root := cp.Session{Platform: true, ID: "test"}
	g, e := m.SaveGroup(ctx, root, cp.Group{ProjectID: "default", Name: "test", Enabled: true, Models: []string{"small"}, Providers: []string{"p"}, Roles: []string{"developer"}})
	must(e)
	inv, e := m.Invite(ctx, root, cp.Invitation{GroupID: g.ID, Login: "test", Name: "test"})
	must(e)
	must(m.Activate(ctx, inv.Token, "test-password-long"))
	uid, hash, e := m.VerifyPassword(ctx, "test", "test-password-long")
	must(e)
	_, member, e := m.LoginSession(ctx, cp.Digest("admin"), time.Hour, time.Minute, uid, hash)
	must(e)
	key, e := m.PersonalKey(ctx, member, cp.PersonalKey{GroupID: g.ID, Name: "test"})
	must(e)
	identity, e := m.Authenticate(ctx, key.Secret)
	must(e)
	ctx, spec := startAttempt(t, m, identity)
	h, e := m.Prepare(ctx, spec)
	must(e)
	must(h.Dispatch(ctx))
	must(h.Finalize(ctx, llm.AttemptResult{Dispatched: true, Usage: llm.Usage{Known: true, InputTokens: 2, OutputTokens: 1}}))
	must(m.EndRequest(ctx, spec.Metadata.RequestID, cp.RequestEnd{Status: "completed", Delivery: "unconfirmed", HTTPStatus: 200}))
	q := cp.Analysis{Days: 1, Dimension: "total", ProjectID: "default", GroupID: g.ID}
	if _, e = m.Analyze(ctx, member, q); e == nil {
		t.Fatal("unscoped report")
	}
	q.Personal = true
	q.UserID = "someoneElse"
	check := func() {
		t.Helper()
		r, e := m.Analyze(ctx, member, q)
		must(e)
		if len(r.Rows) != 1 || r.Rows[0] != (cp.Statistics{Label: "total", Requests: 1, Successes: 1, Attempts: 1, Active: 1, Cost: "3", Tokens: 3}) {
			t.Fatalf("report %+v", r)
		}
	}
	check()
	job, e := m.Export(ctx, member, q, "")
	must(e)
	must(m.ProcessExports(ctx))
	job, e = m.Export(ctx, member, cp.Analysis{}, job.ID)
	must(e)
	if job.Report == nil {
		t.Fatal("missing report")
	}
	member.Grants = nil
	if _, e = m.Export(ctx, member, q, job.ID); e == nil {
		t.Fatal("stale report after revoke")
	}
	_, member, e = m.LoginSession(ctx, cp.Digest("admin"), time.Hour, time.Minute, uid, hash)
	must(e)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		b := string(data)
		if strings.Count(b, "\n") != 2 || strings.Contains(b, key.Secret) || strings.Contains(b, "password") || !strings.Contains(b, spec.ID) {
			t.Error("unexpected analytics block")
		}
		w.WriteHeader(503)
	}))
	defer sink.Close()
	t.Setenv("CLICKHOUSE_URL", sink.URL)
	t.Setenv("CLICKHOUSE_PASSWORD", "disposable")
	m.Analytics, e = postgres.NewWarehouse()
	must(e)
	if _, e = m.Deliver(ctx); e == nil {
		t.Fatal("delivery error swallowed")
	}
	var count int
	must(pool.QueryRow(ctx, "SELECT count(*) FROM "+schema+".gateway_outbox").Scan(&count))
	if count != 2 {
		t.Fatalf("lost batch: %d", count)
	}
	if url := os.Getenv("TEST_CLICKHOUSE_URL"); url != "" {
		t.Setenv("CLICKHOUSE_URL", url)
		t.Setenv("CLICKHOUSE_PASSWORD", os.Getenv("TEST_CLICKHOUSE_PASSWORD"))
		t.Setenv("CLICKHOUSE_USER", os.Getenv("TEST_CLICKHOUSE_USER"))
		m.Analytics, e = postgres.NewWarehouse()
		must(e)
		for i := 0; i < 2; i++ {
			if i > 0 {
				_, e = pool.Exec(ctx, "INSERT INTO "+schema+".gateway_outbox(entity,entity_id,revision) SELECT entity,entity_id,revision FROM "+schema+".gateway_facts")
				must(e)
			}
			n, e := m.Deliver(ctx)
			must(e)
			if n != 2 {
				t.Fatal(n)
			}
			check()
		}
		// A failed terminal frame supersedes the original success in FINAL,
		// even after duplicate inserts of the earlier request version.
		must(m.EndRequest(ctx, spec.Metadata.RequestID, cp.RequestEnd{Status: "failed", Delivery: "failed", HTTPStatus: 200}))
		sent, err := m.Deliver(ctx)
		must(err)
		report, err := m.Analyze(ctx, member, q)
		must(err)
		if sent != 1 || len(report.Rows) != 1 || report.Rows[0].Successes != 0 || report.Rows[0].Requests != 1 {
			t.Fatalf("warehouse correction %+v, events %d", report, sent)
		}

	}
}
