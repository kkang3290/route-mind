//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/data/postgres"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func requireNoError(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func analyticsStore(t *testing.T, pool *pgxpool.Pool, schema string, m *postgres.Managed, n int32) *postgres.Managed {
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams["route_mind.analytics"] = "on"
	cfg.MaxConns = n
	db, e := pgxpool.NewWithConfig(context.Background(), cfg)
	requireNoError(t, e)
	t.Cleanup(db.Close)
	mm, e := postgres.NewManaged(db, schema, m.Registry(), "fixture-epoch")
	requireNoError(t, e)
	return mm
}
func useTestWarehouse(t *testing.T, m *postgres.Managed, h http.HandlerFunc) {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	t.Setenv("CLICKHOUSE_URL", srv.URL)
	t.Setenv("CLICKHOUSE_PASSWORD", "test")
	t.Setenv("APP_ENV", "test")
	w, e := postgres.NewWarehouse()
	requireNoError(t, e)
	m.Analytics = w
}

func TestInvariantCorrectionRace(t *testing.T) {
	m, id, pool, s := managedFixture(t)
	mm := analyticsStore(t, pool, s, m, 3)
	ctx, spec := startAttempt(t, m, id)
	h, e := m.Prepare(ctx, spec)
	requireNoError(t, e)
	requireNoError(t, h.Dispatch(ctx))
	requireNoError(t, h.Finalize(ctx, llm.AttemptResult{Dispatched: true, Usage: llm.Usage{Known: true, InputTokens: 2, OutputTokens: 1}}))
	requireNoError(t, m.EndRequest(ctx, spec.Metadata.RequestID, cp.RequestEnd{Status: "completed", Delivery: "unconfirmed", HTTPStatus: 200}))
	a, e := m.Attempt(ctx, spec.ID)
	requireNoError(t, e)
	for _, sql := range []string{"UPDATE " + s + ".gateway_requests SET started_at=now()-interval '3 days', ended_at=now()-interval '3 days'", "UPDATE " + s + ".gateway_attempts SET started_at=now()-interval '3 days', updated_at=now()-interval '3 days'", "INSERT INTO " + s + ".gateway_usage_daily(day,project_id,model) SELECT (started_at AT TIME ZONE 'UTC')::date,'default','small' FROM " + s + ".gateway_attempts"} {
		_, e = pool.Exec(ctx, sql)
		requireNoError(t, e)
	}
	guard, e := pool.Begin(ctx)
	requireNoError(t, e)
	defer guard.Rollback(ctx)
	_, e = guard.Exec(ctx, "SELECT * FROM "+s+".gateway_usage_daily FOR UPDATE")
	requireNoError(t, e)
	done := make(chan error, 1)
	go func() { done <- m.RetainMetadata(ctx, postgres.Retention{DetailDays: 1, AuditDays: 90}, 32) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var blocked bool
		requireNoError(t, pool.QueryRow(ctx, "SELECT exists(select from pg_stat_activity where wait_event_type='Lock' AND query like '%'||$1::text||'%gateway_usage_daily%')", s).Scan(&blocked))
		if blocked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not blocked")
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, e = mm.Reconcile(ctx, spec.ID, a.Version, llm.Usage{Known: true, InputTokens: 99, OutputTokens: 1}, "verified correction", "operator")
	if e == nil || llm.AsError(e).Status != 409 {
		t.Errorf("expected explicit archival conflict, got %v", e)
	}
	requireNoError(t, guard.Commit(ctx))
	requireNoError(t, <-done)
	var archived, charged, pending, details int64
	requireNoError(t, pool.QueryRow(ctx, `SELECT
 (SELECT sum(cost_micros) FROM `+s+`.gateway_usage_daily),
 (SELECT sum(used) FROM `+s+`.gateway_accounts WHERE scope_type='key' AND metric='cost'),
 (SELECT count(*) FROM `+s+`.gateway_outbox),
 (SELECT count(*) FROM `+s+`.gateway_attempts)`).Scan(&archived, &charged, &pending, &details))
	if archived != 3 || charged != archived || pending != 0 || details != 0 {
		t.Fatalf("archive=%d charged=%d pending=%d details=%d", archived, charged, pending, details)
	}
}

func TestInvariantLateEnd(t *testing.T) {
	m, id, pool, s := managedFixture(t)
	mm := analyticsStore(t, pool, s, m, 3)
	ctx, spec := startAttempt(t, mm, id)
	_, e := pool.Exec(ctx, "UPDATE "+s+".gateway_requests SET deadline_at=now()-interval '1 second'")
	requireNoError(t, e)
	requireNoError(t, mm.ReapAccounting(ctx, 64))
	type fact struct{ Revision, Successes int }
	received := make(chan fact, 4)
	useTestWarehouse(t, mm, func(w http.ResponseWriter, r *http.Request) {
		var row fact
		if err := json.NewDecoder(r.Body).Decode(&row); err != nil {
			t.Error(err)
		}
		received <- row
	})
	var version int
	deliver := func(success int) {
		t.Helper()
		n, err := mm.Deliver(ctx)
		requireNoError(t, err)
		if n != 1 {
			t.Fatalf("expected one correction, got %d", n)
		}
		row := <-received
		if row.Revision <= version || row.Successes != success {
			t.Fatalf("non-monotonic fact %+v after %d", row, version)
		}
		version = row.Revision
	}
	deliver(0)
	complete := cp.RequestEnd{Status: "completed", Delivery: "unconfirmed", HTTPStatus: 200}
	requireNoError(t, mm.EndRequest(ctx, spec.Metadata.RequestID, complete))
	deliver(1)
	requireNoError(t, mm.EndRequest(ctx, spec.Metadata.RequestID, cp.RequestEnd{Status: "failed", Delivery: "failed", HTTPStatus: 200}))
	deliver(0)
	requireNoError(t, mm.EndRequest(ctx, spec.Metadata.RequestID, complete))
	n, err := mm.Deliver(ctx)
	requireNoError(t, err)
	if n != 0 {
		t.Fatal("stale end overwrote delivery failure")
	}
}

func TestInvariantPool(t *testing.T) {
	m, _, pool, s := managedFixture(t)
	mm := analyticsStore(t, pool, s, m, 1)
	ctx := context.Background()
	g, e := m.SaveGroup(ctx, cp.Session{Platform: true}, cp.Group{ProjectID: "default", Name: "test", Enabled: true, Roles: []string{"developer"}})
	requireNoError(t, e)
	actor := cp.Session{UserID: "tenant-admin", Grants: []cp.Grant{{TenantID: "default", ProjectID: "another", Permissions: []string{"tenant.manage"}}}}
	_, e = mm.Directory(ctx, actor, "users", "default", "", "", "")
	requireNoError(t, e)
	ctx, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
	defer cancel()
	_, e = mm.Invite(ctx, actor, cp.Invitation{Login: "member", Name: "One", GroupID: g.ID})
	if e != nil {
		t.Errorf("allowed outside tx; inside tx: %v, ctx: %v", e, ctx.Err())
	}
}

func TestInvariantExportQueue(t *testing.T) {
	m, _, _, _ := managedFixture(t)
	ctx := context.Background()
	var calls atomic.Int32
	useTestWarehouse(t, m, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("param_model") == "slow" {
			calls.Add(1)
			w.WriteHeader(500)
		}
	})
	actor := cp.Session{Platform: true, ID: "root"}
	q := cp.Analysis{ProjectID: "default", Dimension: "total", Days: 1, Model: "slow"}
	_, e := m.Export(ctx, actor, q, "")
	requireNoError(t, e)
	q.Model = "ok"
	b, e := m.Export(ctx, actor, q, "")
	requireNoError(t, e)
	for range 3 {
		_ = m.ProcessExports(ctx)
	}
	b, e = m.Export(ctx, actor, q, b.ID)
	requireNoError(t, e)
	if calls.Load() != 1 || b.Report == nil || b.Status != "completed" {
		t.Errorf("first job attempted %d times; second result: %v", calls.Load(), b.Report)
	}
}

