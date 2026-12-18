package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
	"go.opentelemetry.io/otel"
)

type Warehouse struct {
	endpoint, user, password string
	client                   *http.Client
}

func NewWarehouse() (*Warehouse, error) {
	raw := os.Getenv("CLICKHOUSE_URL")
	u, e := url.Parse(raw)
	isProd := strings.EqualFold(strings.TrimSpace(os.Getenv("APP_ENV")), "production")
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback() && !isProd) {
		return nil, errors.New("invalid CLICKHOUSE_URL: require HTTPS or local test loopback")
	}
	if os.Getenv("CLICKHOUSE_PASSWORD") == "" {
		return nil, errors.New("missing CLICKHOUSE_PASSWORD")
	}
	return &Warehouse{raw, os.Getenv("CLICKHOUSE_USER"), os.Getenv("CLICKHOUSE_PASSWORD"), &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (h *Warehouse) execute(ctx context.Context, query string, body []byte, params url.Values) ([]byte, error) {
	if params == nil {
		params = url.Values{}
	}
	params.Set("query", query)
	params.Set("wait_end_of_query", "1")
	r, e := http.NewRequestWithContext(ctx, "POST", h.endpoint+"?"+params.Encode(), bytes.NewReader(body))
	if e != nil {
		return nil, e
	}
	u := h.user
	if u == "" {
		u = "default"
	}
	r.SetBasicAuth(u, h.password)
	res, e := h.client.Do(r)
	if e != nil {
		return nil, e
	}
	defer res.Body.Close()
	data, e := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode != http.StatusOK || res.Header.Get("X-ClickHouse-Exception-Code") != "" {
		return nil, fmt.Errorf("analytics HTTP status %d", res.StatusCode)
	}
	return data, e
}

// Deliver claims outbox rows with a short lease in one committed statement,
// performs ClickHouse HTTP I/O outside any PostgreSQL transaction, and then
// deletes delivered rows (or releases the lease with backoff on error).
func (m *Managed) Deliver(ctx context.Context) (int, error) {
	ctx, span := otel.Tracer("route-mind").Start(ctx, "analytics.deliver")
	defer span.End()
	if m.Analytics == nil {
		return 0, nil
	}
	lease := cp.NewID("outbox")
	outbox := m.table("gateway_outbox")
	var ids, missing []int64
	var block bytes.Buffer
	e := m.tx(ctx, func(c context.Context, tx pgx.Tx) error {
		rows, e := tx.Query(c, `WITH claimed AS (
 SELECT id FROM `+outbox+` WHERE available_at<=now() ORDER BY available_at,id LIMIT 4096 FOR UPDATE SKIP LOCKED
), leased AS (
 UPDATE `+outbox+` o SET lease_id=$1,available_at=now()+interval '15 seconds'
 FROM claimed c WHERE o.id=c.id RETURNING o.id,o.entity,o.entity_id
)
SELECT o.id,CASE WHEN f.entity_id IS NOT NULL THEN row_to_json(f) END FROM leased o LEFT JOIN LATERAL
 (SELECT * FROM `+m.table("gateway_delivery_facts")+` v WHERE v.entity=o.entity AND v.entity_id=o.entity_id LIMIT 1) f ON true`, lease)
		if e != nil {
			return e
		}
		for rows.Next() {
			var id int64
			var b []byte
			if e := rows.Scan(&id, &b); e != nil {
				rows.Close()
				return e
			}
			if b == nil {
				missing = append(missing, id)
				continue
			}
			ids = append(ids, id)
			block.Write(b)
			block.WriteByte('\n')
		}
		if e = rows.Err(); e != nil {
			return e
		}
		if len(missing) > 0 {
			_, e = tx.Exec(c, `WITH lost AS (DELETE FROM `+outbox+` WHERE id=ANY($1) AND lease_id=$2
 RETURNING id,entity,entity_id,revision,created_at)
 INSERT INTO `+m.table("gateway_outbox_quarantine")+`(id,entity,entity_id,revision,created_at) SELECT * FROM lost`, missing, lease)
			if e != nil {
				return e
			}
		}
		return nil
	})
	if e != nil || len(ids) == 0 {
		return 0, e
	}
	pushCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_, pushErr := m.Analytics.execute(pushCtx, "INSERT INTO route_mind_facts FORMAT JSONEachRow", block.Bytes(), nil)
	cancel()
	if pushErr != nil {
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_, _ = m.db.Exec(relCtx, "UPDATE "+outbox+" SET lease_id=NULL,available_at=now()+interval '2 seconds' WHERE id=ANY($1) AND lease_id=$2", ids, lease)
		relCancel()
		return 0, pushErr
	}
	delCtx, delCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer delCancel()
	if _, e = m.db.Exec(delCtx, "DELETE FROM "+outbox+" WHERE id=ANY($1) AND lease_id=$2", ids, lease); e != nil {
		return 0, e
	}
	return len(ids), nil
}
func (m *Managed) Quarantined(ctx context.Context) (int64, error) {
	var n int64
	err := m.db.QueryRow(ctx, "SELECT count(*) FROM "+m.table("gateway_outbox_quarantine")).Scan(&n)
	return n, err
}
func (m *Managed) Lag(ctx context.Context) (int64, error) {
	var n int64
	e := m.db.QueryRow(ctx, "SELECT coalesce(extract(epoch FROM now()-min(created_at))::bigint,0) FROM "+m.table("gateway_outbox")).Scan(&n)
	return n, e
}

var dimensions = map[string]string{"minute": "60", "hour": "3600", "day": "86400", "model": "model", "provider": "provider", "deployment": "deployment", "group": "group_id", "user": "user_id", "total": "total", "archive": "archive"}

func (m *Managed) validateAnalysis(ctx context.Context, s cp.Session, q *cp.Analysis) error {
	if !cp.ValidID(q.ProjectID) || q.Days < 1 || q.Days > m.analysisDays || dimensions[q.Dimension] == "" || q.Dimension == "minute" && q.Days > 1 {
		return llm.Invalid(fmt.Sprintf("选择项目及 1–%d 天范围，分钟粒度限 1 天", m.analysisDays))
	}
	for _, id := range []string{q.GroupID, q.UserID, q.Model, q.Provider, q.Deployment} {
		if id != "" && !cp.ValidID(id) {
			return llm.Invalid("invalid analysis filter")
		}
	}
	if q.Dimension == "archive" && (q.Personal || q.GroupID != "" || q.UserID != "" || q.Provider != "" || q.Deployment != "") {
		return llm.Invalid("归档数据只支持项目与模型筛选")
	}
	if q.Personal {
		q.UserID = s.UserID
		if s.UserID != "" {
			for _, g := range s.Grants {
				if g.ProjectID == q.ProjectID && (q.GroupID == "" || q.GroupID == g.GroupID) {
					return nil
				}
			}
		}
		return denied()
	}
	access, err := m.access(ctx, m.db, s, q.ProjectID)
	if err != nil {
		return err
	}
	if !access.can("analytics.read") {
		return denied()
	}
	return nil
}
func (m *Managed) Analyze(ctx context.Context, s cp.Session, q cp.Analysis) (cp.Report, error) {
	if err := m.validateAnalysis(ctx, s, &q); err != nil {
		return cp.Report{}, err
	}
	return m.report(ctx, q)
}
func (m *Managed) report(ctx context.Context, q cp.Analysis) (cp.Report, error) {
	now := time.Now().UTC()
	out := cp.Report{Source: "PostgreSQL", Updated: now.Unix(), Rows: []cp.Statistics{}}
	if q.Dimension == "archive" {
		out.Source = "PostgreSQL · 已归档"
		rows, e := m.db.Query(ctx, `SELECT to_char(day,'YYYY-MM'),sum(attempts),sum(input_tokens::numeric+output_tokens),sum(cost_micros)::text,sum(unknown_count),sum(unpriced_count)
        FROM `+m.table("gateway_usage_daily")+` WHERE project_id=$1 AND day>=$2 AND ($3='' OR model=$3) GROUP BY 1 ORDER BY 1`, q.ProjectID, now.AddDate(-2, 0, 0), q.Model)
		if e != nil {
			return out, managedErr(e)
		}
		defer rows.Close()
		for rows.Next() {
			var row cp.Statistics
			if e = rows.Scan(&row.Label, &row.Attempts, &row.Tokens, &row.Cost, &row.Unknown, &row.Unpriced); e != nil {
				return out, managedErr(e)
			}
			out.Rows = append(out.Rows, row)
		}
		return out, managedErr(rows.Err())
	}
	from := now.AddDate(0, 0, -q.Days).Unix()
	column := dimensions[q.Dimension]
	if column == "" {
		return out, llm.Invalid("invalid dimension")
	}
	ch := m.Analytics != nil
	label, order := column, "sum(cost) DESC,label"
	switch q.Dimension {
	case "hour", "minute", "day":
		label = "((ts/" + column + ")*" + column + ")::text"
		if ch {
			label = "toString(intDiv(ts," + column + ")*" + column + ")"
		}
		order = "label"
	case "total":
		label = "'total'"
	}
	// Do not construct SQL using filter values; only column names from the
	// closed allowlist above enter query text.
	fields := []string{"project_id", "group_id", "user_id", "model", "provider", "deployment"}
	values := []string{q.ProjectID, q.GroupID, q.UserID, q.Model, q.Provider, q.Deployment}
	var where string
	var args []any
	params := url.Values{}
	if ch {
		where = "ts >= " + strconv.FormatInt(from, 10) + " AND ts < " + strconv.FormatInt(now.Unix()+1, 10)
	} else {
		args = append(args, time.Unix(from, 0).UTC(), now.Add(time.Second))
		where = "started_at >= $1 AND started_at < $2"
	}
	for i, val := range values {
		if val == "" {
			continue
		}
		key := fields[i]
		if ch {
			where += " AND " + key + "={" + key + ":String}"
			params.Set("param_"+key, val)
		} else {
			args = append(args, val)
			where += " AND " + key + "=$" + strconv.Itoa(len(args))
		}
	}
	if q.Dimension == "provider" || q.Dimension == "deployment" {
		where += " AND entity='attempt'"
	}
	if ch {
		out.Source = "ClickHouse"
		var e error
		out.Lag, e = m.Lag(ctx)
		if e != nil {
			return out, managedErr(e)
		}
		out.Updated -= out.Lag
		query := "SELECT " + label + ` AS label, sum(f.requests) requests,sum(f.successes) successes,sum(f.attempts) attempts,sum(f.tokens) tokens,toString(sum(cost)) cost_micros,sum(unknowns) unknown,sum(f.unpriced) unpriced,uniqExactIf(user_id,user_id!='' AND f.requests>0) active,ifNotFinite(avgIf(ttft,ttft>0),0) first_token_ms FROM route_mind_facts AS f FINAL WHERE ` + where + " GROUP BY label ORDER BY " + order + " LIMIT 1500 SETTINGS output_format_json_quote_64bit_integers=0 FORMAT JSONEachRow"
		b, e := m.Analytics.execute(ctx, query, nil, params)
		if e != nil {
			return out, managedErr(e)
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		for {
			var row cp.Statistics
			e = dec.Decode(&row)
			if e == io.EOF {
				break
			}
			if e != nil {
				return out, managedErr(e)
			}
			out.Rows = append(out.Rows, row)
		}
		return out, nil
	}
	query := "SELECT " + label + ` AS label,sum(requests),sum(successes),sum(attempts),sum(tokens),sum(cost)::text cost_micros,sum(unknowns),sum(unpriced),count(distinct user_id) FILTER(WHERE user_id<>'' AND requests>0),coalesce(avg(ttft) FILTER (WHERE ttft>0),0)::double precision FROM ` + m.table("gateway_report_facts") + " WHERE " + where + " GROUP BY label ORDER BY " + order + " LIMIT 1500"
	tx, e := m.db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, managedErr(e)
	}
	defer tx.Rollback(ctx)
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) > 5*time.Second {
		if _, e = tx.Exec(ctx, "SET LOCAL statement_timeout = '8000'"); e != nil {
			return out, managedErr(e)
		}
	}
	rows, e := tx.Query(ctx, query, args...)
	if e != nil {
		return out, managedErr(e)
	}
	out.Rows, e = pgx.CollectRows(rows, pgx.RowToStructByPos[cp.Statistics])
	if e != nil {
		return out, managedErr(e)
	}
	return out, managedErr(tx.Commit(ctx))
}

