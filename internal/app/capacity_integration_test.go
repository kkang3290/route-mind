//go:build integration && redis_integration && capacity

package app_test

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kkang3290/route-mind/internal/app"
	"github.com/kkang3290/route-mind/internal/config"
	"github.com/kkang3290/route-mind/internal/demo"
	"github.com/kkang3290/route-mind/internal/migration"
	"github.com/kkang3290/route-mind/internal/testutil"
	"github.com/kkang3290/route-mind/pkg/llm"
)

// TestMixedCapacity uses real runtimes, a disposable schema and no external
// model. Arrival times are independent of completions. The histogram includes
// queueing at the load generator and caps its last bucket at 60 seconds.
func TestMixedCapacity(t *testing.T) {
	number := func(key string, d, min, max int) int {
		if v := os.Getenv("CAPACITY_" + key); v != "" {
			n, e := strconv.Atoi(v)
			if e != nil || n < min || n > max {
				t.Fatalf("%s out of range", key)
			}
			return n
		}
		return d
	}
	users := number("USERS", 1000, 100, 1000000)
	rps := number("RPS", 20, 1, 2000)
	seconds := number("SECONDS", 5, 1, 86400)
	pace := time.Duration(number("STREAM_MS", 250, 1, 30000)) * time.Millisecond
	replicas := number("REPLICAS", 2, 1, 32)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	// Isolate metrics on the per-replica loopback test servers.
	t.Setenv("METRICS_ADDRESS", "")
	ctx := context.Background()
	dsn, db, schema := testutil.Database(t)
	red, client, settings := testutil.Redis(t)
	must(client.Expire(ctx, "route-mind:{"+settings.Namespace+"}:test-owner", 30*time.Hour).Err())
	migr, e := migration.Open(ctx, dsn, migration.Options{Schema: schema})
	must(e)
	defer migr.Close()
	must(migr.Up(ctx))
	var open, peak atomic.Int64
	upstream := httptest.NewServer(demo.PacedHandler(pace))
	defer upstream.Close()
	sample, e := os.ReadFile("../../configs/redis.example.yaml")
	must(e)
	raw := strings.NewReplacer("127.0.0.1:18081", strings.TrimPrefix(upstream.URL, "http://"), "route-mind-dev-v1", settings.Namespace, "schema: public", "schema: "+schema,
		"max_concurrent: 32", "max_concurrent: 30000\n  local_concurrent: 12000", "provider_concurrent: 8", "provider_concurrent: 26000",
		"per_principal_concurrent: 4", "per_principal_concurrent: 32", "rate_per_minute: 60", "rate_per_minute: 100000", "burst: 10", "burst: 1000", "max_runs: 4096", "max_runs: 6000000",
		"\nagent:", "\n  - {id: embed, kind: embedding, provider: mock-openai, upstream: mock-embed, max_input_bytes: 32768}\nagent:").Replace(string(sample))
	path := filepath.Join(t.TempDir(), "capacity.yaml")
	must(os.WriteFile(path, []byte(raw), 0600))
	cfg, e := config.Load(path, func(k string) string {
		return map[string]string{"MOCK_API_KEY": "local-mock-only", "REDIS_URL": red, "DATABASE_URL": dsn, "GATEWAY_API_KEY": "fixture-" + schema}[k]
	})
	must(e)
	if os.Getenv("CAPACITY_ANALYTICS") == "1" {
		if os.Getenv("TEST_CLICKHOUSE_URL") == "" || os.Getenv("TEST_CLICKHOUSE_PASSWORD") == "" {
			t.Fatal("capacity analytics requires a dedicated TEST_CLICKHOUSE_URL and TEST_CLICKHOUSE_PASSWORD")
		}
		t.Setenv("CLICKHOUSE_URL", os.Getenv("TEST_CLICKHOUSE_URL"))
		t.Setenv("CLICKHOUSE_PASSWORD", os.Getenv("TEST_CLICKHOUSE_PASSWORD"))
		t.Setenv("CLICKHOUSE_USER", os.Getenv("TEST_CLICKHOUSE_USER"))
		cfg.Config.App.Analytics = true
	}
	// Synthetic pricing makes cost one micro-unit per token.
	for i := range cfg.Config.Models {
		model := &cfg.Config.Models[i]
		model.Deployments = []llm.Deployment{{ID: model.ID, Provider: model.Provider, Upstream: model.Upstream, Stream: model.Stream, Tools: model.Tools, ForcedTools: model.ForcedTools, Price: &llm.Price{Version: "fixture", InputMicros: 1000000, OutputMicros: 1000000}}}
	}
	must(app.Bootstrap(ctx, cfg))
	_, e = db.Exec(ctx, `INSERT INTO gateway_tenants(id,name) SELECT 't'||i,'load' FROM generate_series(0,99) i;
 UPDATE gateway_tenants SET policy='{"monthly_budget_micros":1000000000000}' WHERE id='t0';
 INSERT INTO gateway_projects(id,tenant_id,name) SELECT current_schema()||'p'||i,'t'||i,'load' FROM generate_series(0,99) i;
 INSERT INTO gateway_groups(id,project_id,name,models,providers,allow_agent) SELECT 'g'||i,current_schema()||'p'||i,'load','{small,strong,embed}','{mock-openai,mock-anthropic}',true FROM generate_series(0,99) i;
 INSERT INTO gateway_bindings SELECT 'g'||i,'developer' FROM generate_series(0,99) i;`)
	must(e)
	hot := users * 3 / 10
	for offset := 0; offset < users; offset += 10000 {
		for _, stmt := range []string{
			"INSERT INTO gateway_users(id,login,name,password_hash) SELECT 'u'||i,'test'||i,'fixture','disabled-login'",
			"INSERT INTO gateway_principals(id,project_id,name,allow_agent) SELECT 'n'||i,current_schema()||'p'||(CASE WHEN i<" + strconv.Itoa(hot) + " THEN 0 ELSE 1+i%99 END),'load',true",
			"INSERT INTO gateway_members(principal_id,user_id,group_id) SELECT 'n'||i,'u'||i,'g'||(CASE WHEN i<" + strconv.Itoa(hot) + " THEN 0 ELSE 1+i%99 END)",
			"INSERT INTO gateway_keys(id,principal_id,name,digest,prefix) SELECT 'k'||i,'n'||i,'load',encode(sha256(convert_to(current_schema()||i::text,'UTF8')),'hex'),'fixture'",
		} {
			_, e = db.Exec(ctx, stmt+" FROM generate_series($1::int,$2::int) i", offset, min(offset+10000, users)-1)
			must(e)
		}
	}
	// Populate planner statistics for the pre-existing account population
	// before admitting traffic. Transaction and outbox tables start empty.
	_, e = db.Exec(ctx, "ANALYZE gateway_users, gateway_members, gateway_principals, gateway_keys, gateway_projects, gateway_groups, gateway_tenants, gateway_bindings")
	must(e)
	var serverLatency, queueLatency, firstByte latencyBuckets
	var hosts []string
	for i := 0; i < replicas; i++ {
		runtime, e := app.Open(ctx, cfg, nil)
		must(e)
		defer runtime.Close()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			runtime.HTTP.ServeHTTP(&timedWriter{ResponseWriter: w, start: time.Now(), hist: &serverLatency}, r)
		}))
		defer server.Close()
		hosts = append(hosts, server.URL)
	}
	trans := &http.Transport{MaxIdleConnsPerHost: 2048, MaxIdleConns: 8192}
	defer trans.CloseIdleConnections()
	httpClient := http.Client{Transport: trans, Timeout: 100 * time.Second}
	var wg sync.WaitGroup
	var once sync.Once
	var failed, streamed atomic.Int64

	rng := rand.New(rand.NewPCG(13, 57))
	total := rps * seconds
	start := time.Now()
	guard := make(chan struct{}, 32000)
	for i := 0; i < total; i++ {
		due := start.Add(time.Second * time.Duration(i) / time.Duration(rps))
		time.Sleep(time.Until(due))
		uid := hot + rng.IntN(users-hot)
		if (i+i/20*3)%10 < 3 {
			uid = rng.IntN(hot)
		}
		select {
		case guard <- struct{}{}:
		default:
			failed.Add(1)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-guard }()
			stream := i%20 < 16
			path := "/v1/chat/completions"
			body := fmt.Sprintf(`{"model":"small","messages":[{"role":"user","content":"hi"}],"max_tokens":64,"stream":%t}`, stream)
			switch i % 20 {
			case 18:
				path = "/v1/embeddings"
				body = `{"model":"embed","input":"hi"}`
			case 19:
				path = "/v1/agent/runs"
				body = `{"input":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`
			}
			req, err := http.NewRequest("POST", hosts[(i+i/20)%len(hosts)]+path, strings.NewReader(body))
			if err != nil {
				failed.Add(1)
				return
			}
			req.Header.Set("Authorization", "Bearer "+schema+strconv.Itoa(uid))
			req.Header.Set("Content-Type", "application/json")
			if i%20 == 19 {
				req.Header.Set("Idempotency-Key", "run-"+strconv.Itoa(i))
			}
			queue := time.Since(due)
			res, err := httpClient.Do(req)
			if err != nil {
				failed.Add(1)
				once.Do(func() { t.Log(err) })
				return
			}
			defer res.Body.Close()
			if stream && res.StatusCode == 200 {
				n := open.Add(1)
				defer open.Add(-1)
				for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
				}
				streamed.Add(1)
				queueLatency[min(queue.Milliseconds(), 60000)].Add(1)
				firstByte[min(time.Since(due).Milliseconds(), 60000)].Add(1)
			}
			data, err := io.ReadAll(io.LimitReader(res.Body, 128<<10))
			if err != nil || res.StatusCode/100 != 2 || stream && !strings.Contains(string(data), "[DONE]") {
				failed.Add(1)
				once.Do(func() { t.Logf("failure %s %d %.250s %v", path, res.StatusCode, data, err) })
			}
		}()
	}
	wg.Wait()
	percentile := func(hist *latencyBuckets, p int64) int {
		var seen int64
		for i := range hist {
			seen += hist[i].Load()
			if seen*100 >= streamed.Load()*p {
				return i
			}
		}
		return -1
	}
	var attempts, settled, requests, hotRequests int64
	var totalCost int64
	must(db.QueryRow(ctx, "SELECT count(*),count(*) FILTER (WHERE state='settled'),coalesce(sum(cost_micros),0) FROM gateway_attempts").Scan(&attempts, &settled, &totalCost))
	must(db.QueryRow(ctx, "SELECT count(*),count(*) FILTER (WHERE tenant_id='t0') FROM gateway_requests").Scan(&requests, &hotRequests))
	t.Logf("users=%d replicas=%d target_rps=%d seconds=%d duration=%s requests=%d hot=%d failed=%d peak_sse=%d sse_headers_p95_ms=%d p99_ms=%d attempts=%d settled=%d", users, replicas, rps, seconds, time.Since(start), requests, hotRequests, failed.Load(), peak.Load(), percentile(&firstByte, 95), percentile(&firstByte, 99), attempts, settled)
	t.Logf("generator_queue_p99_ms=%d handler_to_sse_headers_p95_ms=%d p99_ms=%d", percentile(&queueLatency, 99), percentile(&serverLatency, 95), percentile(&serverLatency, 99))
	var cost, used, reserved int64
	must(db.QueryRow(ctx, `SELECT coalesce(sum(a.cost_micros),0) FROM gateway_attempts a JOIN gateway_requests r ON a.request_id=r.id WHERE r.tenant_id='t0'`).Scan(&cost))
	must(db.QueryRow(ctx, `SELECT coalesce(sum(used),0),coalesce(sum(reserved),0) FROM gateway_accounts WHERE scope_type='tenant' AND scope_id='t0' AND metric='cost'`).Scan(&used, &reserved))
	if cost != used || (hotRequests > 0 && cost == 0) || reserved != 0 {
		t.Fatalf("hot tenant balance mismatch: costs=%d used=%d reserved=%d", cost, used, reserved)
	}
	t.Logf("hot_tenant_cost_micros=%d reserved=%d", cost, reserved)
	if cfg.Config.App.Analytics {
		finished := time.Now()
		for {
			var pending int64
			must(db.QueryRow(ctx, "SELECT count(*) FROM gateway_outbox").Scan(&pending))
			if pending == 0 {
				break
			}
			if time.Since(finished) > time.Minute {
				t.Fatalf("delivery stalled: %d pending", pending)
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Logf("warehouse_drain_ms=%d", time.Since(finished).Milliseconds())
		var quarantined int64
		must(db.QueryRow(ctx, "SELECT count(*) FROM gateway_outbox_quarantine").Scan(&quarantined))
		if quarantined != 0 {
			t.Fatalf("%d events missing from warehouse delivery", quarantined)
		}
		checkWarehouseTotals(t, schema+"p", requests, attempts, totalCost)
	}
	if failed.Load() > 0 || requests != int64(total) || attempts != int64(total+5*(total/20)) || settled != attempts {
		t.Fatal("response or accounting mismatch")
	}
	checkProcessing(t, &httpClient, hosts, schema+"0", requests)
}

type latencyBuckets [60001]atomic.Int64
type timedWriter struct {
	http.ResponseWriter
	start time.Time
	hist  *latencyBuckets
}

func (w *timedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *timedWriter) WriteHeader(code int) {
	if !w.start.IsZero() && code == 200 && strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
		w.hist[min(time.Since(w.start).Milliseconds(), 60000)].Add(1)
	}
	w.start = time.Time{}
	w.ResponseWriter.WriteHeader(code)
}
func (w *timedWriter) Flush() {
	if !w.start.IsZero() {
		w.WriteHeader(200)
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Count actual samples inside each SLO boundary instead of estimating a
// percentile from the time to first byte (which includes the provider).
func checkProcessing(t *testing.T, client *http.Client, hosts []string, key string, requests int64) {
	t.Helper()
	const prefix = "route_mind_gateway_processing_seconds"
	names := []string{prefix + "_count", prefix + `_bucket{le="0.05"}`, prefix + `_bucket{le="0.15"}`}
	var totals [3]int64
	for _, host := range hosts {
		req, err := http.NewRequest(http.MethodGet, host+"/metrics", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("metrics status=%d err=%v", resp.StatusCode, err)
		}
		metrics := string(body)
		for i, name := range names {
			_, tail, ok := strings.Cut(metrics, "\n"+name+" ")
			value, _, _ := strings.Cut(tail, "\n")
			n, err := strconv.ParseInt(value, 10, 64)
			if !ok || err != nil {
				t.Fatalf("missing metric %s", name)
			}
			totals[i] += n
		}
	}
	if totals[0] != requests {
		t.Fatalf("processing samples %d, expected %d", totals[0], requests)
	}
	t.Logf("processing_samples=%d within_50_ms=%d within_150_ms=%d", totals[0], totals[1], totals[2])
}

// Each run uses unique project IDs, so previous and concurrent deliveries
// cannot hide missing events or inflate the counts checked here.
func checkWarehouseTotals(t *testing.T, prefix string, requests, attempts, cost int64) {
	t.Helper()
	query := `SELECT sum(requests),sum(successes),sum(attempts),sum(cost) FROM route_mind_facts FINAL WHERE startsWith(project_id,{prefix:String}) FORMAT TabSeparated`
	endpoint := os.Getenv("TEST_CLICKHOUSE_URL") + "?param_prefix=" + url.QueryEscape(prefix) + "&wait_end_of_query=1"
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(query))
	if err != nil {
		t.Fatal(err)
	}
	user := os.Getenv("TEST_CLICKHOUSE_USER")
	if user == "" {
		user = "default"
	}
	req.SetBasicAuth(user, os.Getenv("TEST_CLICKHOUSE_PASSWORD"))
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var r, s, a, c int64
	_, err = fmt.Fscan(io.LimitReader(resp.Body, 1024), &r, &s, &a, &c)
	if resp.StatusCode != http.StatusOK || err != nil || resp.Header.Get("X-ClickHouse-Exception-Code") != "" {
		t.Fatalf("warehouse totals status=%d error=%v", resp.StatusCode, err)
	}
	t.Logf("warehouse_requests=%d successes=%d attempts=%d cost_micros=%d", r, s, a, c)
	if r != requests || s != requests || a != attempts || c != cost {
		t.Fatalf("warehouse mismatch, expected %d requests and successes, %d attempts and %d cost", requests, attempts, cost)
	}
}