func TestInvariantStaleRemoval(t *testing.T) {
	m, _, pool, s := managedFixture(t)
	ctx := context.Background()
	root := cp.Session{Platform: true, ID: "root"}
	g, e := m.SaveGroup(ctx, root, cp.Group{ProjectID: "default", Name: "test", Enabled: true, Roles: []string{"developer"}})
	requireNoError(t, e)
	in := cp.Invitation{GroupID: g.ID, Login: "test", Name: "test"}
	a, e := m.Invite(ctx, root, in)
	requireNoError(t, e)
	requireNoError(t, m.Activate(ctx, a.Token, "test-password-long"))
	directory, e := m.Directory(ctx, root, "users", "default", g.ID, "", "")
	requireNoError(t, e)
	member := directory.(cp.Page[cp.Member]).Data[0]
	op := cp.WorkspaceAction{ID: a.ID, GroupID: g.ID, PrincipalID: member.PrincipalID}
	_, e = m.UserAction(ctx, root, "remove", op)
	requireNoError(t, e)
	_, e = m.Invite(ctx, root, in)
	requireNoError(t, e)
	_, e = m.UserAction(ctx, root, "remove", op)
	var generations, active int
	requireNoError(t, pool.QueryRow(ctx, "SELECT count(*),count(*) FILTER(WHERE active) FROM "+s+".gateway_members WHERE user_id=$1", a.ID).Scan(&generations, &active))
	if active != 1 || e == nil || llm.AsError(e).Status != 409 {
		t.Errorf("replayed removal affected new generation: generations=%d active=%d err=%v", generations, active, e)
	}
}

