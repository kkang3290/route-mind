package observability

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
)

func TestPrivateMetrics(t *testing.T) {
	t.Setenv("METRICS_ADDRESS", "127.0.0.1:0")
	t.Setenv("METRICS_TOKEN", "short")
	if _, e := Listen(http.NotFoundHandler()); e == nil {
		t.Fatal("accepted weak token")
	}
	token := strings.Repeat("x", 32)
	t.Setenv("METRICS_TOKEN", token)
	h := new(Histogram)
	h.Observe(12 * time.Millisecond)
	h.Observe(time.Second)
	s, err := Listen(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Write(w, "latency"); Process(w) }))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, test := range []struct {
		path, token string
		want        int
	}{{"/metrics", "", 401}, {"/metrics", "wrong", 401}, {"/admin", token, 404}, {"/metrics", token, 200}} {
		req, e := http.NewRequest("GET", "http://"+s.Addr+test.path, nil)
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Authorization", "Bearer "+test.token)
		res, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != test.want {
			t.Fatal(res.StatusCode)
		}
		if test.want == 200 {
			for _, expected := range []string{`latency_bucket{le="0.025"} 1`, "latency_count 2", "route_mind_heap_bytes"} {
				if !strings.Contains(string(body), expected) {
					t.Fatal(expected)
				}
			}
		}
	}
}

func TestOTLPBatchFlush(t *testing.T) {
	var received atomic.Bool
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/v1/traces" && strings.Contains(string(body), "route-mind-worker") && strings.Contains(string(body), "analytics.deliver") {
			received.Store(true)
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	previous := otel.GetTracerProvider()
	defer otel.SetTracerProvider(previous)
	stop, e := Init(t.Context(), "worker")
	if e != nil {
		t.Fatal(e)
	}
	_, span := otel.Tracer("route-mind").Start(t.Context(), "analytics.deliver")
	span.End()
	stop()
	if !received.Load() {
		t.Fatal("missing OTLP payload")
	}
}
