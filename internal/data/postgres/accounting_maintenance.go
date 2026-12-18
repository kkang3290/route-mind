package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kkang3290/route-mind/pkg/llm"
)

// ReapAccounting never replays external work. Prepared attempts can be refunded;
// durable dispatch intents retain unknown-usage holds until verified settlement.
func (m *Managed) ReapAccounting(parent context.Context, limit int) error {
	if limit < 1 || limit > 256 {
		return llm.Invalid("maintenance batch must be between 1 and 256")
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	rows, e := m.db.Query(ctx, "SELECT a.id FROM "+m.table("gateway_attempts")+" a JOIN "+m.table("gateway_requests")+" r ON r.id=a.request_id WHERE a.state IN ('prepared','dispatched') AND (a.deadline_at<clock_timestamp() OR (a.state='prepared' AND r.status<>'running')) ORDER BY a.deadline_at,a.id LIMIT $1", limit)
	if e != nil {
		return managedErr(e)
	}
	var ids []string
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return managedErr(e)
		}
		ids = append(ids, id)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return managedErr(e)
	}
	for _, id := range ids {
		e = m.tx(ctx, func(c context.Context, tx pgx.Tx) error {
			if e := m.lockAttempt(c, tx, id); e != nil {
				return e
			}
			a, e := m.attempt(c, tx, id, true)
			if e != nil {
				return e
			}
			var eligible bool
			if e = tx.QueryRow(c, "SELECT (a.deadline_at<clock_timestamp() OR (a.state='prepared' AND r.status<>'running')) FROM "+m.table("gateway_attempts")+" a JOIN "+m.table("gateway_requests")+" r ON r.id=a.request_id AND r.started_at=(SELECT started_at FROM "+m.table("gateway_request_ids")+" WHERE id=a.request_id) WHERE a.id=$1 AND a.started_at=$2", id, a.StartedAt).Scan(&eligible); e != nil {
				return e
			}
			if !eligible {
				return nil
			}
			switch a.State {
			case "prepared":
				if e = m.settle(c, tx, a, llm.Usage{Known: true}, nil, true); e != nil {
					return e
				}
				if _, e = tx.Exec(c, "UPDATE "+m.table("gateway_attempts")+" SET state='aborted',version=version+1,error_code='expired_before_dispatch',updated_at=now() WHERE id=$1 AND started_at=$2 AND version=$3 AND state='prepared'", id, a.StartedAt, a.Version); e != nil {
					return e
				}
				return m.ledger(c, tx, id, "aborted", map[string]string{"error_code": "expired_before_dispatch"})
			case "dispatched":
				return m.finalize(c, tx, a, llm.AttemptResult{Dispatched: true, ErrorCode: "usage_unconfirmed"}, "maintenance_unknown")
			default:
				return nil
			}
		})
		if e != nil {
			return e
		}
	}
	_, e = m.db.Exec(ctx, "WITH expired AS (SELECT id, started_at FROM "+m.table("gateway_requests")+" WHERE status='running' AND deadline_at<clock_timestamp() ORDER BY deadline_at, id LIMIT $1 FOR UPDATE SKIP LOCKED) UPDATE "+m.table("gateway_requests")+" r SET fact_revision=r.fact_revision+1,status='unknown',delivery='unknown',error_code='request_expired',ended_at=now() FROM expired e WHERE r.id=e.id AND r.started_at=e.started_at AND r.status='running'", limit)
	return managedErr(e)
}