func TestInvariantMembershipLimit(t *testing.T) {
	m, _, pool, s := managedFixture(t)
	ctx := context.Background()
	root := cp.Session{Platform: true, ID: "root"}
	g, e := m.SaveGroup(ctx, root, cp.Group{ProjectID: "default", Name: "test", Enabled: true, Roles: []string{"developer"}})
	requireNoError(t, e)
	in := cp.Invitation{GroupID: g.ID, Login: "test", Name: "test"}
	a, e := m.Invite(ctx, root, in)
	requireNoError(t, e)
	requireNoError(t, m.Activate(ctx, a.Token, "test-password-long"))
	for _, sql := range []string{"INSERT INTO " + s + ".gateway_groups(id,project_id,name) SELECT 'g'||i,'default','grp'||i FROM generate_series(1,500) i", "INSERT INTO " + s + ".gateway_bindings SELECT 'g'||i,'developer' FROM generate_series(1,500) i", "INSERT INTO " + s + ".gateway_principals(id,project_id,name) SELECT 'n'||i,'default','load' FROM generate_series(1,499) i", "INSERT INTO " + s + ".gateway_members SELECT 'n'||i,'" + a.ID + "','g'||i FROM generate_series(1,499) i"} {
		_, e = pool.Exec(ctx, sql)
		requireNoError(t, e)
	}
	uid, hash, e := m.VerifyPassword(ctx, "test", "test-password-long")
	requireNoError(t, e)
	token, session, e := m.LoginSession(ctx, cp.Digest("admin"), time.Hour, time.Minute, uid, hash)
	requireNoError(t, e)
	if len(session.Grants) != 500 {
		t.Fatal(len(session.Grants))
	}
	in.GroupID = "g500"
	if _, err := m.Invite(ctx, root, in); err == nil || llm.AsError(err).Code != "membership_limit" {
		t.Fatalf("expected membership limit, got %v", err)
	}
	_, e = m.Session(ctx, token, cp.Digest("admin"), "", time.Minute)
	requireNoError(t, e)
	_, _, e = m.LoginSession(ctx, cp.Digest("admin"), time.Hour, time.Minute, uid, hash)
	requireNoError(t, e)
}

