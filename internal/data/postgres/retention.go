package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kkang3290/route-mind/pkg/llm"
)

// Retention applies only to terminal, fully reconciled metadata. Enforcement
// accounts and unresolved reservations are never expired by this policy.
type Retention struct{ DetailDays, AuditDays int }

func (m *Managed) RetainMetadata(parent context.Context, p Retention, limit int) error {
	if p.DetailDays < 1 || p.DetailDays > 3650 || p.AuditDays < 1 || p.AuditDays > 3650 || limit < 1 || limit > 2048 {
		return llm.Invalid("invalid metadata retention policy or batch")
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	return m.tx(ctx, func(c context.Context, tx pgx.Tx) error {
		// One batch per schema, even when several replicas tick at the same time.
		var locked bool
		if e := tx.QueryRow(c, "SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))", m.table("gateway_usage_daily")+":retention").Scan(&locked); e != nil {
			return e
		}
		if !locked {
			return nil
		}
		cutoff := time.Now().UTC().AddDate(0, 0, -p.DetailDays).Truncate(24 * time.Hour)
		// The first snapshot only finds candidates. Reconciliation, delayed
		// completion and backfill can commit while candidates are being found.
		eligible := `r.status<>'running' AND r.ended_at<$1 AND r.started_at<$1
 AND NOT EXISTS(SELECT FROM ` + m.table("gateway_outbox") + ` o WHERE o.entity='request' AND o.entity_id=r.id)
 AND NOT EXISTS(SELECT FROM ` + m.table("gateway_attempts") + ` a WHERE a.request_id=r.id AND
 (a.state NOT IN ('settled','aborted') OR a.updated_at>=$1 OR a.started_at>=$1
 OR EXISTS(SELECT FROM ` + m.table("gateway_outbox") + ` o WHERE o.entity='attempt' AND o.entity_id=a.id)
 OR EXISTS(SELECT FROM ` + m.table("gateway_reservations") + ` v WHERE v.attempt_id=a.id AND v.state IN ('reserved','unknown'))))`
		selectIDs := func(suffix string, param any) ([]string, error) {
			rows, err := tx.Query(c, "SELECT r.id FROM "+m.table("gateway_requests")+" r WHERE "+eligible+suffix, cutoff, param)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, pgx.RowTo[string])
		}
		ids, e := selectIDs(" ORDER BY r.ended_at,r.id LIMIT $2 FOR UPDATE OF r SKIP LOCKED", limit)
		if e != nil {
			return e
		}
		if len(ids) > 0 {
			if _, e = tx.Exec(c, "SELECT id FROM "+m.table("gateway_attempts")+" WHERE request_id=ANY($1) ORDER BY id FOR UPDATE", ids); e != nil {
				return e
			}
			// READ COMMITTED takes a fresh snapshot after both lock sets.
			ids, e = selectIDs(" AND r.id=ANY($2::text[])", ids)
			if e != nil {
				return e
			}
		}
		if len(ids) > 0 {
			_, e = tx.Exec(c, "INSERT INTO "+m.table("gateway_usage_daily")+" AS d(day,project_id,model,attempts,input_tokens,output_tokens,cost_micros,unknown_count,unpriced_count) SELECT (a.started_at AT TIME ZONE 'UTC')::date,r.project_id,a.model,count(*),sum(a.input_tokens),sum(a.output_tokens),COALESCE(sum(a.cost_micros),0),0,count(*) FILTER(WHERE a.cost_micros IS NULL) FROM "+m.table("gateway_attempts")+" a JOIN "+m.table("gateway_requests")+" r ON r.id=a.request_id WHERE r.id=ANY($1::text[]) AND a.state='settled' GROUP BY 1,2,3 ON CONFLICT(day,project_id,model) DO UPDATE SET attempts=d.attempts+excluded.attempts,input_tokens=d.input_tokens+excluded.input_tokens,output_tokens=d.output_tokens+excluded.output_tokens,cost_micros=d.cost_micros+excluded.cost_micros,unpriced_count=d.unpriced_count+excluded.unpriced_count", ids)
			if e != nil {
				return e
			}
			for _, table := range []string{"gateway_ledger", "gateway_reservations", "gateway_holds"} {
				if _, e = tx.Exec(c, "DELETE FROM "+m.table(table)+" WHERE attempt_id IN (SELECT id FROM "+m.table("gateway_attempts")+" WHERE request_id=ANY($1::text[]))", ids); e != nil {
					return e
				}
			}
			if _, e = tx.Exec(c, "DELETE FROM "+m.table("gateway_attempts")+" WHERE request_id=ANY($1::text[])", ids); e != nil {
				return e
			}
			if _, e = tx.Exec(c, "DELETE FROM "+m.table("gateway_requests")+" WHERE id=ANY($1::text[])", ids); e != nil {
				return e
			}
		}
		// Bounded housekeeping; no cascading delete reaches accounting evidence.
		auditCutoff := time.Now().UTC().AddDate(0, 0, -p.AuditDays)
		for _, statement := range []struct {
			sql string
			arg any
		}{
			{`DELETE FROM ` + m.table("gateway_accounts") + ` WHERE ctid IN (
 SELECT a.ctid FROM ` + m.table("gateway_accounts") + ` a
 WHERE metric<>'cost' AND reserved=0 AND window_start<$1
 AND NOT EXISTS (SELECT FROM ` + m.table("gateway_reservations") + ` r
 WHERE (r.scope_type,r.scope_id,r.metric,r.window_start,r.bucket)=(a.scope_type,a.scope_id,a.metric,a.window_start,a.bucket))
 ORDER BY window_start LIMIT $2 FOR UPDATE SKIP LOCKED)`, time.Now().UTC().Add(-24 * time.Hour)},
			{"DELETE FROM " + m.table("gateway_usage_daily") + " WHERE (day,project_id,model) IN (SELECT day,project_id,model FROM " + m.table("gateway_usage_daily") + " WHERE day<$1 ORDER BY day LIMIT $2)", time.Now().UTC().AddDate(-2, 0, 0)},
			{"DELETE FROM " + m.table("gateway_exports") + " WHERE id IN (SELECT id FROM " + m.table("gateway_exports") + " WHERE created_at<$1 ORDER BY created_at LIMIT $2 FOR UPDATE SKIP LOCKED)", time.Now().UTC().Add(-24 * time.Hour)},
			{"DELETE FROM " + m.table("gateway_invitations") + " WHERE digest IN (SELECT digest FROM " + m.table("gateway_invitations") + " WHERE expires_at<$1 ORDER BY expires_at LIMIT $2)", time.Now().UTC()},
			{"DELETE FROM " + m.table("gateway_audit") + " WHERE id IN (SELECT id FROM " + m.table("gateway_audit") + " WHERE created_at<$1 ORDER BY created_at LIMIT $2)", auditCutoff},
			{"DELETE FROM " + m.table("gateway_sessions") + " WHERE digest IN (SELECT digest FROM " + m.table("gateway_sessions") + " WHERE expires_at<$1 OR idle_until<$1 OR revoked ORDER BY expires_at LIMIT $2)", time.Now().UTC()},
			{"DELETE FROM " + m.table("gateway_login_attempts") + " WHERE (scope,window_start) IN (SELECT scope,window_start FROM " + m.table("gateway_login_attempts") + " WHERE window_start<$1 ORDER BY window_start LIMIT $2)", time.Now().UTC().Add(-24 * time.Hour)},
			{"DELETE FROM " + m.table("gateway_instances") + " WHERE id IN (SELECT id FROM " + m.table("gateway_instances") + " WHERE heartbeat_at<$1 ORDER BY heartbeat_at LIMIT $2)", time.Now().UTC().Add(-7 * 24 * time.Hour)},
		} {
			if _, e = tx.Exec(c, statement.sql, statement.arg, limit); e != nil {
				return e
			}
		}
		return nil
	})
}