func (m *Managed) Export(ctx context.Context, s cp.Session, q cp.Analysis, id string) (cp.Export, error) {
	owner := s.UserID
	if owner == "" {
		owner = s.ID
	}
	var result []byte
	status := "pending"
	if id != "" {
		if e := m.db.QueryRow(ctx, "SELECT filters,result,status FROM "+m.table("gateway_exports")+" WHERE id=$1 AND owner_id=$2 AND created_at>now()-interval '1 day'", id, owner).Scan(&q, &result, &status); e != nil {
			if !errors.Is(e, pgx.ErrNoRows) {
				return cp.Export{}, managedErr(e)
			}
			return cp.Export{}, denied()
		}
	}
	if e := m.validateAnalysis(ctx, s, &q); e != nil {
		return cp.Export{}, e
	}
	if id == "" {
		var active int
		if e := m.db.QueryRow(ctx, "SELECT count(*) FROM "+m.table("gateway_exports")+" WHERE owner_id=$1 AND status IN ('pending','running') AND created_at>now()-interval '1 day'", owner).Scan(&active); e != nil {
			return cp.Export{}, managedErr(e)
		}
		if active >= 5 {
			return cp.Export{}, &llm.Error{Control: true, Code: "rate_limited", Message: "同时进行中的报表导出任务已达上限，请稍后再试", Status: 429, RetryAfter: "10"}
		}
		id = cp.NewID("report")
		if _, e := m.db.Exec(ctx, "INSERT INTO "+m.table("gateway_exports")+"(id,owner_id,filters) VALUES($1,$2,$3)", id, owner, q); e != nil {
			return cp.Export{}, managedErr(e)
		}
	}
	v := cp.Export{ID: id, Status: status}
	if len(result) > 0 {
		if e := json.Unmarshal(result, &v.Report); e != nil {
			return cp.Export{}, managedErr(e)
		}
	}
	return v, nil
}

