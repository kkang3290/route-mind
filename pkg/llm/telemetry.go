package llm

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strconv"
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
	if e != nil || len(b) != 16 || id == "00000000000000000000000000000000" {
		return NewAttemptID()
	}
	return id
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
func (g *Gateway) WritePrometheus(w io.Writer) {
	g.mu.Lock()
	snapshot := make(map[metricLabels]attemptTelemetry, len(g.telemetry))
	for k, v := range g.telemetry {
		snapshot[k] = v
	}
	g.mu.Unlock()
	keys := make([]metricLabels, 0, len(snapshot))
	for k := range snapshot {
		keys = append(keys, k)
	}
	label := func(k metricLabels) string {
		return "model=" + strconv.Quote(k.Model) + ",deployment=" + strconv.Quote(k.Deployment) + ",phase=" + strconv.Quote(k.Phase) + ",error=" + strconv.Quote(k.Error)
	}
	sort.Slice(keys, func(i, j int) bool { return label(keys[i]) < label(keys[j]) })
	for _, k := range keys {
		v := snapshot[k]
		labels := label(k)
		_, _ = fmt.Fprintf(w, "route_mind_dispatch_rejections_total{%s} %d\n", labels, v.Rejections)
		for _, h := range []struct {
			name  string
			value histogram
		}{{"route_mind_attempt_duration_seconds", v.Duration}, {"route_mind_attempt_first_token_seconds", v.FirstToken}} {
			for i, b := range durationBounds {
				_, _ = fmt.Fprintf(w, "%s_bucket{%s,le=%q} %d\n", h.name, labels, strconv.FormatFloat(b, 'g', -1, 64), h.value.Buckets[i])
			}
			_, _ = fmt.Fprintf(w, "%s_bucket{%s,le=\"+Inf\"} %d\n%s_count{%s} %d\n%s_sum{%s} %g\n", h.name, labels, h.value.Count, h.name, labels, h.value.Count, h.name, labels, h.value.Sum)
		}
		_, _ = fmt.Fprintf(w, "route_mind_attempt_cancellations_total{%s} %d\nroute_mind_attempt_stream_interruptions_total{%s} %d\nroute_mind_output_rate_tokens_total{%s} %d\nroute_mind_output_rate_seconds_total{%s} %g\n", labels, v.Cancelled, labels, v.Interrupted, labels, v.OutputTokens, labels, v.OutputSeconds)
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
