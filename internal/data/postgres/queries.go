package postgres

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

type detailPosition struct {
	At time.Time `json:"at"`
	ID string    `json:"id"`
}

func detailBound(q cp.Query) (int, *time.Time, string, error) {
	limit, cursor, e := pageBound(q)
	if e != nil {
		return 0, nil, "", e
	}
	if cursor == "" {
		return limit, nil, "", nil
	}
	var pos detailPosition
	if json.Unmarshal([]byte(cursor), &pos) != nil || pos.At.IsZero() || !cp.ValidID(pos.ID) {
		return 0, nil, "", llm.Invalid("invalid detail cursor")
	}
	return limit, &pos.At, pos.ID, nil
}
func detailCursor(at time.Time, id string) string {
	b, _ := json.Marshal(detailPosition{at, id})
	return base64.RawURLEncoding.EncodeToString(b)
}
func (m *Managed) Attempts(parent context.Context, q cp.Query) (cp.Page[cp.AttemptRecord], error) {
	out := cp.Page[cp.AttemptRecord]{Data: []cp.AttemptRecord{}}
	limit, at, id, e := detailBound(q)
	if e != nil {
		return out, e
	}
	from, to, e := queryTimes(q)
	if e != nil {
		return out, e
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	columns := "a." + strings.Join(strings.Split(attemptColumns, ","), ",a.")
	rows, e := m.db.Query(ctx, "SELECT "+columns+" FROM "+m.table("gateway_attempts")+" a JOIN "+m.table("gateway_requests")+" r ON r.id=a.request_id AND r.started_at=(SELECT started_at FROM "+m.table("gateway_request_ids")+" WHERE id=a.request_id) WHERE ($1::timestamptz IS NULL OR (a.started_at,a.id)<($1,$2)) AND a.started_at>=$3 AND a.started_at<$4 AND ($5='' OR r.project_id=$5) AND ($6='' OR a.model=$6) AND ($7='' OR a.state=$7) AND ($8='' OR a.request_id=$8) ORDER BY a.started_at DESC,a.id DESC LIMIT $9", at, id, from, to, q.ProjectID, q.Model, q.State, q.RequestID, limit+1)
	if e != nil {
		return out, managedErr(e)
	}
	defer rows.Close()
	for rows.Next() {
		v, e := scanAttempt(rows)
		if e != nil {
			return out, managedErr(e)
		}
		out.Data = append(out.Data, v)
	}
	if e = rows.Err(); e != nil {
		return out, managedErr(e)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		last := out.Data[limit-1]
		out.NextCursor = detailCursor(last.StartedAt, last.ID)
	}
	return out, nil
}

const requestColumns = "id,tenant_id,project_id,principal_id,key_id,route,model,config_revision,run_id,status,delivery,http_status,error_code,stream,started_at,deadline_at,ended_at"

func scanRequest(row interface{ Scan(...any) error }) (cp.RequestRecord, error) {
	var r cp.RequestRecord
	e := row.Scan(&r.ID, &r.TenantID, &r.ProjectID, &r.PrincipalID, &r.KeyID, &r.Route, &r.Model, &r.ConfigRevision, &r.RunID, &r.Status, &r.Delivery, &r.HTTPStatus, &r.ErrorCode, &r.Stream, &r.StartedAt, &r.DeadlineAt, &r.EndedAt)
	return r, e
}
func (m *Managed) Request(parent context.Context, id string) (cp.RequestRecord, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	r, e := scanRequest(m.db.QueryRow(ctx, "SELECT "+requestColumns+" FROM "+m.table("gateway_requests")+" WHERE id=$1 AND started_at=(SELECT started_at FROM "+m.table("gateway_request_ids")+" WHERE id=$1)", id))
	if errors.Is(e, pgx.ErrNoRows) {
		return r, llm.Failure("not_found", "request not found", 404)
	}
	return r, managedErr(e)
}
func (m *Managed) Requests(parent context.Context, q cp.Query) (cp.Page[cp.RequestRecord], error) {
	out := cp.Page[cp.RequestRecord]{Data: []cp.RequestRecord{}}
	limit, at, id, e := detailBound(q)
	if e != nil {
		return out, e
	}
	from, to, e := queryTimes(q)
	if e != nil {
		return out, e
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	rows, e := m.db.Query(ctx, "SELECT "+requestColumns+" FROM "+m.table("gateway_requests")+" WHERE ($1::timestamptz IS NULL OR (started_at,id)<($1,$2)) AND started_at>=$3 AND started_at<$4 AND ($5='' OR project_id=$5) AND ($6='' OR model=$6) AND ($7='' OR status=$7) AND ($8='' OR id=$8) ORDER BY started_at DESC,id DESC LIMIT $9", at, id, from, to, q.ProjectID, q.Model, q.State, q.RequestID, limit+1)
	if e != nil {
		return out, managedErr(e)
	}
	defer rows.Close()
	for rows.Next() {
		v, e := scanRequest(rows)
		if e != nil {
			return out, managedErr(e)
		}
		out.Data = append(out.Data, v)
	}
	if e = rows.Err(); e != nil {
		return out, managedErr(e)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		last := out.Data[limit-1]
		out.NextCursor = detailCursor(last.StartedAt, last.ID)
	}
	return out, nil
}

const usageColumns = "COALESCE(sum(a.attempts),0),COALESCE(sum(a.input_tokens),0),COALESCE(sum(a.output_tokens),0),COALESCE(sum(a.cost_micros),0),COALESCE(sum(a.unknown_count),0),COALESCE(sum(a.unpriced_count),0)"

func usageDest(t *cp.UsageTotals) []any {
	return []any{&t.Attempts, &t.InputTokens, &t.OutputTokens, &t.CostMicros, &t.UnknownCount, &t.UnpricedCount}
}
func (m *Managed) Usage(parent context.Context, q cp.Query) (cp.UsageReport, error) {
	out := cp.UsageReport{TopModels: []cp.ModelUsage{}, Series: []cp.UsageBucket{}}
	from, to, e := queryTimes(q)
	if e != nil {
		return out, e
	}
	// Archived usage is daily. Return explicit UTC-day bounds instead of
	// silently approximating partial-day queries at the retention boundary.
	from = from.UTC().Truncate(24 * time.Hour)
	if day := to.UTC().Truncate(24 * time.Hour); !to.Equal(day) {
		to = day.Add(24 * time.Hour)
	}
	out.From = from
	out.To = to
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	tx, e := m.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, managedErr(e)
	}
	defer tx.Rollback(ctx)
	// Push date bounds into both UNION branches so gateway_attempts prunes partitions
	// and gateway_usage_daily uses its (day, ...) / (project_id, day, model) index,
	// and roll up Totals, TopModels, and daily Series from a single scan.
	query := `SELECT bucket, model, ` + usageColumns + ` FROM (
 SELECT date_trunc('day', a.started_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket, a.model,
  1::bigint AS attempts,
  CASE WHEN a.usage_known THEN a.input_tokens ELSE 0 END AS input_tokens,
  CASE WHEN a.usage_known THEN a.output_tokens ELSE 0 END AS output_tokens,
  COALESCE(a.cost_micros,0) AS cost_micros,
  CASE WHEN a.state='unknown' THEN 1 ELSE 0 END AS unknown_count,
  CASE WHEN a.spec->'deployment'->'price' IS NULL OR a.spec->'deployment'->'price'='null'::jsonb THEN 1 ELSE 0 END AS unpriced_count
 FROM ` + m.table("gateway_attempts") + ` a
 JOIN ` + m.table("gateway_requests") + ` r ON r.id=a.request_id AND r.started_at=(SELECT started_at FROM ` + m.table("gateway_request_ids") + ` WHERE id=a.request_id)
 WHERE a.started_at>=$1 AND a.started_at<$2 AND a.state IN ('dispatched','settled','unknown')
  AND ($3='' OR r.project_id=$3) AND ($4='' OR a.model=$4)
 UNION ALL
 SELECT day::timestamp AT TIME ZONE 'UTC' AS bucket, model,
  attempts, input_tokens, output_tokens, cost_micros, unknown_count, unpriced_count
 FROM ` + m.table("gateway_usage_daily") + `
 WHERE day>=$1::date AND day<$2::date
  AND ($3='' OR project_id=$3) AND ($4='' OR model=$4)
) a GROUP BY bucket, model`
	rows, e := tx.Query(ctx, query, from, to, q.ProjectID, q.Model)
	if e != nil {
		return out, managedErr(e)
	}
	defer rows.Close()
	byModel := map[string]*cp.UsageTotals{}
	byDay := map[time.Time]*cp.UsageTotals{}
	addTotals := func(dst *cp.UsageTotals, src cp.UsageTotals) {
		dst.Attempts += src.Attempts
		dst.InputTokens += src.InputTokens
		dst.OutputTokens += src.OutputTokens
		dst.CostMicros += src.CostMicros
		dst.UnknownCount += src.UnknownCount
		dst.UnpricedCount += src.UnpricedCount
	}
	for rows.Next() {
		var bucket time.Time
		var model string
		var t cp.UsageTotals
		dest := append([]any{&bucket, &model}, usageDest(&t)...)
		if e = rows.Scan(dest...); e != nil {
			return out, managedErr(e)
		}
		addTotals(&out.Totals, t)
		mTot := byModel[model]
		if mTot == nil {
			mTot = &cp.UsageTotals{}
			byModel[model] = mTot
		}
		addTotals(mTot, t)
		dTot := byDay[bucket]
		if dTot == nil {
			dTot = &cp.UsageTotals{}
			byDay[bucket] = dTot
		}
		addTotals(dTot, t)
	}
	if e = rows.Err(); e != nil {
		return out, managedErr(e)
	}
	rows.Close()
	for model, t := range byModel {
		out.TopModels = append(out.TopModels, cp.ModelUsage{Model: model, UsageTotals: *t})
	}
	slices.SortFunc(out.TopModels, func(a, b cp.ModelUsage) int {
		return cmp.Or(cmp.Compare(b.CostMicros, a.CostMicros), strings.Compare(a.Model, b.Model))
	})
	if len(out.TopModels) > 200 {
		out.TopModels = out.TopModels[:200]
	}
	for at, t := range byDay {
		out.Series = append(out.Series, cp.UsageBucket{At: at, UsageTotals: *t})
	}
	slices.SortFunc(out.Series, func(a, b cp.UsageBucket) int { return a.At.Compare(b.At) })
	if len(out.Series) > 1000 {
		out.Series = out.Series[:1000]
	}
	return out, managedErr(tx.Commit(ctx))
}

func (m *Managed) Revisions(parent context.Context, q cp.Query) (cp.Page[cp.Revision], error) {
	out := cp.Page[cp.Revision]{Data: []cp.Revision{}}
	limit, cursor, e := descendingBound(q)
	if e != nil {
		return out, e
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	rows, e := m.db.Query(ctx, "SELECT id,version,state,document,source_revision,created_at,published_at FROM "+m.table("gateway_revisions")+" WHERE id<$1 ORDER BY id DESC LIMIT $2", cursor, limit+1)
	if e != nil {
		return out, managedErr(e)
	}
	defer rows.Close()
	for rows.Next() {
		var v cp.Revision
		var doc []byte
		if e = rows.Scan(&v.ID, &v.Version, &v.State, &doc, &v.SourceRevision, &v.CreatedAt, &v.PublishedAt); e != nil {
			return out, managedErr(e)
		}
		if e = json.Unmarshal(doc, &v.Document); e != nil {
			return out, managedErr(e)
		}
		out.Data = append(out.Data, v)
	}
	if e = rows.Err(); e != nil {
		return out, managedErr(e)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		out.NextCursor = numericCursor(out.Data[limit-1].ID)
	}
	return out, nil
}
func (m *Managed) Instances(parent context.Context) ([]cp.Instance, error) {
	out := []cp.Instance{}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	rows, e := m.db.Query(ctx, "SELECT id,applied_revision,resource_epoch,error_code,heartbeat_at FROM "+m.table("gateway_instances")+" ORDER BY heartbeat_at DESC,id LIMIT 200")
	if e != nil {
		return out, managedErr(e)
	}
	defer rows.Close()
	for rows.Next() {
		var v cp.Instance
		if e = rows.Scan(&v.ID, &v.AppliedRevision, &v.ResourceEpoch, &v.ErrorCode, &v.HeartbeatAt); e != nil {
			return out, managedErr(e)
		}
		out = append(out, v)
	}
	return out, managedErr(rows.Err())
}

func (m *Managed) LedgerEvents(parent context.Context, attemptID string, q cp.Query) (cp.Page[cp.LedgerEvent], error) {
	out := cp.Page[cp.LedgerEvent]{Data: []cp.LedgerEvent{}}
	limit, cursor, e := descendingBound(q)
	if e != nil {
		return out, e
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	rows, e := m.db.Query(ctx, "SELECT id,attempt_id,kind,data,created_at FROM "+m.table("gateway_ledger")+" WHERE attempt_id=$1 AND id<$2 ORDER BY id DESC LIMIT $3", attemptID, cursor, limit+1)
	if e != nil {
		return out, managedErr(e)
	}
	defer rows.Close()
	for rows.Next() {
		var v cp.LedgerEvent
		if e = rows.Scan(&v.ID, &v.AttemptID, &v.Kind, &v.Data, &v.CreatedAt); e != nil {
			return out, managedErr(e)
		}
		out.Data = append(out.Data, v)
	}
	if e = rows.Err(); e != nil {
		return out, managedErr(e)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		out.NextCursor = numericCursor(out.Data[limit-1].ID)
	}
	return out, nil
}
func descendingBound(q cp.Query) (int, int64, error) {
	limit, cursor, e := pageBound(q)
	if e != nil {
		return 0, 0, e
	}
	id := int64(math.MaxInt64)
	if cursor != "" {
		id, e = strconv.ParseInt(cursor, 10, 64)
		if e != nil || id <= 0 {
			return 0, 0, llm.Invalid("invalid cursor")
		}
	}
	return limit, id, nil
}
func numericCursor(id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}
func queryTimes(q cp.Query) (time.Time, time.Time, error) {
	from, to := q.From, q.To
	if to.IsZero() {
		to = time.Now().UTC()
	}
	if from.IsZero() {
		from = to.Add(-24 * time.Hour)
	}
	if !to.After(from) || to.Sub(from) > 31*24*time.Hour {
		return from, to, llm.Invalid("time range must be positive and at most 31 days")
	}
	return from, to, nil
}
func (m *Managed) AuditEvents(parent context.Context, q cp.Query) (cp.Page[cp.AuditEvent], error) {
	out := cp.Page[cp.AuditEvent]{Data: []cp.AuditEvent{}}
	limit, cursor, e := descendingBound(q)
	if e != nil {
		return out, e
	}
	from, to, e := queryTimes(q)
	if e != nil {
		return out, e
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	rows, e := m.db.Query(ctx, "SELECT id,actor,action,target,data,created_at FROM "+m.table("gateway_audit")+" WHERE id<$1 AND created_at>=$2 AND created_at<$3 AND ($5='' OR project_id=$5) ORDER BY id DESC LIMIT $4", cursor, from, to, limit+1, q.ProjectID)
	if e != nil {
		return out, managedErr(e)
	}
	defer rows.Close()
	for rows.Next() {
		var v cp.AuditEvent
		if e = rows.Scan(&v.ID, &v.Actor, &v.Action, &v.Target, &v.Data, &v.CreatedAt); e != nil {
			return out, managedErr(e)
		}
		out.Data = append(out.Data, v)
	}
	if e = rows.Err(); e != nil {
		return out, managedErr(e)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		out.NextCursor = numericCursor(out.Data[limit-1].ID)
	}
	return out, nil
}
