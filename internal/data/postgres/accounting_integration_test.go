//go:build integration

package postgres_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/data/postgres"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func managed(t *testing.T) (*postgres.Managed, controlplane.Identity) {
	t.Helper()
	m, id, _, _ := managedFixture(t)
	return m, id
}
func managedFixture(t *testing.T) (*postgres.Managed, controlplane.Identity, *pgxpool.Pool, string) {
	t.Helper()
	_, pool, schema := setup(t)
	m, e := postgres.NewManaged(pool, schema, controlplane.Registry{Connections: []controlplane.Connection{{ID: "p", Format: "openai", Resource: "p"}}}, "fixture-epoch")
	if e != nil {
		t.Fatal(e)
	}
	doc := controlplane.Document{Models: []llm.Model{{ID: "small", Provider: "p", Upstream: "native", MaxInputBytes: 4096, MaxOutputTokens: 1024}}, Agent: controlplane.AgentSettings{DecisionModel: "small", Models: []string{"small"}, Providers: []string{"p"}}}
	e = m.Bootstrap(context.Background(), controlplane.BootstrapSpec{Document: doc, Digest: controlplane.Digest("fixture"), ResourceEpoch: "fixture-epoch", Principals: []controlplane.BootstrapPrincipal{{ID: "alice", Models: []string{"small"}, Providers: []string{"p"}, AllowAgent: true, KeyDigest: controlplane.Digest("fixture-key"), KeyPrefix: "fixture"}}})
	if e != nil {
		t.Fatal(e)
	}
	id, e := m.Authenticate(context.Background(), "fixture-key")
	if e != nil {
		t.Fatal(e)
	}
	return m, id, pool, schema
}
func startAttempt(t *testing.T, m *postgres.Managed, id controlplane.Identity) (context.Context, llm.AttemptSpec) {
	t.Helper()
	ctx := context.Background()
	state, e := m.Current(ctx)
	if e != nil {
		t.Fatal(e)
	}
	r := controlplane.RequestStart{ID: llm.NewAttemptID(), Route: "/v1/chat/completions", Model: "small", Revision: state.DesiredRevision, Deadline: time.Now().Add(time.Minute)}
	if e = m.StartRequest(ctx, id, r); e != nil {
		t.Fatal(e)
	}
	md := id.Metadata
	md.RequestID = r.ID
	md.Revision = r.Revision
	ctx = llm.WithCallMetadata(ctx, md)
	return ctx, llm.AttemptSpec{ID: llm.NewAttemptID(), Metadata: md, Model: "small", Deployment: llm.Deployment{ID: "small@p", Provider: "p", Resource: "p", Upstream: "native", Price: &llm.Price{Version: "v1", InputMicros: 1000000, OutputMicros: 1000000}}, Purpose: "direct", InputBytes: 1, MaxOutputTokens: 1, StartedAt: time.Now()}
}
func TestManagedRejectsMalformedAttemptIDBeforeDatabaseMutation(t *testing.T) {
	m, id, pool, _ := managedFixture(t)
	ctx, s := startAttempt(t, m, id)
	pool.Close() // Invalid IDs must be rejected even when storage cannot be used.
	s.ID = "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"
	if _, e := m.Prepare(ctx, s); e == nil || llm.AsError(e).Status != 400 {
		t.Fatalf("malformed ID reached storage: %v", e)
	}
}

func TestManagedValidatesEveryDeploymentAgainstBootstrapRegistry(t *testing.T) {
	m, _ := managed(t)
	ctx := context.Background()
	state, e := m.Current(ctx)
	if e != nil {
		t.Fatal(e)
	}
	rev, e := m.Revision(ctx, state.DesiredRevision)
	if e != nil {
		t.Fatal(e)
	}
	rev.Document.Models[0].Deployments = []llm.Deployment{{ID: "a", Provider: "p", Upstream: "native"}, {ID: "b", Provider: "unregistered", Upstream: "native"}}
	if e = m.ValidateDocument(rev.Document); e == nil {
		t.Fatal("unregistered secondary provider accepted")
	}
	rev.Document.Models[0].Deployments[1].Provider = "p"
	rev.Document.Models[0].Deployments[1].Resource = "other-account"
	if e = m.ValidateDocument(rev.Document); e == nil {
		t.Fatal("arbitrary quota-resource rebinding accepted")
	}
}
func TestManagedRejectsUnverifiedProtocolProfiles(t *testing.T) {
	m, _ := managed(t)
	ctx := context.Background()
	state, _ := m.Current(ctx)
	rev, e := m.Revision(ctx, state.DesiredRevision)
	if e != nil {
		t.Fatal(e)
	}
	rev.Document.Models[0].Deployments = []llm.Deployment{{ID: "d", Provider: "p", Upstream: "native", JSONSchema: true, StructuredProfile: "unverified"}}
	if m.ValidateDocument(rev.Document) == nil {
		t.Fatal("unverified strict structured profile accepted")
	}
	rev.Document.Models[0].Deployments[0].StructuredProfile = llm.StructuredProfileOpenAI
	if e = m.ValidateDocument(rev.Document); e != nil {
		t.Fatal(e)
	}
}

