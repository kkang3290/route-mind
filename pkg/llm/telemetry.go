package llm

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AttemptTrace is a content-free span observation. Trace callbacks must not
// perform unbounded work. A callback cannot change accounting or execution.
type AttemptTrace struct {
	TraceID, SpanID, RequestID, AttemptID, Model, Deployment, Provider, Resource, Phase, ErrorCode, UpstreamRequestID string
	Duration, FirstToken                                                                                              time.Duration
	Dispatched, UsageKnown, DeliveryFailed                                                                            bool
}
type spanKey struct{}
type outboundSpan struct{ trace, span, flags string }

// TraceParent returns only gateway-generated W3C identifiers, never client input.
func TraceParent(ctx context.Context) string {
	v, _ := ctx.Value(spanKey{}).(outboundSpan)
	if v.trace == "" {
		return ""
	}
	return "00-" + v.trace + "-" + v.span + "-" + v.flags
}
func traceID(id string) string {
	b, e := hex.DecodeString(id)
	if e != nil || len(b) != 16 {
		return NewAttemptID()
	}
	lower := hex.EncodeToString(b)
	if lower == "00000000000000000000000000000000" {
		return NewAttemptID()
	}
	return lower
}

type metricLabels struct{ Model, Deployment, Phase, Error string }
type histogram struct {
	Buckets [12]uint64
	Count   uint64
	Sum     float64
}

var durationBounds = [12]float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 15, 60}

func (h *histogram) observe(value float64) {
	h.Count++
	h.Sum += value
	for i, b := range durationBounds {
		if value <= b {
			h.Buckets[i]++
		}
	}
}

type attemptTelemetry struct {
	Duration, FirstToken   histogram
	OutputTokens           int64
	OutputSeconds          float64
	Cancelled, Interrupted uint64
	Rejections             uint64
}

func telemetryError(err error) string {
	if err == nil {
		return "none"
	}
	e := AsError(err)
	switch e.Code {
	case "cancelled", "deadline_exceeded", "circuit_open", "overloaded", "rate_limited", "storage_unavailable", "conflict", "budget_exhausted", "coordination_unavailable", "coordination_lease_lost", "permission_denied", "invalid_response", "model_refusal":
		return e.Code
	}
	if e.Control {
		return "control"
	}
	if e.Status == 429 {
		return "rate_limited"
	}
	return "upstream"
}

// telemetryLabels must be called under g.mu. Both dispatched and refused
// operations share the same hard cardinality bound across config revisions.
func (g *Gateway) telemetryLabels(labels metricLabels) metricLabels {
	if g.telemetry == nil {
		g.telemetry = map[metricLabels]attemptTelemetry{}
	}
	if _, ok := g.telemetry[labels]; !ok && len(g.telemetry) >= 256 {
		return metricLabels{"__other__", "__other__", "other", "other"}
	}
	return labels
}

