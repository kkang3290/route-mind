//go:build integration && browser && console

package app_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kkang3290/route-mind/internal/app"
	"github.com/kkang3290/route-mind/internal/config"
	"github.com/kkang3290/route-mind/internal/demo"
	"github.com/kkang3290/route-mind/internal/migration"
	"github.com/kkang3290/route-mind/internal/testutil"
)

// This starts the actual application with real PostgreSQL and sockets. Only the
// external model service is a local deterministic mock; no admin API is mocked.
func TestConsoleBrowserAgainstRealManagedApplication(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	dsn, pool, schema := testutil.Database(t)
	migr, e := migration.Open(ctx, dsn, migration.Options{Schema: schema})
	if e != nil {
		t.Fatal(e)
	}
	defer migr.Close()
	if e = migr.Up(ctx); e != nil {
		t.Fatal(e)
	}
	var calls atomic.Int64
	mockHandler := demo.Handler()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_stats" {
			_ = json.NewEncoder(w).Encode(map[string]int64{"calls": calls.Load()})
			return
		}
		if r.Method == "POST" {
			calls.Add(1)
			data, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			r.Body = io.NopCloser(strings.NewReader(string(data)))
			var input struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(data, &input)
			if input.Model == "mock-fail" {
				w.WriteHeader(503)
				return
			}
		}
		mockHandler.ServeHTTP(w, r)
	}))
	defer mock.Close()
	listen, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	second, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		listen.Close()
		t.Fatal(e)
	}
	root, e := filepath.Abs("../..")
	if e != nil {
		t.Fatal(e)
	}
	sample, e := os.ReadFile(filepath.Join(root, "configs/config.yaml"))
	if e != nil {
		t.Fatal(e)
	}
	text := strings.ReplaceAll(string(sample), "127.0.0.1:18081", strings.TrimPrefix(mock.URL, "http://"))
	text = strings.ReplaceAll(text, "127.0.0.1:8000", listen.Addr().String())
	text = strings.ReplaceAll(text, "schema: public", "schema: "+schema)
	text = strings.ReplaceAll(text, "rate_per_minute: 60", "rate_per_minute: 100000")
	text = strings.ReplaceAll(text, "burst: 10", "burst: 100")
	origin := "http://" + listen.Addr().String()
	text += "\nadmin:\n  enabled: true\n  origin: " + origin + "\n  key_env: E2E_ADMIN\n  allow_insecure_local: true\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	if e = os.WriteFile(path, []byte(text), 0600); e != nil {
		t.Fatal(e)
	}
	adminKey := "browser-admin-disposable-" + schema
	env := func(name string) string {
		switch name {
		case "DATABASE_URL":
			return dsn
		case "GATEWAY_API_KEY":
			return "browser-inference-" + schema
		case "MOCK_API_KEY":
			return "local-mock-only"
		case "E2E_ADMIN":
			return adminKey
		}
		return ""
	}
	cfg, e := config.Load(path, env)
	if e != nil {
		t.Fatal(e)
	}
	if e = app.Bootstrap(ctx, cfg); e != nil {
		t.Fatal(e)
	}
	runtime, e := app.Open(ctx, cfg, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
	replica, e := app.Open(ctx, cfg, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer replica.Close()
	go runtime.HTTP.Server.Serve(listen)
	go replica.HTTP.Server.Serve(second)
	defer runtime.HTTP.Server.Close()
	defer replica.HTTP.Server.Close()
	command := exec.CommandContext(ctx, "npm", "--prefix", "web", "run", "test:e2e")
	command.Dir = root
	command.Env = append(os.Environ(), "RM_E2E_BASE="+origin, "RM_E2E_SECOND=http://"+second.Addr().String(), "RM_E2E_ADMIN="+adminKey, "RM_E2E_MOCK="+mock.URL)
	if output, e := command.CombinedOutput(); e != nil {
		t.Fatalf("browser validation: %v\n%s", e, output)
	} else {
		t.Log(string(output))
	}
	var attempts int64
	if e = pool.QueryRow(ctx, "SELECT count(*) FROM "+schema+".gateway_attempts").Scan(&attempts); e != nil {
		t.Fatal(e)
	}
	if attempts != calls.Load() || attempts < 5 {
		t.Fatalf("browser flow bypassed persistent accounting: attempts=%d mock_calls=%d", attempts, calls.Load())
	}
}
