package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func policyTable(scope string) (string, bool) {
	if scope == "groups" {
		return "gateway_groups", true
	}
	if scope == "keys" {
		return "gateway_keys", true
	}
	table, _, ok := entityTable(scope)
	return table, ok
}
func (m *Managed) Policy(parent context.Context, scope, id string) (cp.PolicyRecord, error) {
	out := cp.PolicyRecord{Scope: scope, ID: id}
	table, ok := policyTable(scope)
	if !ok || !cp.ValidID(id) {
		return out, llm.Invalid("invalid policy identity")
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	tx, e := m.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, managedErr(e)
	}
	defer tx.Rollback(ctx)
	var data []byte
	e = tx.QueryRow(ctx, "SELECT revision,policy FROM "+m.table(table)+" WHERE id=$1", id).Scan(&out.Revision, &data)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, llm.Failure("not_found", "policy owner not found", 404)
	}
	if e != nil {
		return out, managedErr(e)
	}
	if e = json.Unmarshal(data, &out.Policy); e != nil {
		return out, managedErr(e)
	}
	rows, e := tx.Query(ctx, `WITH windows AS (
  SELECT metric,CASE WHEN metric='cost' THEN date_trunc('month',current_timestamp AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' ELSE date_trunc('minute',current_timestamp AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' END AS start
  FROM (VALUES ('requests'),('attempts'),('tokens'),('cost')) AS metrics(metric)
 ) SELECT w.metric,w.start,
  coalesce(sum(a.used) FILTER(WHERE a.window_start=w.start),0)::bigint,
  coalesce(sum(a.reserved) FILTER(WHERE a.window_start=w.start),0)::bigint,
  coalesce(sum(a.reserved) FILTER(WHERE w.metric='cost' AND a.window_start<>w.start),0)::bigint
 FROM windows w LEFT JOIN (
 SELECT scope_type,scope_id,metric,window_start,used,reserved FROM `+m.table("gateway_accounts")+`
 UNION ALL
 SELECT scope_type,scope_id,metric,window_start,used,reserved FROM `+m.table("gateway_minute_accounts")+`
 ) a ON a.metric=w.metric AND a.scope_type=$1 AND a.scope_id=$2 AND (a.window_start=w.start OR (a.metric='cost' AND a.reserved>0))
 GROUP BY w.metric,w.start ORDER BY w.metric`, strings.TrimSuffix(scope, "s"), id)
	if e != nil {
		return out, managedErr(e)
	}
	defer rows.Close()
	for rows.Next() {
		var account cp.PolicyAccount
		if e = rows.Scan(&account.Metric, &account.WindowStart, &account.Used, &account.Reserved, &account.CarriedReserved); e != nil {
			return out, managedErr(e)
		}
		out.Accounts = append(out.Accounts, account)
	}
	if e = rows.Err(); e != nil {
		return out, managedErr(e)
	}
	return out, managedErr(tx.Commit(ctx))
}

// Updating a limit never resets its independently stored used/reserved accounts.
func (m *Managed) UpdatePolicy(parent context.Context, scope, id string, revision int64, policy cp.Policy, actor string) (cp.PolicyRecord, error) {
	out := cp.PolicyRecord{Scope: scope, ID: id, Policy: policy}
	table, ok := policyTable(scope)
	if !ok || !cp.ValidID(id) || revision <= 0 {
		return out, llm.Invalid("valid policy owner and expected revision are required")
	}
	if e := policy.Validate(); e != nil {
		return out, e
	}
	data, e := json.Marshal(policy)
	if e != nil {
		return out, e
	}
	e = m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		e := tx.QueryRow(ctx, "UPDATE "+m.table(table)+" SET policy=$3,revision=revision+1 WHERE id=$1 AND revision=$2 RETURNING revision", id, revision, data).Scan(&out.Revision)
		if errors.Is(e, pgx.ErrNoRows) {
			return llm.Failure("conflict", "policy owner not found or revision changed", 409)
		}
		if e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, "policies.update", scope+"/"+id, map[string]any{"revision": out.Revision, "policy": policy})
	})
	return out, e
}