// Claim in one committed statement. Warehouse I/O never holds the claim
// transaction open. The lease token fences late workers after a takeover.
func (m *Managed) ProcessExports(ctx context.Context) error {
	table := m.table("gateway_exports")
	lease := cp.NewID("lease")
	var id string
	var q cp.Analysis
	var attempt int
	err := m.db.QueryRow(ctx, `WITH candidate AS (
 SELECT id FROM `+table+` WHERE status IN ('pending','running')
 AND available_at<=now() AND created_at>now()-interval '1 day'
 ORDER BY available_at,created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED)
 UPDATE `+table+` j SET attempts=j.attempts+1,lease_id=$1,
 status='running',available_at=now()+interval '15 seconds'
 FROM candidate c WHERE j.id=c.id RETURNING j.id,j.filters,j.attempts`, lease).Scan(&id, &q, &attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	const maxAttempts = 3
	var result any
	status := "failed"
	if attempt <= maxAttempts {
		task, cancel := context.WithTimeout(ctx, 8*time.Second)
		var report cp.Report
		report, err = m.report(task, q)
		cancel()
		if err == nil {
			result = report
			status = "completed"
		} else if attempt < maxAttempts {
			status = "pending"
		}
	}
	_, saveErr := m.db.Exec(ctx, `UPDATE `+table+` SET status=$3,result=$4,lease_id=NULL,
 available_at=now()+$5*interval '1 second' WHERE id=$1 AND lease_id=$2 AND status='running'`, id, lease, status, result, attempt*attempt)
	return errors.Join(err, saveErr)
}
