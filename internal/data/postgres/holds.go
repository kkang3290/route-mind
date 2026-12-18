package postgres

import (
	"cmp"
	"context"
	"errors"
	"hash/crc32"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

// One immutable reservation per attempt. The attempt row is locked and
// versioned by the caller, including unknown -> reconciled and corrections.
type hold struct {
	Rolling      bool        `json:"rolling,omitempty"`
	MoneyBuckets []int16     `json:"money_buckets,omitempty"`
	Buckets      []int16     `json:"buckets,omitempty"`
	Owners       [][2]string `json:"owners"`
	Minute       time.Time   `json:"minute"`
	Month        time.Time   `json:"month"`
}
type delta struct {
	kind, id, metric      string
	bucket                int16
	window                time.Time
	used, reserved, limit int64
}

func quotaExhausted() error {
	return &llm.Error{Control: true, Code: "budget_exhausted", Message: "quota exhausted", Status: 429, RetryAfter: "60"}
}

func sharedScope(kind string) bool {
	switch strings.TrimSuffix(kind, ":model") {
	case "project", "group", "tenant":
		return true
	}
	return false
}

// Lock credit fences first and then balances in the same order on every replica.
func (m *Managed) applyDeltas(ctx context.Context, tx pgx.Tx, ds []delta, admit, rolling bool) error {
	if len(ds) == 0 {
		return nil
	}
	// A hold expands metrics in a different order from admission. Sort
	// the actual mutations before acquiring *any* lock.
	slices.SortFunc(ds, func(a, b delta) int {
		return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.id, b.id), strings.Compare(a.metric, b.metric), a.window.Compare(b.window), cmp.Compare(a.bucket, b.bucket))
	})
	batch := new(pgx.Batch)
	for i, d := range ds {
		if d.metric != "cost" || !sharedScope(d.kind) {
			continue
		}
		if admit && d.limit > 0 {
			batch.Queue("SELECT "+m.table("gateway_credit")+"($1,$2,$3,$4,$5,$6)", d.kind, d.id, d.window, d.bucket, d.reserved, d.limit)
			ds[i].limit = 0 // reserved from this month's credits in the same transaction
		} else if !admit && d.used > -d.reserved {
			batch.Queue("SELECT "+m.table("gateway_credit")+"($1,$2,$3,1::smallint,0,0)", d.kind, d.id, d.window)
		}
	}
	// Use a pipelined batch of indexed point operations. Joining an
	// untyped set of deltas against the whole balance table can produce a
	// cached sequential scan per request before autovacuum has statistics.
	money, minute := m.table("gateway_accounts"), m.table("gateway_minute_accounts")
	if admit {
		for _, d := range ds {
			if d.metric == "cost" && d.limit > 0 {
				batch.Queue("SELECT pg_advisory_xact_lock(hashtextextended($1,0))", m.schema+":money:"+d.kind+":"+d.id)
				batch.Queue("SELECT $1::timestamptz = date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'", d.window).QueryRow(func(row pgx.Row) error {
					var same bool
					if err := row.Scan(&same); err != nil {
						return err
					}
					if !same {
						return llm.Failure("conflict", "budget month rolled over; retry request", 409)
					}
					return nil
				})
			}
		}
	}
	for _, d := range ds {
		isMinute := rolling && d.metric != "cost"
		table := money
		if isMinute {
			table = minute
		}
		args := []any{d.kind, d.id, d.metric, d.window, d.bucket, d.used, d.reserved}
		if !admit {
			// A reused minute row belongs to the new window. Late usage
			// still settles the original monetary reservation and ledger.
			batch.Queue(`UPDATE `+table+` SET used=used+$6,reserved=reserved+$7
 WHERE scope_type=$1 AND scope_id=$2 AND metric=$3 AND window_start=$4 AND bucket=$5`, args...).Exec(func(tag pgconn.CommandTag) error {
				if tag.RowsAffected() != 1 && !isMinute {
					return errors.New("missing enforcement account")
				}
				return nil
			})
			continue
		}
		insert := `INSERT INTO ` + table + ` AS a(scope_type,scope_id,metric,window_start,bucket,used,reserved)
 VALUES($1,$2,$3,$4,$5,$6,$7)`
		if isMinute {
			batch.Queue(insert+` ON CONFLICT(scope_type,scope_id,metric,bucket) DO UPDATE
 SET window_start=excluded.window_start,
 used=excluded.used+CASE WHEN a.window_start=excluded.window_start THEN a.used ELSE 0 END,
 reserved=excluded.reserved+CASE WHEN a.window_start=excluded.window_start THEN a.reserved ELSE 0 END
 WHERE a.window_start<=excluded.window_start`, args...).Exec(func(tag pgconn.CommandTag) error {
				if tag.RowsAffected() == 0 && d.limit > 0 {
					return llm.Failure("conflict", "rate window rolled over; retry request", 409)
				}
				return nil
			})
		} else {
			batch.Queue(insert+` ON CONFLICT(scope_type,scope_id,metric,window_start,bucket)
 DO UPDATE SET used=a.used+excluded.used,reserved=a.reserved+excluded.reserved`, args...)
		}
		if d.limit == 0 {
			continue
		}
		// The upsert holds the serializing bucket. Read a fresh snapshot,
		// including usage before the policy or schema changed. An overage
		// fails the entire caller transaction before dispatch.
		query := `SELECT coalesce(sum(used::numeric+reserved),0) FROM ` + money + `
 WHERE scope_type=$1 AND scope_id=$2 AND metric=$3 AND window_start=$4`
		if isMinute {
			query = `SELECT (` + query + `) + (SELECT coalesce(sum(used::numeric+reserved),0) FROM ` + minute + `
 WHERE scope_type=$1 AND scope_id=$2 AND metric=$3 AND window_start=$4)`
		} else {
			query = `SELECT (` + query + `) + (SELECT coalesce(sum(reserved),0) FROM ` + money + `
 WHERE scope_type=$1 AND scope_id=$2 AND metric='cost' AND window_start<>$4 AND reserved>0)`
		}
		batch.Queue(`SELECT (`+query+`)<=$5::bigint`, d.kind, d.id, d.metric, d.window, d.limit).QueryRow(func(row pgx.Row) error {
			var ok bool
			if err := row.Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return quotaExhausted()
			}
			return nil
		})
	}
	return tx.SendBatch(ctx, batch).Close()
}