type fixedTokenEstimator struct{ estimate llm.TokenEstimate }

func (e fixedTokenEstimator) EstimateTokens(context.Context, llm.AttemptSpec) (llm.TokenEstimate, error) {
	return e.estimate, nil
}

func TestManagedUsesVersionedPluggableEstimatorForTokensAndMoney(t *testing.T) {
	old, id, pool, schema := managedFixture(t)
	m, e := postgres.NewManaged(pool, schema, old.Registry(), "fixture-epoch", postgres.ManagedOptions{Estimator: fixedTokenEstimator{llm.TokenEstimate{Version: "fixture-estimator-v2", InputTokens: 7, OutputTokens: 1}}})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if _, e = m.UpdatePolicy(ctx, "projects", "default", 1, controlplane.Policy{Limits: controlplane.Limits{MonthlyBudgetMicros: 8}}, "operator"); e != nil {
		t.Fatal(e)
	}
	c, s := startAttempt(t, m, id)
	if _, e = m.Prepare(c, s); e != nil {
		t.Fatalf("custom estimate ignored: %v", e)
	}
	a, e := m.Attempt(ctx, s.ID)
	if e != nil || a.EstimatedTokens != 8 || a.ReservedCostMicros == nil || *a.ReservedCostMicros != 8 {
		t.Fatalf("wrong estimated reservation: %+v %v", a, e)
	}
	var version string
	if e = pool.QueryRow(ctx, "SELECT data->>'estimator' FROM "+schema+".gateway_ledger WHERE attempt_id=$1 AND kind='prepared'", s.ID).Scan(&version); e != nil || version != "fixture-estimator-v2" {
		t.Fatalf("estimator version lost: %q %v", version, e)
	}
}

func TestManagedInvalidEstimatorCannotReachStorage(t *testing.T) {
	old, id, pool, schema := managedFixture(t)
	m, e := postgres.NewManaged(pool, schema, old.Registry(), "fixture-epoch", postgres.ManagedOptions{Estimator: fixedTokenEstimator{llm.TokenEstimate{Version: "invalid", InputTokens: -1, OutputTokens: 1}}})
	if e != nil {
		t.Fatal(e)
	}
	ctx, s := startAttempt(t, m, id)
	pool.Close()
	if _, e = m.Prepare(ctx, s); e == nil || llm.AsError(e).Status != 400 {
		t.Fatalf("invalid estimate reached storage: %v", e)
	}
}

