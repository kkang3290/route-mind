package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
	"go.opentelemetry.io/otel"
)

func (m *Managed) StartRequest(parent context.Context, id cp.Identity, r cp.RequestStart) error {
	parent, span := otel.Tracer("route-mind").Start(parent, "accounting.StartRequest")
	defer span.End()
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
		var existing *string
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT desired_revision,resource_epoch,draining,clock_timestamp(),(SELECT key_id FROM "+m.table("gateway_requests")+" WHERE id=$1 AND started_at=(SELECT started_at FROM "+m.table("gateway_request_ids")+" WHERE id=$1)) FROM "+m.table("gateway_state")+" WHERE id=1 FOR SHARE", r.ID).Scan(&revision, &epoch, &draining, &now, &existing); e != nil {
			return e
		}
		if draining || epoch != m.epoch {
			return &llm.Error{Control: true, Code: "not_ready", Message: "gateway resource policy is draining or incompatible", Status: 503}
		}
		if revision != r.Revision {
			return &llm.Error{Control: true, Code: "config_changed", Message: "configuration changed before request admission; retry with the same input", Status: 409}
		}
		if existing != nil {
			if *existing != fresh.Metadata.KeyID {
				return llm.Failure("conflict", "request identity is already in use", 409)
			}
			return nil
		}
		if e = m.chargeRequest(ctx, tx, fresh.Scopes, r, now); e != nil {
			return e
		}
		_, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_requests")+" (id,tenant_id,project_id,principal_id,key_id,route,model,config_revision,run_id,stream,deadline_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)", r.ID, fresh.Metadata.TenantID, fresh.Metadata.ProjectID, fresh.Metadata.PrincipalID, fresh.Metadata.KeyID, r.Route, r.Model, r.Revision, r.RunID, r.Stream, r.Deadline)
		return e
	})
}
func (m *Managed) EndRequest(parent context.Context, id string, r cp.RequestEnd) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	_, e := m.db.Exec(ctx, `UPDATE `+m.table("gateway_requests")+`
 SET status=$2,delivery=$3,http_status=$4,error_code=$5,ended_at=now(),
     fact_revision=fact_revision+CASE WHEN status<>$2 THEN 1 ELSE 0 END
 WHERE id=$1 AND started_at=(SELECT started_at FROM `+m.table("gateway_request_ids")+` WHERE id=$1) AND (status IN ('running','unknown') OR
   ($2='failed' AND $3='failed' AND status IN ('completed','cancelled','failed') AND delivery<>'failed'))`, id, r.Status, r.Delivery, r.HTTPStatus, r.ErrorCode)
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
	parent, span := otel.Tracer("route-mind").Start(parent, "accounting.Prepare")
	defer span.End()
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
		e := tx.QueryRow(ctx, "SELECT spec FROM "+m.table("gateway_attempts")+" WHERE id=$1 AND started_at=(SELECT started_at FROM "+m.table("gateway_attempt_ids")+" WHERE id=$1)", s.ID).Scan(&old)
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
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT principal_id,key_id,config_revision,clock_timestamp() FROM "+m.table("gateway_requests")+" WHERE id=$1 AND started_at=(SELECT started_at FROM "+m.table("gateway_request_ids")+" WHERE id=$1) AND status='running' AND deadline_at>clock_timestamp() FOR SHARE", s.Metadata.RequestID).Scan(&principal, &key, &requestRevision, &now); e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				return llm.Failure("conflict", "request is no longer running or expired", 409)
			}
			return e
		}
		if principal != id.Metadata.PrincipalID || key != id.Metadata.KeyID || requestRevision != s.Metadata.Revision {
			return llm.Failure("permission_denied", "attempt does not belong to this accepted request", 403)
		}
		// Convert the monotonic remaining duration to the database clock. Hosts
		// need not have identical wall clocks for dispatch and reaping to agree.
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return llm.Failure("deadline_exceeded", "attempt deadline expired", 504)
		}
		deadline = now.Add(remaining)
		// The attempt row precedes its FK-bound reservations, but both commit together.
		if _, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_attempts")+" (id,request_id,principal_id,run_id,operation_id,model,deployment,provider,resource,phase,config_revision,state,spec,estimated_tokens,reserved_cost_micros,deadline_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'prepared',$12,$13,$14,$15)", s.ID, s.Metadata.RequestID, s.Metadata.PrincipalID, s.Metadata.RunID, s.Metadata.OperationID, s.Model, s.Deployment.ID, s.Deployment.Provider, s.Deployment.Resource, s.Purpose, s.Metadata.Revision, encoded, tokens, price, deadline); e != nil {
			return e
		}
		if e = m.reserveAttempt(ctx, tx, id.Scopes, s.ID, s.Model, now, tokens, price); e != nil {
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
	parent, span := otel.Tracer("route-mind").Start(parent, "accounting.Dispatch")
	defer span.End()
	return h.store.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		m := h.store
		if e := m.lockAttempt(ctx, tx, h.id); e != nil {
			return e
		}
		if _, e := m.authorizeAttempt(ctx, tx, h.spec); e != nil {
			return e
		}
		tag, e := tx.Exec(ctx, "UPDATE "+m.table("gateway_attempts")+" SET state='dispatched',version=version+1,updated_at=now() WHERE id=$1 AND started_at=(SELECT started_at FROM "+m.table("gateway_attempt_ids")+" WHERE id=$1) AND state='prepared' AND deadline_at>clock_timestamp() AND EXISTS (SELECT 1 FROM "+m.table("gateway_requests")+" r WHERE r.id=request_id AND r.started_at=(SELECT started_at FROM "+m.table("gateway_request_ids")+" WHERE id=request_id) AND r.status='running' AND r.deadline_at>clock_timestamp())", h.id)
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
		if _, e = tx.Exec(ctx, "UPDATE "+m.table("gateway_attempts")+" SET state='aborted',version=version+1,error_code=$2,updated_at=now() WHERE id=$1 AND started_at=$3", h.id, code, a.StartedAt); e != nil {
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
	parent, span := otel.Tracer("route-mind").Start(parent, "accounting.Finalize")
	defer span.End()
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
		event := "settlement"
		if !r.Usage.Known {
			event = "settlement_unknown"
		}
		return m.finalize(ctx, tx, a, r, event)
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
	if _, e = tx.Exec(ctx, "UPDATE "+m.table("gateway_attempts")+" SET state=$2,version=version+1,result=$3,usage_known=$4,input_tokens=$5,output_tokens=$6,cost_micros=$7,error_code=$8,duration_ns=$9,first_token_ns=$10,updated_at=now() WHERE id=$1 AND started_at=$11", a.ID, state, b, r.Usage.Known, r.Usage.InputTokens, r.Usage.OutputTokens, cost, r.ErrorCode, r.Duration.Nanoseconds(), r.FirstToken.Nanoseconds(), a.StartedAt); e != nil {
		return e
	}
	return m.ledger(ctx, tx, a.ID, event, map[string]any{"usage": r.Usage, "cost_micros": cost, "state": state, "error_code": r.ErrorCode})
}
func (m *Managed) settleLegacy(ctx context.Context, tx pgx.Tx, a cp.AttemptRecord, usage llm.Usage, cost *int64, abort bool) error {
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
	if len(items) == 0 {
		return errors.New("missing legacy reservation")
	}
	// Legacy attempts predate escrow. Recompute on the next admission
	// before applying a potentially larger verified cost.
	for _, v := range items {
		if v.metric == "cost" && sharedScope(v.kind) && usage.Known && !abort {
			if _, err := tx.Exec(ctx, "SELECT "+m.table("gateway_credit")+"($1,$2,$3,1::smallint,0,0)", v.kind, v.id, v.window); err != nil {
				return err
			}
		}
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
		_, e = tx.Exec(ctx, "UPDATE "+m.table("gateway_accounts")+" SET reserved=reserved-$5,used=used-$6+$7 WHERE scope_type=$1 AND scope_id=$2 AND metric=$3 AND window_start=$4 AND bucket=0", v.kind, v.id, v.metric, v.window, released, oldActual, actual)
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
	query := "SELECT " + attemptColumns + " FROM " + m.table("gateway_attempts") + " WHERE id=$1 AND started_at=(SELECT started_at FROM " + m.table("gateway_attempt_ids") + " WHERE id=$1)"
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
	parent, span := otel.Tracer("route-mind").Start(parent, "accounting.Reconcile")
	defer span.End()
	if !usage.Known || len(reason) < 5 || len(reason) > 2000 {
		return cp.AttemptRecord{}, llm.Invalid("verified usage and an evidence-based reason are required")
	}
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		if e := m.lockAttempt(ctx, tx, id); e != nil {
			return e
		}
		// Both writers acquire the parent before the attempt. A correction
		// cannot wait for a deleting transaction and then claim success.
		var request string
		err := tx.QueryRow(ctx, `SELECT r.id FROM `+m.table("gateway_requests")+` r
 JOIN `+m.table("gateway_attempts")+` a ON a.request_id=r.id
 WHERE a.id=$1 AND a.started_at=(SELECT started_at FROM `+m.table("gateway_attempt_ids")+` WHERE id=$1)
   AND r.started_at=(SELECT started_at FROM `+m.table("gateway_request_ids")+` WHERE id=a.request_id)
 FOR SHARE OF r NOWAIT`, id).Scan(&request)
		var pgErr *pgconn.PgError
		if errors.Is(err, pgx.ErrNoRows) || (errors.As(err, &pgErr) && pgErr.Code == "55P03") {
			return llm.Failure("conflict", "request archived or being updated", 409)
		}
		if err != nil {
			return err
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
