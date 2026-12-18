// Package observability exports content-free spans and bounded process metrics.
package observability

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"runtime/metrics"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdk "go.opentelemetry.io/otel/sdk/trace"
)

func Init(ctx context.Context, role string) (func(), error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") == "" {
		return func() {}, nil
	}
	exporter, e := otlptracehttp.New(ctx)
	if e != nil {
		return nil, e
	}
	if role == "" {
		role = "all"
	}
	provider := sdk.NewTracerProvider(sdk.WithBatcher(exporter, sdk.WithMaxQueueSize(8192)), sdk.WithResource(resource.NewSchemaless(attribute.String("service.name", "route-mind-"+role))))
	otel.SetTracerProvider(provider)
	return func() {
		c, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		_ = provider.Shutdown(c)
	}, nil
}

func Listen(handler http.Handler) (*http.Server, error) {
	address, token := os.Getenv("METRICS_ADDRESS"), os.Getenv("METRICS_TOKEN")
	if address == "" {
		return nil, nil
	}
	if len(token) < 32 {
		return nil, errors.New("METRICS_TOKEN requires at least 32 bytes")
	}
	l, e := net.Listen("tcp", address)
	if e != nil {
		return nil, e
	}
	secret := sha256.Sum256([]byte("Bearer " + token))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		actual := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if subtle.ConstantTimeCompare(actual[:], secret[:]) != 1 {
			w.WriteHeader(401)
			return
		}
		handler.ServeHTTP(w, r)
	})
	srv := &http.Server{Addr: l.Addr().String(), Handler: mux, ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 8 * time.Second, IdleTimeout: 30 * time.Second}
	go func() { _ = srv.Serve(l) }()
	return srv, nil
}

var buckets = []float64{.001, .005, .01, .025, .05, .1, .15, .25, .5, 1, 2, 5, 10, 30, 60, 180}

type Histogram struct {
	counts [17]atomic.Uint64
	ns     atomic.Uint64
}

func (h *Histogram) Observe(d time.Duration) {
	if d < 0 {
		d = 0
	}
	h.ns.Add(uint64(d))
	i := 0
	for i < len(buckets) && d.Seconds() > buckets[i] {
		i++
	}
	h.counts[i].Add(1)
}
func (h *Histogram) Write(w io.Writer, name string) {
	fmt.Fprintf(w, "# TYPE %s histogram\n", name)
	var count uint64
	for i, b := range buckets {
		count += h.counts[i].Load()
		fmt.Fprintf(w, "%s_bucket{le=\"%g\"} %d\n", name, b, count)
	}
	count += h.counts[len(buckets)].Load()
	fmt.Fprintf(w, "%s_bucket{le=\"+Inf\"} %d\n%s_count %d\n%s_sum %g\n", name, count, name, count, name, float64(h.ns.Load())/1e9)
}
func Process(w io.Writer) {
	samples := []metrics.Sample{
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/gc/cycles/total:gc-cycles"},
	}
	metrics.Read(samples)
	var heapBytes, gcCycles uint64
	if samples[0].Value.Kind() == metrics.KindUint64 {
		heapBytes = samples[0].Value.Uint64()
	}
	if samples[1].Value.Kind() == metrics.KindUint64 {
		gcCycles = samples[1].Value.Uint64()
	}
	fmt.Fprintf(w, "# TYPE route_mind_go_goroutines gauge\nroute_mind_go_goroutines %d\n# TYPE route_mind_heap_bytes gauge\nroute_mind_heap_bytes %d\n# TYPE route_mind_gc_cycles_total counter\nroute_mind_gc_cycles_total %d\n", runtime.NumGoroutine(), heapBytes, gcCycles)
}