// Each owner is billed both globally and for the selected model, even when
// limits are disabled. Enabling a limit must include earlier usage.
func chargeScopes(scopes []cp.Scope, model string) iter.Seq2[[2]string, cp.Limits] {
	return func(yield func([2]string, cp.Limits) bool) {
		for _, s := range scopes {
			if !yield([2]string{s.Kind, s.ID}, s.Policy.Limits) ||
				!yield([2]string{s.Kind + ":model", s.ID + "\x1f" + model}, s.Policy.Models[model]) {
				return
			}
		}
	}
}

func chargeShard(id string) int16 { return int16(1 + crc32.ChecksumIEEE([]byte(id))%16) }

func (m *Managed) chargeRequest(ctx context.Context, tx pgx.Tx, scopes []cp.Scope, r cp.RequestStart, now time.Time) error {
	minute, shard := now.UTC().Truncate(time.Minute), chargeShard(r.ID)
	ds := make([]delta, 0, 2*len(scopes))
	for owner, limits := range chargeScopes(scopes, r.Model) {
		d := delta{kind: owner[0], id: owner[1], metric: "requests", window: minute, used: 1, limit: limits.RequestRPM}
		if limits.RequestRPM == 0 && sharedScope(owner[0]) {
			d.bucket = shard
		}
		ds = append(ds, d)
	}
	return m.applyDeltas(ctx, tx, ds, true, true)
}