func TestInvariantLastAdmin(t *testing.T) {
	m, _, pool, s := managedFixture(t)
	ctx := context.Background()
	root := cp.Session{Platform: true, ID: "root"}
	makeAdmin := func(parent cp.Session, name string) cp.Session {
		a, e := m.Invite(ctx, parent, cp.Invitation{Login: name, Name: name, Platform: true})
		requireNoError(t, e)
		requireNoError(t, m.Activate(ctx, a.Token, "test-password-long"))
		uid, hash, e := m.VerifyPassword(ctx, name, "test-password-long")
		requireNoError(t, e)
		_, v, e := m.LoginSession(ctx, cp.Digest("admin"), time.Hour, time.Minute, uid, hash)
		requireNoError(t, e)
		return v
	}
	a := makeAdmin(root, "admin-a")
	b := makeAdmin(a, "admin-b")
	// Both requests passed the session middleware before either mutation.
	start := make(chan struct{})
	results := make(chan error, 2)
	disable := func(actor, target cp.Session) {
		<-start
		_, err := m.UserAction(ctx, actor, "status", cp.WorkspaceAction{ID: target.UserID, Revision: 2, Enabled: false})
		results <- err
	}
	go disable(a, b)
	go disable(b, a)
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || second == nil || llm.AsError(second).Code != "permission_denied" {
		t.Fatalf("expected one change and one denied stale actor, got %v, %v", first, second)
	}
	var n int
	requireNoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM "+s+".gateway_users WHERE enabled AND platform AND password_hash is not null").Scan(&n))
	if n != 1 {
		t.Errorf("expected one usable admin, got %d", n)
	}
}

func TestInvariantExpiredSlots(t *testing.T) {
	_, p, s := setup(t)
	ctx := context.Background()
	m, e := postgres.New(p, s, postgres.Options{MaxRuns: 1, MaxRunsPerPrincipal: 1})
	requireNoError(t, e)
	_, _, e = m.Create(ctx, newRun(t), "first", digest("first"))
	requireNoError(t, e)
	_, e = p.Exec(ctx, "UPDATE "+s+".agent_runs SET status='completed',operation_id=NULL,deadline_at=now()-interval '2 minutes',expires_at=now()-interval '1 minute',created_at=now()-interval '10 minutes'")
	requireNoError(t, e)
	_, _, e = m.Create(ctx, newRun(t), "second", digest("second"))
	if e != nil {
		t.Errorf("expired item consumes slot: %v", e)
	}
}

func TestInvariantPersonalKeyAudit(t *testing.T) {
	m, _, _, _ := managedFixture(t)
	ctx := context.Background()
	root := cp.Session{Platform: true, ID: "root"}
	g, e := m.SaveGroup(ctx, root, cp.Group{ProjectID: "default", Name: "audited", Enabled: true, Roles: []string{"developer"}, Models: []string{"small"}, Providers: []string{"p"}})
	requireNoError(t, e)
	a, e := m.Invite(ctx, root, cp.Invitation{GroupID: g.ID, Login: "tester", Name: "tester"})
	requireNoError(t, e)
	requireNoError(t, m.Activate(ctx, a.Token, "test-password-long"))
	uid, hash, e := m.VerifyPassword(ctx, "tester", "test-password-long")
	requireNoError(t, e)
	_, actor, e := m.LoginSession(ctx, cp.Digest("admin"), time.Hour, time.Minute, uid, hash)
	requireNoError(t, e)
	k, e := m.PersonalKey(ctx, actor, cp.PersonalKey{GroupID: g.ID, Name: "personal"})
	requireNoError(t, e)
	requireNoError(t, m.RevokePersonal(ctx, actor, cp.WorkspaceAction{ID: k.Key.ID, Revision: k.Key.Revision}))
	actions := func(project string) []string {
		page, e := m.AuditEvents(ctx, cp.Query{ProjectID: project, Limit: 100})
		requireNoError(t, e)
		var result []string
		for _, row := range page.Data {
			if row.Target == k.Key.ID {
				result = append(result, row.Action)
			}
		}
		return result
	}
	all, local := actions(""), actions("default")
	if len(all) != len(local) {
		t.Errorf("all key events=%v, project view=%v", all, local)
	}
}