func (g *Gateway) observeRejection(model, deployment, phase string, err error) {
	if phase == "" {
		phase = "direct"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	labels := g.telemetryLabels(metricLabels{model, deployment, phase, telemetryError(err)})
	v := g.telemetry[labels]
	v.Rejections++
	g.telemetry[labels] = v
}

func (g *Gateway) observeAttempt(ctx context.Context, s AttemptTrace, u Usage, err error) {
	g.mu.Lock()
	labels := g.telemetryLabels(metricLabels{s.Model, s.Deployment, s.Phase, telemetryError(err)})
	v := g.telemetry[labels]
	v.Duration.observe(s.Duration.Seconds())
	if s.FirstToken > 0 {
		v.FirstToken.observe(s.FirstToken.Seconds())
	}
	if u.Known && u.OutputTokens > 0 {
		v.OutputTokens += u.OutputTokens
		v.OutputSeconds += s.Duration.Seconds()
	}
	if AsError(err).Code == "cancelled" {
		v.Cancelled++
	}
	if s.DeliveryFailed {
		v.Interrupted++
	}
	g.telemetry[labels] = v
	g.mu.Unlock()
	if callback := g.options.Trace; callback != nil {
		func() { defer func() { _ = recover() }(); callback(ctx, s) }()
	}
}
func promLabelValue(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}
func (g *Gateway) WritePrometheus(w io.Writer) {
	g.mu.Lock()
	snapshot := make(map[metricLabels]attemptTelemetry, len(g.telemetry))
	for k, v := range g.telemetry {
		snapshot[k] = v
	}
	g.mu.Unlock()
	if len(snapshot) == 0 {
		return
	}
	keys := make([]metricLabels, 0, len(snapshot))
	for k := range snapshot {
		keys = append(keys, k)
	}
	label := func(k metricLabels) string {
		return "model=" + promLabelValue(k.Model) + ",deployment=" + promLabelValue(k.Deployment) + ",phase=" + promLabelValue(k.Phase) + ",error=" + promLabelValue(k.Error)
	}
	sort.Slice(keys, func(i, j int) bool { return label(keys[i]) < label(keys[j]) })
	encoded := make([]string, len(keys))
	for i, k := range keys {
		encoded[i] = label(k)
	}
	_, _ = io.WriteString(w, "# TYPE route_mind_dispatch_rejections_total counter\n")
	for i, k := range keys {
		_, _ = fmt.Fprintf(w, "route_mind_dispatch_rejections_total{%s} %d\n", encoded[i], snapshot[k].Rejections)
	}
	writeHistogram := func(name string, get func(attemptTelemetry) histogram) {
		_, _ = fmt.Fprintf(w, "# TYPE %s histogram\n", name)
		for i, k := range keys {
			h := get(snapshot[k])
			for j, b := range durationBounds {
				_, _ = fmt.Fprintf(w, "%s_bucket{%s,le=%q} %d\n", name, encoded[i], strconv.FormatFloat(b, 'g', -1, 64), h.Buckets[j])
			}
			_, _ = fmt.Fprintf(w, "%s_bucket{%s,le=\"+Inf\"} %d\n%s_count{%s} %d\n%s_sum{%s} %g\n", name, encoded[i], h.Count, name, encoded[i], h.Count, name, encoded[i], h.Sum)
		}
	}
	writeHistogram("route_mind_attempt_duration_seconds", func(v attemptTelemetry) histogram { return v.Duration })
	writeHistogram("route_mind_attempt_first_token_seconds", func(v attemptTelemetry) histogram { return v.FirstToken })
	_, _ = io.WriteString(w, "# TYPE route_mind_attempt_cancellations_total counter\n")
	for i, k := range keys {
		_, _ = fmt.Fprintf(w, "route_mind_attempt_cancellations_total{%s} %d\n", encoded[i], snapshot[k].Cancelled)
	}
	_, _ = io.WriteString(w, "# TYPE route_mind_attempt_stream_interruptions_total counter\n")
	for i, k := range keys {
		_, _ = fmt.Fprintf(w, "route_mind_attempt_stream_interruptions_total{%s} %d\n", encoded[i], snapshot[k].Interrupted)
	}
	_, _ = io.WriteString(w, "# TYPE route_mind_output_rate_tokens_total counter\n")
	for i, k := range keys {
		_, _ = fmt.Fprintf(w, "route_mind_output_rate_tokens_total{%s} %d\n", encoded[i], snapshot[k].OutputTokens)
	}
	_, _ = io.WriteString(w, "# TYPE route_mind_output_rate_seconds_total counter\n")
	for i, k := range keys {
		_, _ = fmt.Fprintf(w, "route_mind_output_rate_seconds_total{%s} %g\n", encoded[i], snapshot[k].OutputSeconds)
	}
}

// ProviderClock measures the union of time inside provider invocations for a
// request, including streaming callbacks. Parallel calls cannot double-count.
type ProviderClock struct {
	mu      sync.Mutex
	active  int
	started time.Time
	elapsed time.Duration
	failed  bool
}
type providerClockKey struct{}

func WithProviderClock(ctx context.Context) (context.Context, *ProviderClock) {
	c := new(ProviderClock)
	return context.WithValue(ctx, providerClockKey{}, c), c
}
func (c *ProviderClock) start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == 0 {
		c.started = time.Now()
	}
	c.active++
}
func (c *ProviderClock) finish(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed = err != nil
	c.active--
	if c.active == 0 {
		c.elapsed += time.Since(c.started)
	}
}
func (c *ProviderClock) Snapshot() (elapsed time.Duration, lastFailed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elapsed = c.elapsed
	if c.active > 0 {
		elapsed += time.Since(c.started)
	}
	return elapsed, c.failed
}