func TestManagedReservationSettlementIsIdempotentAndRetainsUnknown(t *testing.T) {
	m, id := managed(t)
	ctx, spec := startAttempt(t, m, id)
	h, e := m.Prepare(ctx, spec)
	if e != nil {
		t.Fatal(e)
	}
	if e = h.Dispatch(ctx); e != nil {
		t.Fatal(e)
	}
	result := llm.AttemptResult{Dispatched: true, Usage: llm.Usage{Known: true, InputTokens: 2, OutputTokens: 1}}
	if e = h.Finalize(ctx, result); e != nil {
		t.Fatal(e)
	}
	if e = h.Finalize(ctx, result); e != nil {
		t.Fatalf("duplicate settlement: %v", e)
	}
	a, e := m.Attempt(ctx, spec.ID)
	if e != nil || a.State != "settled" || a.CostMicros == nil || *a.CostMicros != 3 {
		t.Fatalf("settlement=%+v err=%v", a, e)
	}
	ctx, spec = startAttempt(t, m, id)
	h, e = m.Prepare(ctx, spec)
	if e != nil {
		t.Fatal(e)
	}
	if e = h.Dispatch(ctx); e != nil {
		t.Fatal(e)
	}
	if e = h.Finalize(ctx, llm.AttemptResult{Dispatched: true, ErrorCode: "cancelled"}); e != nil {
		t.Fatal(e)
	}
	a, e = m.Attempt(ctx, spec.ID)
	if e != nil || a.State != "unknown" || a.CostMicros != nil || a.ReservedCostMicros == nil {
		t.Fatalf("unknown was made free: %+v %v", a, e)
	}
	if e = h.Abort(ctx, context.Canceled); e == nil {
		t.Fatal("dispatched attempt reservation was released")
	}
}
func TestManagedActualUsageAboveReservationIsFullyChargedAndBlocksLaterCalls(t *testing.T) {
	m, id := managed(t)
	ctx := context.Background()
	if _, e := m.UpdatePolicy(ctx, "projects", "default", 1, controlplane.Policy{Limits: controlplane.Limits{MonthlyBudgetMicros: 100}}, "operator"); e != nil {
		t.Fatal(e)
	}
	c, s := startAttempt(t, m, id)
	h, e := m.Prepare(c, s)
	if e != nil {
		t.Fatal(e)
	}
	if e = h.Dispatch(c); e != nil {
		t.Fatal(e)
	}
	if e = h.Finalize(c, llm.AttemptResult{Dispatched: true, Usage: llm.Usage{Known: true, InputTokens: 100, OutputTokens: 50}}); e != nil {
		t.Fatal(e)
	}
	a, e := m.Attempt(ctx, s.ID)
	if e != nil || a.CostMicros == nil || *a.CostMicros != 150 {
		t.Fatalf("usage was clipped to reservation: %+v %v", a, e)
	}
	policy, e := m.Policy(ctx, "projects", "default")
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, account := range policy.Accounts {
		if account.Metric == "cost" {
			found = true
			if account.Used != 150 || account.Reserved != 0 {
				t.Fatalf("incorrect overage account: %+v", account)
			}
		}
	}
	if !found {
		t.Fatal("missing monetary account")
	}
	c, s = startAttempt(t, m, id)
	if _, e = m.Prepare(c, s); e == nil || llm.AsError(e).Status != 429 {
		t.Fatalf("overrun did not block subsequent dispatch: %v", e)
	}
}

