package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

type accountCharge struct {
	kind, id, metric string
	window           time.Time
	amount, limit    int64
}

func charges(scopes []cp.Scope, model string, now time.Time, request bool, tokens int64, cost *int64) ([]accountCharge, error) {
	var all []accountCharge
	minute := now.UTC().Truncate(time.Minute)
	month := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, s := range scopes {
		for _, leaf := range []bool{false, true} {
			kind, id, limits := s.Kind, s.ID, s.Policy.Limits
			if leaf {
				kind += ":model"
				id += "\x1f" + model
				limits = s.Policy.Models[model]
			}
			if request {
				all = append(all, accountCharge{kind, id, "requests", minute, 1, limits.RequestRPM})
				continue
			}
			if cost == nil && limits.MonthlyBudgetMicros > 0 {
				return nil, &llm.Error{Control: true, Code: "price_required", Message: "this route has no usable price for a monetary budget", Status: 503}
			}
			all = append(all, accountCharge{kind, id, "attempts", minute, 1, limits.AttemptRPM}, accountCharge{kind, id, "tokens", minute, tokens, limits.TPM})
			amount := int64(0)
			if cost != nil {
				amount = *cost
			}
			all = append(all, accountCharge{kind, id, "cost", month, amount, limits.MonthlyBudgetMicros})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		if a.id != b.id {
			return a.id < b.id
		}
		if a.metric != b.metric {
			return a.metric < b.metric
		}
		return a.window.Before(b.window)
	})
	return all, nil
}
func (m *Managed) charge(ctx context.Context, tx pgx.Tx, items []accountCharge, attemptID string) error {
	// A monetary fence is independent of the calendar window. It serializes
	// admission across midnight, before any per-window rows are locked.
	for _, a := range items {
		if a.metric == "cost" {
			if _, e := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", m.schema+":money:"+a.kind+":"+a.id); e != nil {
				return e
			}
		}
	}
	for _, a := range items {
		_, e := tx.Exec(ctx, "INSERT INTO "+m.table("gateway_accounts")+" (scope_type,scope_id,metric,window_start) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING", a.kind, a.id, a.metric, a.window)
		if e != nil {
			return e
		}
		var used, reserved int64
		e = tx.QueryRow(ctx, "SELECT used,reserved FROM "+m.table("gateway_accounts")+" WHERE scope_type=$1 AND scope_id=$2 AND metric=$3 AND window_start=$4 FOR UPDATE", a.kind, a.id, a.metric, a.window).Scan(&used, &reserved)
		if e != nil {
			return e
		}
		carry := int64(0)
		if a.metric == "cost" {
			// Only unresolved reservations carry forward; verified prior-month expense
			// belongs to its original month, not the new month's consumed amount.
			if e = tx.QueryRow(ctx, "SELECT coalesce(sum(reserved),0)::bigint FROM "+m.table("gateway_accounts")+" WHERE scope_type=$1 AND scope_id=$2 AND metric='cost' AND window_start<>$3", a.kind, a.id, a.window).Scan(&carry); e != nil {
				return e
			}
		}
		if a.amount < 0 || carry < 0 || used > math.MaxInt64-reserved || used+reserved > math.MaxInt64-carry || used+reserved+carry > math.MaxInt64-a.amount {
			return llm.Failure("budget_exhausted", "quota arithmetic limit reached", 429)
		}
		if a.limit > 0 && used+reserved+carry+a.amount > a.limit {
			return &llm.Error{Control: true, Code: "budget_exhausted", Message: "a tenant, project, principal, key or model quota is exhausted", Status: 429, RetryAfter: "60"}
		}
		column := "reserved"
		if attemptID == "" {
			column = "used"
		}
		if _, e = tx.Exec(ctx, "UPDATE "+m.table("gateway_accounts")+" SET "+column+"="+column+"+$5 WHERE scope_type=$1 AND scope_id=$2 AND metric=$3 AND window_start=$4", a.kind, a.id, a.metric, a.window, a.amount); e != nil {
			return e
		}
		if attemptID != "" {
			if _, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_reservations")+" (attempt_id,scope_type,scope_id,metric,window_start,amount) VALUES($1,$2,$3,$4,$5,$6)", attemptID, a.kind, a.id, a.metric, a.window, a.amount); e != nil {
				return e
			}
		}
	}
	return nil
}
func (m *Managed) StartRequest(parent context.Context, id cp.Identity, r cp.RequestStart) error {
	if r.ID == "" || len(r.ID) > 128 || r.Model == "" || r.Revision <= 0 || !r.Deadline.After(time.Now()) || r.Deadline.After(time.Now().Add(2*time.Hour)) {
		return llm.Invalid("invalid inference request identity or deadline")
	}
	return m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		fresh, e := m.identity(ctx, tx, id.Metadata.KeyID, true, true)
		if e != nil {
			return e
		}
		if r.Model == "auto" {
			if !fresh.AllowAgent {
				return llm.Failure("permission_denied", "agent is not permitted", 403)
			}
		} else if !slices.Contains(fresh.Models, r.Model) {
			return llm.Failure("permission_denied", "model is not permitted", 403)
		}
		var revision int64
		var epoch string
		var draining bool
		if e = tx.QueryRow(ctx, "SELECT desired_revision,resource_epoch,draining FROM "+m.table("gateway_state")+" WHERE id=1 FOR SHARE").Scan(&revision, &epoch, &draining); e != nil {
			return e
		}
		if draining || epoch != m.epoch {
			return &llm.Error{Control: true, Code: "not_ready", Message: "gateway resource policy is draining or incompatible", Status: 503}
		}
		if revision != r.Revision {
			return &llm.Error{Control: true, Code: "config_changed", Message: "configuration changed before request admission; retry with the same input", Status: 409}
		}
		var existing string
		e = tx.QueryRow(ctx, "SELECT key_id FROM "+m.table("gateway_requests")+" WHERE id=$1", r.ID).Scan(&existing)
		if e == nil {
			if existing != fresh.Metadata.KeyID {
				return llm.Failure("conflict", "request identity is already in use", 409)
			}
			return nil
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return e
		}
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); e != nil {
			return e
		}
		items, e := charges(fresh.Scopes, r.Model, now, true, 0, nil)
		if e != nil {
			return e
		}
		if e = m.charge(ctx, tx, items, ""); e != nil {
			return e
		}
		_, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_requests")+" (id,tenant_id,project_id,principal_id,key_id,route,model,config_revision,run_id,stream,deadline_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)", r.ID, fresh.Metadata.TenantID, fresh.Metadata.ProjectID, fresh.Metadata.PrincipalID, fresh.Metadata.KeyID, r.Route, r.Model, r.Revision, r.RunID, r.Stream, r.Deadline)
		return e
	})
}
func (m *Managed) EndRequest(parent context.Context, id string, r cp.RequestEnd) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	_, e := m.db.Exec(ctx, "UPDATE "+m.table("gateway_requests")+" SET status=$2,delivery=$3,http_status=$4,error_code=$5,ended_at=now() WHERE id=$1", id, r.Status, r.Delivery, r.HTTPStatus, r.ErrorCode)
	return managedErr(e)
}