func (m *Managed) reserveAttempt(ctx context.Context, tx pgx.Tx, scopes []cp.Scope, id, model string, now time.Time, tokens int64, cost *int64) error {
	now = now.UTC()
	h := hold{Rolling: true, Minute: now.Truncate(time.Minute), Month: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)}
	shard := chargeShard(id)
	ds := make([]delta, 0, 6*len(scopes))
	for owner, limits := range chargeScopes(scopes, model) {
		if cost == nil && limits.MonthlyBudgetMicros > 0 {
			return &llm.Error{Control: true, Code: "price_required", Message: "this route has no usable price for a monetary budget", Status: 503}
		}
		// Money always uses shared credits. Either finite minute limit
		// serializes attempts and tokens on bucket zero for this owner.
		var money, minute int16
		if sharedScope(owner[0]) {
			money = shard
			if limits.AttemptRPM == 0 && limits.TPM == 0 {
				minute = shard
			}
		}
		h.Owners = append(h.Owners, owner)
		h.Buckets = append(h.Buckets, minute)
		h.MoneyBuckets = append(h.MoneyBuckets, money)
		ds = append(ds,
			delta{kind: owner[0], id: owner[1], metric: "attempts", bucket: minute, window: h.Minute, reserved: 1, limit: limits.AttemptRPM},
			delta{kind: owner[0], id: owner[1], metric: "tokens", bucket: minute, window: h.Minute, reserved: tokens, limit: limits.TPM},
			delta{kind: owner[0], id: owner[1], metric: "cost", bucket: money, window: h.Month, reserved: micros(cost), limit: limits.MonthlyBudgetMicros})
	}
	if err := m.applyDeltas(ctx, tx, ds, true, true); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "INSERT INTO "+m.table("gateway_holds")+"(attempt_id,charges) VALUES($1,$2)", id, h)
	return err
}

func micros(c *int64) int64 {
	if c == nil {
		return 0
	}
	return *c
}
func (m *Managed) settle(ctx context.Context, tx pgx.Tx, a cp.AttemptRecord, usage llm.Usage, cost *int64, abort bool) error {
	var h hold
	err := tx.QueryRow(ctx, "SELECT charges FROM "+m.table("gateway_holds")+" WHERE attempt_id=$1", a.ID).Scan(&h)
	if errors.Is(err, pgx.ErrNoRows) {
		return m.settleLegacy(ctx, tx, a, usage, cost, abort)
	}
	if err != nil {
		return err
	}
	if h.Month.IsZero() || h.Minute.IsZero() || len(h.Owners) == 0 {
		return errors.New("invalid reservation")
	}
	var ds []delta
	if (len(h.MoneyBuckets) != 0 && len(h.MoneyBuckets) != len(h.Owners)) || len(h.Buckets) != 0 && len(h.Buckets) != len(h.Owners) {
		return errors.New("invalid reservation buckets")
	}
	// Expired, settled legacy minute balances may already be retired.
	// Use the database clock, as on admission. Corrections to money always apply.
	updateTokens := true
	if !h.Rolling && a.State == "settled" {
		if err := tx.QueryRow(ctx, `SELECT $1::timestamptz>=date_trunc('minute',clock_timestamp())`, h.Minute).Scan(&updateTokens); err != nil {
			return err
		}
	}
	for idx, owner := range h.Owners {
		var bucket int16
		if len(h.Buckets) > 0 {
			bucket = h.Buckets[idx]
		}
		add := func(metric string, w time.Time, reserved, actual, old int64) {
			if abort {
				actual = 0
			}
			if a.State == "settled" {
				reserved = 0
				actual -= old
			}
			ds = append(ds, delta{bucket: bucket, kind: owner[0], id: owner[1], metric: metric, window: w, used: actual, reserved: -reserved})
		}
		if a.State == "prepared" || a.State == "dispatched" {
			add("attempts", h.Minute, 1, 1, 0)
		}
		if usage.Known || abort {
			if updateTokens {
				add("tokens", h.Minute, a.EstimatedTokens, usage.InputTokens+usage.OutputTokens, a.InputTokens+a.OutputTokens)
			}
			if len(h.MoneyBuckets) > 0 {
				bucket = h.MoneyBuckets[idx]
			}
			add("cost", h.Month, micros(a.ReservedCostMicros), micros(cost), micros(a.CostMicros))
		}
	}
	return m.applyDeltas(ctx, tx, ds, false, h.Rolling)
}