func TestInvariantAnalysisWindow(t *testing.T) {
	m, _, _, _ := managedFixture(t)
	_, err := m.Analyze(context.Background(), cp.Session{Platform: true}, cp.Analysis{ProjectID: "default", Days: 31, Dimension: "day"})
	if err == nil {
		t.Fatal("accepted a time range beyond retention")
	}
}

func TestInvariantMinuteRollover(t *testing.T) {
	m, id, p, s := managedFixture(t)
	ctx, spec := startAttempt(t, m, id)
	h, e := m.Prepare(ctx, spec)
	requireNoError(t, e)
	requireNoError(t, h.Dispatch(ctx))
	requireNoError(t, h.Finalize(ctx, llm.AttemptResult{Dispatched: true}))
	var old int
	requireNoError(t, p.QueryRow(ctx, "SELECT count(*) FROM "+s+".gateway_accounts WHERE metric<>'cost'").Scan(&old))
	if old != 0 {
		t.Fatal("new reservations still create permanent minute accounts", old)
	}
	// Move the entire first holding window back, then reuse the same
	// personal buckets at the next admission without a wall-clock sleep.
	_, e = p.Exec(ctx, "UPDATE "+s+".gateway_minute_accounts SET window_start=window_start-interval '1 day'; UPDATE "+s+".gateway_holds SET charges=jsonb_set(charges,'{minute}',to_jsonb((charges->>'minute')::timestamptz-interval '1 day'))")
	requireNoError(t, e)
	c2, second := startAttempt(t, m, id)
	next, e := m.Prepare(c2, second)
	requireNoError(t, e)
	requireNoError(t, next.Dispatch(c2))
	requireNoError(t, next.Finalize(c2, llm.AttemptResult{Dispatched: true, Usage: llm.Usage{Known: true, InputTokens: 4}}))
	prior, e := m.Attempt(ctx, spec.ID)
	requireNoError(t, e)
	_, e = m.Reconcile(ctx, spec.ID, prior.Version, llm.Usage{Known: true, InputTokens: 7}, "late invoice", "operator")
	requireNoError(t, e)
	var rows, tokens, spent, reserved int64
	requireNoError(t, p.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM `+s+`.gateway_minute_accounts WHERE scope_type='key'),
 (SELECT sum(used) FROM `+s+`.gateway_minute_accounts WHERE scope_type='key' AND metric='tokens'),
 sum(used),sum(reserved) FROM `+s+`.gateway_accounts WHERE scope_type='key' AND metric='cost'`).Scan(&rows, &tokens, &spent, &reserved))
	if rows != 3 || tokens != 4 || spent != 11 || reserved != 0 {
		t.Fatalf("balances rows=%d tokens=%d cost=%d reserved=%d", rows, tokens, spent, reserved)
	}
}

func TestInvariantMissingFactIsQuarantined(t *testing.T) {
	m, id, p, s := managedFixture(t)
	mm := analyticsStore(t, p, s, m, 3)
	ctx, spec := startAttempt(t, mm, id)
	_, err := p.Exec(ctx, "INSERT INTO "+s+".gateway_outbox(entity,entity_id,revision)VALUES('attempt','missing',1)")
	requireNoError(t, err)
	requireNoError(t, mm.EndRequest(ctx, spec.Metadata.RequestID, cp.RequestEnd{Status: "completed", Delivery: "unconfirmed", HTTPStatus: 200}))
	useTestWarehouse(t, mm, func(w http.ResponseWriter, r *http.Request) {})
	n, err := mm.Deliver(ctx)
	requireNoError(t, err)
	lost, err := mm.Quarantined(ctx)
	requireNoError(t, err)
	if n != 1 || lost != 1 {
		t.Fatalf("sent %d, quarantined %d", n, lost)
	}
}

func TestInvariantReportLeaseFencing(t *testing.T) {
	m, _, p, s := managedFixture(t)
	ctx := context.Background()
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	useTestWarehouse(t, m, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			w.WriteHeader(http.StatusBadGateway)
		}
	})
	root := cp.Session{Platform: true, ID: "root"}
	job, e := m.Export(ctx, root, cp.Analysis{ProjectID: "default", Dimension: "total", Days: 1}, "")
	requireNoError(t, e)
	done := make(chan error, 1)
	go func() { done <- m.ProcessExports(ctx) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("worker exited: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("worker blocked")
	}
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	requireNoError(t, m.ProcessExports(ctx))
	if calls.Load() != 1 {
		t.Fatal("live lease claimed twice")
	}
	_, e = p.Exec(ctx, "UPDATE "+s+".gateway_exports SET available_at=now()-interval '1 second'")
	requireNoError(t, e)
	requireNoError(t, m.ProcessExports(ctx))
	close(release)
	if <-done == nil {
		t.Fatal("expected the old warehouse request to fail")
	}
	result, e := m.Export(ctx, root, cp.Analysis{}, job.ID)
	requireNoError(t, e)
	if calls.Load() != 2 || result.Status != "completed" || result.Report == nil {
		t.Fatalf("late worker changed report %+v", result)
	}
}

func TestPointDeliveryMatchesRangeReport(t *testing.T) {
	m, id, db, _ := managedFixture(t)
	ctx, spec := startAttempt(t, m, id)
	h, e := m.Prepare(ctx, spec)
	requireNoError(t, e)
	requireNoError(t, h.Dispatch(ctx))
	requireNoError(t, h.Finalize(ctx, llm.AttemptResult{Dispatched: true, Usage: llm.Usage{Known: true, InputTokens: 7}}))
	requireNoError(t, m.EndRequest(ctx, spec.Metadata.RequestID, cp.RequestEnd{Status: "completed", HTTPStatus: 200}))
	// A request can begin in an older partition than its last attempt.
	_, e = db.Exec(ctx, "UPDATE gateway_requests SET started_at=started_at-interval '2 months' WHERE id=$1", spec.Metadata.RequestID)
	requireNoError(t, e)
	var total, matched int
	requireNoError(t, db.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE to_jsonb(f)=to_jsonb(d))
 FROM gateway_facts f FULL JOIN gateway_delivery_facts d USING(entity,entity_id)`).Scan(&total, &matched))
	if total != 2 || matched != total {
		t.Fatalf("report and delivery projections diverged: %d/%d", matched, total)
	}
}