func TestManagedCrashedDispatchRecoveryRetainsUnknownMoney(t *testing.T) {
	m, id, pool, schema := managedFixture(t)
	ctx, s := startAttempt(t, m, id)
	h, e := m.Prepare(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	if e = h.Dispatch(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, "UPDATE "+schema+".gateway_attempts SET deadline_at=clock_timestamp()-interval '1 second' WHERE id=$1", s.ID); e != nil {
		t.Fatal(e)
	}
	if e = m.ReapAccounting(ctx, 16); e != nil {
		t.Fatal(e)
	}
	a, e := m.Attempt(ctx, s.ID)
	if e != nil || a.State != "unknown" || a.UsageKnown || a.CostMicros != nil {
		t.Fatalf("crash became free or replayable: %+v %v", a, e)
	}
	policy, e := m.Policy(ctx, "projects", "default")
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, account := range policy.Accounts {
		if account.Metric == "cost" {
			found = true
			if account.Reserved != 66 {
				t.Fatalf("crash lost conservative hold: %+v", account)
			}
		}
	}
	if !found {
		t.Fatal("missing monetary account")
	}
	if e = h.Dispatch(ctx); e == nil {
		t.Fatal("expired unknown dispatch replayed")
	}
}

func TestManagedPriorMonthUnknownHoldConstrainsNewMonthUntilReconciliation(t *testing.T) {
	m, id, pool, schema := managedFixture(t)
	ctx := context.Background()
	if _, e := m.UpdatePolicy(ctx, "projects", "default", 1, controlplane.Policy{Limits: controlplane.Limits{MonthlyBudgetMicros: 100}}, "operator"); e != nil {
		t.Fatal(e)
	}
	c, s := startAttempt(t, m, id)
	h, e := m.Prepare(c, s)
	if e != nil {
		t.Fatal(e)
	}
	if e = h.Dispatch(c); e != nil {
		t.Fatal(e)
	}
	if e = h.Finalize(c, llm.AttemptResult{Dispatched: true}); e != nil {
		t.Fatal(e)
	}
	// Move only the monetary enforcement windows across the UTC month boundary.
	for _, statement := range []string{
		"INSERT INTO " + schema + ".gateway_accounts (scope_type,scope_id,metric,window_start,used,reserved,bucket) SELECT scope_type,scope_id,metric,window_start-interval '1 month',used,reserved,bucket FROM " + schema + ".gateway_accounts WHERE metric='cost'",
		"UPDATE " + schema + ".gateway_holds SET charges=jsonb_set(charges,'{month}',to_jsonb((charges->>'month')::timestamptz-interval '1 month'))",
		"UPDATE " + schema + ".gateway_reservations SET window_start=window_start-interval '1 month' WHERE metric='cost'",
		"DELETE FROM " + schema + ".gateway_accounts WHERE metric='cost' AND window_start=date_trunc('month',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'",
	} {
		if _, e = pool.Exec(ctx, statement); e != nil {
			t.Fatal(e)
		}
	}
	policy, e := m.Policy(ctx, "projects", "default")
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, account := range policy.Accounts {
		if account.Metric == "cost" {
			found = true
			if account.CarriedReserved != 66 || account.Reserved != 0 {
				t.Fatalf("missing previous-month hold in policy view: %+v", account)
			}
		}
	}
	if !found {
		t.Fatal("no monetary account view")
	}
	next, attempt := startAttempt(t, m, id)
	if _, e = m.Prepare(next, attempt); e == nil || llm.AsError(e).Status != 429 {
		t.Fatalf("previous-month uncertain money became available again: %v", e)
	}
	prior, e := m.Attempt(ctx, s.ID)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.Reconcile(ctx, s.ID, prior.Version, llm.Usage{Known: true, InputTokens: 1, OutputTokens: 1}, "verified prior-month supplier usage", "operator"); e != nil {
		t.Fatal(e)
	}
	if _, e = m.Prepare(next, attempt); e != nil {
		t.Fatalf("reconciled previous-month hold still blocked new month: %v", e)
	}
}

func TestManagedParentBudgetIsAtomicAcrossConcurrentKeys(t *testing.T) {
	m, id := managed(t)
	ctx := context.Background()
	enabled := true
	_, e := m.PutEntity(ctx, "projects", "default", controlplane.EntityInput{Name: "Default project", Enabled: &enabled, Revision: 1, Policy: controlplane.Policy{Limits: controlplane.Limits{MonthlyBudgetMicros: 132}}}, "operator")
	if e != nil {
		t.Fatal(e)
	}
	var specs []llm.AttemptSpec
	for range 8 {
		created, err := m.CreateKey(ctx, controlplane.KeyInput{PrincipalID: id.Metadata.PrincipalID, Name: "Concurrent client"}, "operator")
		if err != nil {
			t.Fatal(err)
		}
		child, err := m.Authenticate(ctx, created.Secret)
		if err != nil {
			t.Fatal(err)
		}
		_, s := startAttempt(t, m, child)
		specs = append(specs, s)
	}
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for _, s := range specs {
		wg.Go(func() {
			if _, e := m.Prepare(ctx, s); e == nil {
				accepted.Add(1)
			} else if llm.AsError(e).Status != 429 {
				t.Errorf("unexpected admission error: %v", e)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 2 {
		t.Fatalf("parent budget over/under reserved: accepted %d want 2", accepted.Load())
	}
}
func TestManagedFinishedRequestCannotDispatchPreparedAttempt(t *testing.T) {
	m, id := managed(t)
	ctx, s := startAttempt(t, m, id)
	h, e := m.Prepare(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	if e = m.EndRequest(ctx, s.Metadata.RequestID, controlplane.RequestEnd{Status: "cancelled", Delivery: "not_started", HTTPStatus: 499}); e != nil {
		t.Fatal(e)
	}
	if e = h.Dispatch(ctx); e == nil {
		t.Fatal("dispatch allowed after its parent request ended")
	}
	if e = h.Abort(ctx, context.Canceled); e != nil {
		t.Fatal(e)
	}
}
func TestManagedExpiredPreparedCleanupFencesDispatch(t *testing.T) {
	m, id, pool, schema := managedFixture(t)
	ctx, s := startAttempt(t, m, id)
	h, e := m.Prepare(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	// Expire only this owned attempt, without depending on host/DB clock skew or
	// imposing a tiny prepare timeout on a loaded CI machine.
	if _, e = pool.Exec(ctx, "UPDATE "+schema+".gateway_attempts SET deadline_at=clock_timestamp()-interval '1 second' WHERE id=$1", s.ID); e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if e = m.ReapAccounting(ctx, 16); e != nil {
			t.Error(e)
		}
	})
	wg.Go(func() {
		if err := h.Dispatch(ctx); err == nil {
			t.Error("expired or reaped attempt dispatched")
		}
	})
	wg.Wait()
	a, e := m.Attempt(ctx, s.ID)
	if e != nil || a.State != "aborted" {
		t.Fatalf("cleanup did not safely release prepared attempt: %+v %v", a, e)
	}
}
func TestManagedUnknownReconciliationPreservesBudgetAndFencesLateUsage(t *testing.T) {
	m, id := managed(t)
	ctx, s := startAttempt(t, m, id)
	h, e := m.Prepare(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	if e = h.Dispatch(ctx); e != nil {
		t.Fatal(e)
	}
	if e = h.Finalize(ctx, llm.AttemptResult{Dispatched: true}); e != nil {
		t.Fatal(e)
	}
	a, e := m.Attempt(ctx, s.ID)
	if e != nil {
		t.Fatal(e)
	}
	corrected, e := m.Reconcile(ctx, s.ID, a.Version, llm.Usage{Known: true, InputTokens: 100, OutputTokens: 10}, "provider invoice checked", "operator")
	if e != nil || corrected.CostMicros == nil || *corrected.CostMicros != 110 {
		t.Fatalf("reconciliation: %+v %v", corrected, e)
	}
	if e = h.Finalize(ctx, llm.AttemptResult{Dispatched: true, Usage: llm.Usage{Known: true, InputTokens: 2, OutputTokens: 1}}); e == nil {
		t.Fatal("late observation overwrote administrator reconciliation")
	}
	if _, e = m.Reconcile(ctx, s.ID, a.Version, llm.Usage{Known: true}, "stale reconciliation", "operator"); e == nil {
		t.Fatal("stale reconciliation accepted")
	}
}
func TestManagedMissingPriceRejectsBudgetedAttempt(t *testing.T) {
	m, id := managed(t)
	ctx, s := startAttempt(t, m, id)
	if _, e := m.PutEntity(ctx, "projects", "default", controlplane.EntityInput{Name: "Budgeted", Revision: 1, Policy: controlplane.Policy{Limits: controlplane.Limits{MonthlyBudgetMicros: 1000}}}, "operator"); e != nil {
		t.Fatal(e)
	}
	s.Deployment.Price = nil
	if _, e := m.Prepare(ctx, s); e == nil || llm.AsError(e).Code != "price_required" {
		t.Fatalf("unpriced dispatch admitted: %v", e)
	}
}
func TestManagedRevocationBetweenPrepareAndDispatchPreventsCall(t *testing.T) {
	m, id := managed(t)
	ctx, spec := startAttempt(t, m, id)
	h, e := m.Prepare(ctx, spec)
	if e != nil {
		t.Fatal(e)
	}
	if e = m.RevokeKey(ctx, id.Metadata.KeyID, 1, "operator"); e != nil {
		t.Fatal(e)
	}
	if e = h.Dispatch(ctx); e == nil {
		t.Fatal("revoked key reached dispatch intent")
	}
	if e = h.Abort(ctx, context.Canceled); e != nil {
		t.Fatal(e)
	}
	a, e := m.Attempt(ctx, spec.ID)
	if e != nil || a.State != "aborted" {
		t.Fatalf("non-dispatched reservation leaked: %+v %v", a, e)
	}
	if _, e = m.Authenticate(ctx, "fixture-key"); e == nil {
		t.Fatal("revoked key authenticated")
	}
}

func TestNewLimitCountsExistingBucketsAndHolds(t *testing.T) {
	m, id, db, _ := managedFixture(t)
	ctx, s := startAttempt(t, m, id)
	h, e := m.Prepare(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	var n int
	if e = db.QueryRow(ctx, "SELECT count(*) FROM gateway_accounts WHERE scope_type='project' AND bucket<>0 AND metric='cost' AND reserved>0").Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	if _, e = m.UpdatePolicy(ctx, "projects", "default", 1, controlplane.Policy{Limits: controlplane.Limits{MonthlyBudgetMicros: 67}}, "operator"); e != nil {
		t.Fatal(e)
	}
	c, next := startAttempt(t, m, id)
	if _, e = m.Prepare(c, next); e == nil || llm.AsError(e).Status != 429 {
		t.Fatalf("budget did not include open hold %v", e)
	}
	if e = h.Abort(ctx, context.Canceled); e != nil {
		t.Fatal(e)
	}
	if _, e = m.Prepare(c, next); e != nil {
		t.Fatalf("original bucket was not refunded %v", e)
	}
}
