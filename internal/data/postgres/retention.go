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
	cutoff := time.Now().UTC().AddDate(0, 0, -p.DetailDays).Truncate(24 * time.Hour)
	// Transaction 1: request/attempt rollup and detail pruning under a single-schema advisory lock.
	if err := m.tx(parent, func(c context.Context, tx pgx.Tx) error {
		var locked bool
		if e := tx.QueryRow(c, "SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))", m.table("gateway_usage_daily")+":retention").Scan(&locked); e != nil {
			return e
		}
		if !locked {
			return nil
		}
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
			if _, e = tx.Exec(c, "SELECT id FROM "+m.table("gateway_attempts")+" WHERE request_id=ANY($1) AND started_at<$2 ORDER BY id FOR UPDATE", ids, cutoff); e != nil {
				return e
			}
			// READ COMMITTED takes a fresh snapshot after both lock sets.
			ids, e = selectIDs(" AND r.id=ANY($2::text[])", ids)
			if e != nil {
				return e
			}
		}
		if len(ids) == 0 {
			return nil
		}
		_, e = tx.Exec(c, "INSERT INTO "+m.table("gateway_usage_daily")+" AS d(day,project_id,model,attempts,input_tokens,output_tokens,cost_micros,unknown_count,unpriced_count) SELECT (a.started_at AT TIME ZONE 'UTC')::date,r.project_id,a.model,count(*),sum(a.input_tokens),sum(a.output_tokens),COALESCE(sum(a.cost_micros),0),0,count(*) FILTER(WHERE a.cost_micros IS NULL) FROM "+m.table("gateway_attempts")+" a JOIN "+m.table("gateway_requests")+" r ON r.id=a.request_id AND r.started_at<$2 WHERE r.id=ANY($1::text[]) AND a.started_at<$2 AND a.state='settled' GROUP BY 1,2,3 ON CONFLICT(day,project_id,model) DO UPDATE SET attempts=d.attempts+excluded.attempts,input_tokens=d.input_tokens+excluded.input_tokens,output_tokens=d.output_tokens+excluded.output_tokens,cost_micros=d.cost_micros+excluded.cost_micros,unpriced_count=d.unpriced_count+excluded.unpriced_count", ids, cutoff)
		if e != nil {
			return e
		}
		aRows, e := tx.Query(c, "SELECT id FROM "+m.table("gateway_attempts")+" WHERE request_id=ANY($1::text[]) AND started_at<$2", ids, cutoff)
		if e != nil {
			return e
		}
		attemptIDs, e := pgx.CollectRows(aRows, pgx.RowTo[string])
		if e != nil {
			return e
		}
		if len(attemptIDs) > 0 {
			for _, table := range []string{"gateway_ledger", "gateway_reservations", "gateway_holds"} {
				if _, e = tx.Exec(c, "DELETE FROM "+m.table(table)+" WHERE attempt_id=ANY($1::text[])", attemptIDs); e != nil {
					return e
				}
			}
		}
		if _, e = tx.Exec(c, "DELETE FROM "+m.table("gateway_attempts")+" WHERE request_id=ANY($1::text[]) AND started_at<$2", ids, cutoff); e != nil {
			return e
		}
		_, e = tx.Exec(c, "DELETE FROM "+m.table("gateway_requests")+" WHERE id=ANY($1::text[]) AND started_at<$2", ids, cutoff)
		return e
	}); err != nil {
		return err
	}
	// Independent bounded housekeeping transactions so one slow table never rolls back the rest.
	now := time.Now().UTC()
	auditCutoff := now.AddDate(0, 0, -p.AuditDays)
	for _, statement := range []struct {
		name string
		sql  string
		arg  any
	}{
		{"accounts", `DELETE FROM ` + m.table("gateway_accounts") + ` WHERE ctid IN (
 SELECT a.ctid FROM ` + m.table("gateway_accounts") + ` a
 WHERE metric<>'cost' AND reserved=0 AND window_start<$1
 AND NOT EXISTS (SELECT FROM ` + m.table("gateway_reservations") + ` r
 WHERE (r.scope_type,r.scope_id,r.metric,r.window_start,r.bucket)=(a.scope_type,a.scope_id,a.metric,a.window_start,a.bucket))
 ORDER BY window_start LIMIT $2 FOR UPDATE SKIP LOCKED)`, now.Add(-24 * time.Hour)},
		{"minute_accounts", `DELETE FROM ` + m.table("gateway_minute_accounts") + ` WHERE ctid IN (
 SELECT ctid FROM ` + m.table("gateway_minute_accounts") + ` WHERE window_start<$1 ORDER BY window_start LIMIT $2 FOR UPDATE SKIP LOCKED)`, now.Add(-24 * time.Hour)},
		{"usage_daily", "DELETE FROM " + m.table("gateway_usage_daily") + " WHERE (day,project_id,model) IN (SELECT day,project_id,model FROM " + m.table("gateway_usage_daily") + " WHERE day<$1 ORDER BY day LIMIT $2)", now.AddDate(-2, 0, 0)},
		{"exports", "DELETE FROM " + m.table("gateway_exports") + " WHERE id IN (SELECT id FROM " + m.table("gateway_exports") + " WHERE created_at<$1 ORDER BY created_at LIMIT $2 FOR UPDATE SKIP LOCKED)", now.Add(-24 * time.Hour)},
		{"invitations", "DELETE FROM " + m.table("gateway_invitations") + " WHERE digest IN (SELECT digest FROM " + m.table("gateway_invitations") + " WHERE expires_at<$1 ORDER BY expires_at LIMIT $2)", now},
		{"audit", "DELETE FROM " + m.table("gateway_audit") + " WHERE id IN (SELECT id FROM " + m.table("gateway_audit") + " WHERE created_at<$1 ORDER BY created_at LIMIT $2)", auditCutoff},
		{"sessions_expired", "DELETE FROM " + m.table("gateway_sessions") + " WHERE digest IN (SELECT digest FROM " + m.table("gateway_sessions") + " WHERE expires_at<$1 ORDER BY expires_at LIMIT $2)", now},
		{"sessions_idle", "DELETE FROM " + m.table("gateway_sessions") + " WHERE digest IN (SELECT digest FROM " + m.table("gateway_sessions") + " WHERE idle_until<$1 ORDER BY idle_until LIMIT $2)", now},
		{"sessions_revoked", "DELETE FROM " + m.table("gateway_sessions") + " WHERE digest IN (SELECT digest FROM " + m.table("gateway_sessions") + " WHERE revoked ORDER BY expires_at LIMIT $2)", now},
		{"login_attempts", "DELETE FROM " + m.table("gateway_login_attempts") + " WHERE (scope,window_start) IN (SELECT scope,window_start FROM " + m.table("gateway_login_attempts") + " WHERE window_start<$1 ORDER BY window_start LIMIT $2)", now.Add(-24 * time.Hour)},
		{"instances", "DELETE FROM " + m.table("gateway_instances") + " WHERE id IN (SELECT id FROM " + m.table("gateway_instances") + " WHERE heartbeat_at<$1 ORDER BY heartbeat_at LIMIT $2)", now.Add(-7 * 24 * time.Hour)},
	} {
		if err := m.tx(parent, func(c context.Context, tx pgx.Tx) error {
			var locked bool
			if e := tx.QueryRow(c, "SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))", m.schema+":retention:"+statement.name).Scan(&locked); e != nil {
				return e
			}
			if !locked {
				return nil
			}
			if statement.name == "sessions_revoked" {
				_, e := tx.Exec(c, "DELETE FROM "+m.table("gateway_sessions")+" WHERE digest IN (SELECT digest FROM "+m.table("gateway_sessions")+" WHERE revoked ORDER BY expires_at LIMIT $1)", limit)
				return e
			}
			_, e := tx.Exec(c, statement.sql, statement.arg, limit)
			return e
		}); err != nil {
			return err
		}
	}
	return nil
}