func TestMinuteAdmissionRollsBackAllScopes(t *testing.T) {
	m, id, db, _ := managedFixture(t)
	ctx := context.Background()
	_, e := m.UpdatePolicy(ctx, "projects", "default", 1, cp.Policy{Limits: cp.Limits{RequestRPM: 1}}, "operator")
	requireNoError(t, e)
	// Pre-policy sharded usage, also covering a minute boundary during the test.
	_, e = db.Exec(ctx, `INSERT INTO gateway_minute_accounts(scope_type,scope_id,metric,window_start,bucket,used)
 SELECT 'project','default','requests',date_trunc('minute',now())+i*interval '1 minute',i+1,1 FROM generate_series(0,1)i`)
	requireNoError(t, e)
	state, e := m.Current(ctx)
	requireNoError(t, e)
	err := m.StartRequest(ctx, id, cp.RequestStart{ID: llm.NewAttemptID(), Route: "/v1/chat/completions", Model: "small", Revision: state.DesiredRevision, Deadline: time.Now().Add(time.Minute)})
	if err == nil || llm.AsError(err).Code != "budget_exhausted" {
		t.Fatalf("sharded usage ignored: %v", err)
	}
	var balances, used, requests int
	requireNoError(t, db.QueryRow(ctx, `SELECT count(*),sum(used),(SELECT count(*) FROM gateway_requests) FROM gateway_minute_accounts`).Scan(&balances, &used, &requests))
	if balances != 2 || used != 2 || requests != 0 {
		t.Fatalf("partial charge after rejection: %d balances, %d used, %d requests", balances, used, requests)
	}
}