type attemptHandle struct {
	store *Managed
	id    string
	spec  llm.AttemptSpec
}

func (m *Managed) lockAttempt(ctx context.Context, tx pgx.Tx, id string) error {
	_, e := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", m.schema+":attempt:"+id)
	return e
}

var attemptIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func (m *Managed) Prepare(parent context.Context, s llm.AttemptSpec) (llm.AttemptHandle, error) {
	if !attemptIDPattern.MatchString(s.ID) || s.InputBytes < 0 || s.InputBytes > 2<<20 || s.MaxOutputTokens < 0 || s.MaxOutputTokens > 1<<24 || s.Metadata.KeyID == "" || s.Metadata.RequestID == "" {
		return nil, llm.Invalid("invalid attempt contract")
	}
	if s.Purpose == "" {
		s.Purpose = "direct"
	}
	if s.Purpose != "direct" && s.Purpose != "decision" && s.Purpose != "work" && s.Purpose != "respond" && s.Purpose != "embedding" {
		return nil, llm.Invalid("invalid attempt purpose")
	}
	estimate := llm.TokenEstimate{Version: "utf8-bytes-plus-framing-v1", InputTokens: int64(s.InputBytes) + 64, OutputTokens: int64(s.MaxOutputTokens)}
	if m.estimator != nil {
		var err error
		estimate, err = m.estimator.EstimateTokens(parent, s)
		if err != nil {
			return nil, llm.Failure("estimation_failed", "token estimation failed; operation not dispatched", 503)
		}
	}
	if !cp.ValidID(estimate.Version) || estimate.InputTokens < 0 || estimate.InputTokens > 1<<40 || estimate.OutputTokens < int64(s.MaxOutputTokens) || estimate.OutputTokens > 1<<40 {
		return nil, llm.Invalid("invalid token estimate or estimator version")
	}
	tokens := estimate.InputTokens + estimate.OutputTokens
	price, e := cp.Cost(s.Deployment.Price, llm.Usage{Known: true, InputTokens: estimate.InputTokens, OutputTokens: estimate.OutputTokens})
	if e != nil {
		return nil, e
	}
	deadline := time.Now().Add(180 * time.Second)
	if d, ok := parent.Deadline(); ok {
		deadline = d
	}
	handle := &attemptHandle{m, s.ID, s}
	e = m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		if e := m.lockAttempt(ctx, tx, s.ID); e != nil {
			return e
		}
		var old []byte
		e := tx.QueryRow(ctx, "SELECT spec FROM "+m.table("gateway_attempts")+" WHERE id=$1", s.ID).Scan(&old)
		encoded, _ := json.Marshal(s)
		if e == nil {
			var prior llm.AttemptSpec
			if json.Unmarshal(old, &prior) != nil || prior.Metadata.RequestID != s.Metadata.RequestID || prior.Metadata.KeyID != s.Metadata.KeyID {
				return llm.Failure("conflict", "attempt identity is already in use", 409)
			}
			b, _ := json.Marshal(prior)
			if string(b) != string(encoded) {
				return llm.Failure("conflict", "attempt parameters changed", 409)
			}
			return nil
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return e
		}
		id, e := m.authorizeAttempt(ctx, tx, s)
		if e != nil {
			return e
		}
		var principal, key string
		var requestRevision int64
		if e = tx.QueryRow(ctx, "SELECT principal_id,key_id,config_revision FROM "+m.table("gateway_requests")+" WHERE id=$1 AND status='running' AND deadline_at>clock_timestamp()", s.Metadata.RequestID).Scan(&principal, &key, &requestRevision); e != nil {
			return e
		}
		if principal != id.Metadata.PrincipalID || key != id.Metadata.KeyID || requestRevision != s.Metadata.Revision {
			return llm.Failure("permission_denied", "attempt does not belong to this accepted request", 403)
		}
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); e != nil {
			return e
		}
		items, e := charges(id.Scopes, s.Model, now, false, tokens, price)
		// Convert the monotonic remaining duration to the database clock. Hosts
		// need not have identical wall clocks for dispatch and reaping to agree.
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return llm.Failure("deadline_exceeded", "attempt deadline expired", 504)
		}
		deadline = now.Add(remaining)
		if e != nil {
			return e
		}
		// The attempt row precedes its FK-bound reservations, but both commit together.
		if _, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_attempts")+" (id,request_id,principal_id,run_id,operation_id,model,deployment,provider,resource,phase,config_revision,state,spec,estimated_tokens,reserved_cost_micros,deadline_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'prepared',$12,$13,$14,$15)", s.ID, s.Metadata.RequestID, s.Metadata.PrincipalID, s.Metadata.RunID, s.Metadata.OperationID, s.Model, s.Deployment.ID, s.Deployment.Provider, s.Deployment.Resource, s.Purpose, s.Metadata.Revision, encoded, tokens, price, deadline); e != nil {
			return e
		}
		if e = m.charge(ctx, tx, items, s.ID); e != nil {
			return e
		}
		return m.ledger(ctx, tx, s.ID, "prepared", map[string]any{"estimated_tokens": tokens, "reserved_cost_micros": price, "estimator": estimate.Version, "estimated_input_tokens": estimate.InputTokens, "estimated_output_tokens": estimate.OutputTokens})
	})
	if e != nil {
		if llm.AsError(e).Code == "storage_unavailable" {
			c, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			if old, re := m.Attempt(c, s.ID); re == nil && old.State == "prepared" {
				a, _ := json.Marshal(old.Spec)
				b, _ := json.Marshal(s)
				if string(a) == string(b) {
					return handle, nil
				}
			}
		}
		return nil, e
	}
	return handle, nil
}
func (m *Managed) ledger(ctx context.Context, tx pgx.Tx, id, kind string, data any) error {
	b, e := json.Marshal(data)
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_ledger")+" (attempt_id,event_key,kind,data) VALUES($1,$2,$3,$4) ON CONFLICT(event_key) DO NOTHING", id, id+":"+kind, kind, b)
	return e
}
func (h *attemptHandle) Dispatch(parent context.Context) error {
	return h.store.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		m := h.store
		if e := m.lockAttempt(ctx, tx, h.id); e != nil {
			return e
		}
		if _, e := m.authorizeAttempt(ctx, tx, h.spec); e != nil {
			return e
		}
		tag, e := tx.Exec(ctx, "UPDATE "+m.table("gateway_attempts")+" SET state='dispatched',version=version+1,updated_at=now() WHERE id=$1 AND state='prepared' AND deadline_at>clock_timestamp() AND EXISTS (SELECT 1 FROM "+m.table("gateway_requests")+" r WHERE r.id=request_id AND r.status='running' AND r.deadline_at>clock_timestamp())", h.id)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return llm.Failure("conflict", "attempt was fenced, expired or already dispatched", 409)
		}
		return m.ledger(ctx, tx, h.id, "dispatch_intent", map[string]bool{"potentially_dispatched": true})
	})
}
func (h *attemptHandle) Abort(parent context.Context, cause error) error {
	e := h.store.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		m := h.store
		if e := m.lockAttempt(ctx, tx, h.id); e != nil {
			return e
		}
		a, e := m.attempt(ctx, tx, h.id, true)
		if e != nil {
			return e
		}
		if a.State == "aborted" {
			return nil
		}
		if a.State != "prepared" {
			return llm.Failure("conflict", "possibly dispatched reservation cannot be released", 409)
		}
		if e = m.settle(ctx, tx, a, llm.Usage{Known: true}, nil, true); e != nil {
			return e
		}
		code := "not_dispatched"
		if cause != nil {
			code = llm.AsError(cause).Code
		}
		if _, e = tx.Exec(ctx, "UPDATE "+m.table("gateway_attempts")+" SET state='aborted',version=version+1,error_code=$2,updated_at=now() WHERE id=$1", h.id, code); e != nil {
			return e
		}
		return m.ledger(ctx, tx, h.id, "aborted", map[string]string{"error_code": code})
	})
	if e != nil && llm.AsError(e).Code == "storage_unavailable" {
		if a, re := h.store.Attempt(context.WithoutCancel(parent), h.id); re == nil && a.State == "aborted" {
			return nil
		}
	}
	return e
}
func (h *attemptHandle) Finalize(parent context.Context, r llm.AttemptResult) error {
	if !r.Dispatched || r.Usage.InputTokens < 0 || r.Usage.OutputTokens < 0 || r.Usage.InputTokens > 1<<40 || r.Usage.OutputTokens > 1<<40 {
		return llm.Invalid("invalid attempt settlement")
	}
	m := h.store
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		if e := m.lockAttempt(ctx, tx, h.id); e != nil {
			return e
		}
		a, e := m.attempt(ctx, tx, h.id, true)
		if e != nil {
			return e
		}
		if a.State == "settled" {
			if a.Result != nil && sameUsage(a.Result.Usage, r.Usage) {
				return nil
			}
			return llm.Failure("conflict", "attempt already reconciled; late usage requires an audited correction", 409)
		}
		if a.State != "dispatched" && a.State != "unknown" {
			return llm.Failure("conflict", "attempt is not dispatch-authorized", 409)
		}
		if a.State == "unknown" && a.Result != nil && sameUsage(a.Result.Usage, r.Usage) && a.Result.ErrorCode == r.ErrorCode {
			return nil
		}
		return m.finalize(ctx, tx, a, r, "settlement")
	})
	if e != nil && llm.AsError(e).Code == "storage_unavailable" {
		c, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if a, re := m.Attempt(c, h.id); re == nil && (a.State == "settled" || a.State == "unknown") && a.Result != nil && sameUsage(a.Result.Usage, r.Usage) {
			return nil
		}
	}
	return e
}
func sameUsage(a, b llm.Usage) bool {
	return a.Known == b.Known && a.InputTokens == b.InputTokens && a.OutputTokens == b.OutputTokens
}
func (m *Managed) finalize(ctx context.Context, tx pgx.Tx, a cp.AttemptRecord, r llm.AttemptResult, event string) error {
	cost, e := cp.Cost(a.Spec.Deployment.Price, r.Usage)
	if e != nil {
		return e
	}
	if e = m.settle(ctx, tx, a, r.Usage, cost, false); e != nil {
		return e
	}
	state := "settled"
	if !r.Usage.Known {
		state = "unknown"
	}
	b, _ := json.Marshal(r)
	if _, e = tx.Exec(ctx, "UPDATE "+m.table("gateway_attempts")+" SET state=$2,version=version+1,result=$3,usage_known=$4,input_tokens=$5,output_tokens=$6,cost_micros=$7,error_code=$8,duration_ns=$9,first_token_ns=$10,updated_at=now() WHERE id=$1", a.ID, state, b, r.Usage.Known, r.Usage.InputTokens, r.Usage.OutputTokens, cost, r.ErrorCode, r.Duration.Nanoseconds(), r.FirstToken.Nanoseconds()); e != nil {
		return e
	}
	return m.ledger(ctx, tx, a.ID, event, map[string]any{"usage": r.Usage, "cost_micros": cost, "state": state, "error_code": r.ErrorCode})
}
func (m *Managed) settle(ctx context.Context, tx pgx.Tx, a cp.AttemptRecord, usage llm.Usage, cost *int64, abort bool) error {
	type reservation struct {
		kind, id, metric, state string
		window                  time.Time
		amount                  int64
		actual                  *int64
	}
	rows, e := tx.Query(ctx, "SELECT scope_type,scope_id,metric,window_start,amount,actual,state FROM "+m.table("gateway_reservations")+" WHERE attempt_id=$1 ORDER BY scope_type,scope_id,metric,window_start FOR UPDATE", a.ID)
	if e != nil {
		return e
	}
	var items []reservation
	for rows.Next() {
		var v reservation
		if e = rows.Scan(&v.kind, &v.id, &v.metric, &v.window, &v.amount, &v.actual, &v.state); e != nil {
			rows.Close()
			return e
		}
		items = append(items, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, v := range items {
		known := usage.Known || v.metric == "attempts" || abort
		actual := int64(0)
		if !abort {
			switch v.metric {
			case "attempts":
				actual = 1
			case "tokens":
				actual = usage.InputTokens + usage.OutputTokens
			case "cost":
				if cost != nil {
					actual = *cost
				}
			}
		}
		if !known {
			if _, e = tx.Exec(ctx, "UPDATE "+m.table("gateway_reservations")+" SET state='unknown' WHERE attempt_id=$1 AND scope_type=$2 AND scope_id=$3 AND metric=$4 AND state='reserved'", a.ID, v.kind, v.id, v.metric); e != nil {
				return e
			}
			continue
		}
		if v.state == "released" {
			if abort {
				continue
			}
			return llm.Failure("conflict", "reservation was already released", 409)
		}
		released := v.amount
		oldActual := int64(0)
		if v.state == "settled" {
			released = 0
			if v.actual != nil {
				oldActual = *v.actual
			}
		}
		_, e = tx.Exec(ctx, "UPDATE "+m.table("gateway_accounts")+" SET reserved=reserved-$5,used=used-$6+$7 WHERE scope_type=$1 AND scope_id=$2 AND metric=$3 AND window_start=$4", v.kind, v.id, v.metric, v.window, released, oldActual, actual)
		if e != nil {
			return e
		}
		state := "settled"
		if abort {
			state = "released"
		}
		if _, e = tx.Exec(ctx, "UPDATE "+m.table("gateway_reservations")+" SET state=$5,actual=$6 WHERE attempt_id=$1 AND scope_type=$2 AND scope_id=$3 AND metric=$4", a.ID, v.kind, v.id, v.metric, state, actual); e != nil {
			return e
		}
	}
	return nil
}

const attemptColumns = "id,request_id,principal_id,run_id,model,deployment,provider,resource,phase,config_revision,state,version,spec,result,estimated_tokens,reserved_cost_micros,cost_micros,usage_known,input_tokens,output_tokens,error_code,duration_ns,first_token_ns,deadline_at,started_at,updated_at"

func scanAttempt(row interface{ Scan(...any) error }) (cp.AttemptRecord, error) {
	var a cp.AttemptRecord
	var spec, result []byte
	e := row.Scan(&a.ID, &a.RequestID, &a.PrincipalID, &a.RunID, &a.Model, &a.Deployment, &a.Provider, &a.Resource, &a.Phase, &a.ConfigRevision, &a.State, &a.Version, &spec, &result, &a.EstimatedTokens, &a.ReservedCostMicros, &a.CostMicros, &a.UsageKnown, &a.InputTokens, &a.OutputTokens, &a.ErrorCode, &a.DurationNS, &a.FirstTokenNS, &a.DeadlineAt, &a.StartedAt, &a.UpdatedAt)
	if e != nil {
		return a, e
	}
	if e = json.Unmarshal(spec, &a.Spec); e != nil {
		return a, e
	}
	if len(result) > 0 {
		a.Result = new(llm.AttemptResult)
		e = json.Unmarshal(result, a.Result)
	}
	return a, e
}
func (m *Managed) Attempt(parent context.Context, id string) (cp.AttemptRecord, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	return m.attempt(ctx, m.db, id, false)
}
func (m *Managed) attempt(ctx context.Context, q rowQuery, id string, lock bool) (cp.AttemptRecord, error) {
	query := "SELECT " + attemptColumns + " FROM " + m.table("gateway_attempts") + " WHERE id=$1"
	if lock {
		query += " FOR UPDATE"
	}
	a, e := scanAttempt(q.QueryRow(ctx, query, id))
	if errors.Is(e, pgx.ErrNoRows) {
		return a, llm.Failure("not_found", "attempt not found", 404)
	}
	return a, managedErr(e)
}
func (m *Managed) Reconcile(parent context.Context, id string, version int64, usage llm.Usage, reason, actor string) (cp.AttemptRecord, error) {
	if !usage.Known || len(reason) < 5 || len(reason) > 2000 {
		return cp.AttemptRecord{}, llm.Invalid("verified usage and an evidence-based reason are required")
	}
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		if e := m.lockAttempt(ctx, tx, id); e != nil {
			return e
		}
		a, e := m.attempt(ctx, tx, id, true)
		if e != nil {
			return e
		}
		if a.Version != version || (a.State != "unknown" && a.State != "settled") {
			return llm.Failure("conflict", "attempt changed or is still running", 409)
		}
		if usage.InputTokens < 0 || usage.OutputTokens < 0 || usage.InputTokens > 1<<40 || usage.OutputTokens > 1<<40 {
			return llm.Invalid("usage counters outside supported bounds")
		}
		r := llm.AttemptResult{Usage: usage, Dispatched: true, ErrorCode: a.ErrorCode}
		if a.Result != nil {
			r = *a.Result
			r.Usage = usage
		}
		if e = m.finalize(ctx, tx, a, r, fmt.Sprintf("reconciliation:%d", version)); e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, "attempts.reconcile", id, map[string]any{"previous_version": version, "reason": reason, "usage": usage})
	})
	if e != nil {
		return cp.AttemptRecord{}, e
	}
	return m.Attempt(parent, id)
}
