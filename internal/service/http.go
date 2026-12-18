// Package service owns the northbound HTTP boundary, not the model orchestration.
package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kkang3290/route-mind/internal/biz"
	"github.com/kkang3290/route-mind/internal/config"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/observability"
	"github.com/kkang3290/route-mind/internal/reliability"
	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/protocol"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type Credential struct {
	config.Principal
	Key string
}
type Options struct {
	ExposeMetrics       func(http.Handler)
	RuntimeMetrics      func(io.Writer)
	PrivateMetrics      bool
	Role                string
	Console             http.Handler
	Admin               *AdminOptions
	Managed             ManagedAdmission
	Resolve             func(context.Context, cp.State) (Dependencies, error)
	Admission           reliability.Admission
	CoordinationMetrics func(io.Writer)
	Server              config.Server
	Principals          []Credential
	Logger              *slog.Logger
}
type Dependencies = biz.Application
type Handler struct {
	outcomes                                                  [len(outcomeLabels)]atomic.Uint64
	processing, ttft                                          observability.Histogram
	duration, admit                                           observability.Histogram
	serverErrors, denials, streams                            atomic.Int64
	admin                                                     http.Handler
	options                                                   Options
	app                                                       Dependencies
	mux                                                       *http.ServeMux
	slots                                                     chan struct{}
	admission, metricsAdmission                               reliability.Admission
	requests, failures, elapsed, firstTokens, firstTokenNanos atomic.Int64
}
type principalKey struct{}
type responseWriter struct {
	http.ResponseWriter
	status                      int
	ioMu                        sync.Mutex
	requestContext              context.Context
	streamActive                bool
	interrupted, deliveryFailed bool
}

func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *responseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *responseWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	n, err := w.ResponseWriter.Write(b)
	if err != nil || n != len(b) {
		w.deliveryFailed = true
	}
	return n, err
}
func New(o Options, a Dependencies) (http.Handler, error) {
	if a.Catalog == nil || a.Gateway == nil || a.Engine == nil && (!a.GatewayOnly || a.Store != nil) {
		return nil, llm.Invalid("catalog and gateway are required; agent execution requires an engine")
	}
	if o.Server.MaxConcurrent <= 0 {
		o.Server.MaxConcurrent = 32
	}
	if o.Server.PerPrincipalConcurrent <= 0 {
		o.Server.PerPrincipalConcurrent = min(4, o.Server.MaxConcurrent)
	}
	if o.Server.MaxBodyBytes <= 0 {
		o.Server.MaxBodyBytes = 1 << 20
	}
	if o.Server.RequestSeconds <= 0 {
		o.Server.RequestSeconds = 180
	}
	if o.Server.WriteSeconds <= 0 {
		o.Server.WriteSeconds = 15
	}
	if o.Server.RatePerMinute <= 0 {
		o.Server.RatePerMinute = 60
	}
	if o.Server.Burst <= 0 {
		o.Server.Burst = 10
	}
	if o.Server.AllowInsecureLocal {
		host, _, e := net.SplitHostPort(o.Server.Address)
		ip := net.ParseIP(host)
		if e != nil || ip == nil || !ip.IsLoopback() {
			return nil, llm.Invalid("unauthenticated mode requires literal loopback listening")
		}
	}
	if len(o.Principals) == 0 && !o.Server.AllowInsecureLocal && o.Managed == nil {
		return nil, llm.Invalid("API authentication is required")
	}
	keys := map[string]bool{}
	ids := map[string]bool{}
	for _, p := range o.Principals {
		if p.ID == "" || p.Key == "" || keys[p.Key] || ids[p.ID] {
			return nil, llm.Invalid("invalid or ambiguous API credentials")
		}
		keys[p.Key] = true
		ids[p.ID] = true
	}
	a.Policy.Limits = agent.NormalizeLimits(a.Policy.Limits)
	local, err := reliability.NewLocalAdmission(o.Server.MaxConcurrent, o.Server.PerPrincipalConcurrent, o.Server.RatePerMinute, o.Server.Burst)
	if err != nil {
		return nil, err
	}
	backend := o.Admission
	if backend == nil {
		backend = local
	}
	localSlots := o.Server.MaxConcurrent
	if o.Server.LocalConcurrent > 0 {
		localSlots = o.Server.LocalConcurrent
	}
	h := &Handler{options: o, app: a, mux: http.NewServeMux(), slots: make(chan struct{}, localSlots), admission: backend, metricsAdmission: local}
	if o.Admin != nil {
		h.admin, err = NewAdmin(*o.Admin)
		if err != nil {
			return nil, err
		}
	}
	h.mux.HandleFunc("/v1/chat/completions", h.compat("openai"))
	h.mux.HandleFunc("/v1/messages", h.compat("anthropic"))
	h.mux.HandleFunc("/v1/embeddings", h.embeddings)
	h.mux.HandleFunc("/v1/models", h.models)
	h.mux.HandleFunc("/v1/agent/runs", h.createRun)
	h.mux.HandleFunc("/v1/agent/runs/", h.runResource)
	if o.ExposeMetrics != nil {
		o.ExposeMetrics(http.HandlerFunc(h.metrics))
	}
	if !o.PrivateMetrics {
		h.mux.HandleFunc("/metrics", h.metrics)
	}
	h.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, format(r), llm.Failure("not_found", "route not found", 404))
	})
	return h, nil
}
func format(r *http.Request) string {
	if r.URL.Path == "/v1/messages" {
		return "anthropic"
	}
	return "openai"
}
func route(r *http.Request) string {
	if strings.HasPrefix(r.URL.Path, "/v1/agent/runs/") {
		return "/v1/agent/runs/{id}"
	}
	if strings.HasPrefix(r.URL.Path, "/admin/api/v1/") {
		tail := strings.TrimPrefix(r.URL.Path, "/admin/api/v1/")
		seg, _, _ := strings.Cut(tail, "/")
		switch seg {
		case "auth", "state", "provider-connections", "quota-resources", "models", "deployments", "prices", "instances", "tenants", "projects", "principals", "keys", "policies", "config-revisions", "requests", "attempts", "usage", "audit-events", "me", "groups", "roles", "users", "analytics", "reports":
			return "/admin/api/v1/" + seg
		}
		return "/admin/api/v1/other"
	}
	if r.URL.Path == "/admin" || strings.HasPrefix(r.URL.Path, "/admin/") {
		return "/admin/"
	}
	switch r.URL.Path {
	case "/healthz", "/readyz", "/metrics", "/v1/models", "/v1/embeddings", "/v1/messages", "/v1/chat/completions", "/v1/agent/runs":
		return r.URL.Path
	}
	return "unmatched"
}
func (h *Handler) ServeHTTP(raw http.ResponseWriter, r *http.Request) {
	w := &responseWriter{ResponseWriter: raw}
	start := time.Now()
	traceCtx, span := otel.Tracer("route-mind").Start(r.Context(), route(r), trace.WithSpanKind(trace.SpanKindServer))
	defer span.End()
	var provider *llm.ProviderClock
	if isInference(r) && h.options.Role != "admin" && h.options.Role != "worker" {
		traceCtx, provider = llm.WithProviderClock(traceCtx)
	}
	r = r.WithContext(traceCtx)
	w.Header().Set("X-Request-ID", agent.NewID())
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	w.Header().Set("Cache-Control", "no-store")
	if r.TLS != nil {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
	defer func() {
		if rec := recover(); rec != nil {
			w.interrupted = true
			if h.options.Logger != nil {
				h.options.Logger.Error("http_panic", "request_id", w.Header().Get("X-Request-ID"), "route", route(r), "panic_type", fmt.Sprintf("%T", rec))
			}
			if w.status == 0 {
				writeError(w, format(r), llm.Failure("internal_error", "internal error", 500))
			} else if strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
				_ = writeTerminalSSEError(w, format(r), format(r) != "openai", llm.Failure("internal_error", "stream interrupted", 500))
			}
		}
		span.SetAttributes(attribute.Int("http.response.status_code", w.status), attribute.String("request.id", w.Header().Get("X-Request-ID")))
		outcome := ""
		if provider != nil {
			elapsed, failed := provider.Snapshot()
			idx := inferenceOutcome(w, traceCtx.Err(), failed)
			h.outcomes[idx].Add(1)
			outcome = outcomeLabels[idx]
			if idx != rejected && idx != cancelled {
				h.processing.Observe(max(0, time.Since(start)-elapsed))
			}
			span.SetAttributes(attribute.String("inference.outcome", outcome))
			if idx == gatewayFailed || idx == upstreamFailed || idx == deliveryFailed {
				span.SetStatus(codes.Error, outcome)
			}
		}
		if w.status >= 500 {
			h.serverErrors.Add(1)
			span.SetStatus(codes.Error, "gateway error")
		}
		if w.status == 429 {
			h.denials.Add(1)
		}
		h.duration.Observe(time.Since(start))
		h.requests.Add(1)
		h.elapsed.Add(time.Since(start).Nanoseconds())
		if w.status >= 400 {
			h.failures.Add(1)
		}
		if h.options.Logger != nil {
			h.options.Logger.Info("http_request", "trace_id", span.SpanContext().TraceID().String(), "request_id", w.Header().Get("X-Request-ID"), "method", r.Method, "route", route(r), "inference_outcome", outcome, "status", w.status, "duration_ms", time.Since(start).Milliseconds())
		}
	}()
	if strings.HasPrefix(r.URL.Path, "/admin/api/") {
		if h.admin == nil {
			writeError(w, "openai", llm.Failure("not_enabled", "administration is not enabled", 404))
		} else {
			h.admin.ServeHTTP(w, r)
		}
		return
	}
	if r.URL.Path == "/admin" || strings.HasPrefix(r.URL.Path, "/admin/") {
		if h.admin == nil || h.options.Console == nil {
			writeError(w, "openai", llm.Failure("not_enabled", "console is not enabled", 404))
			return
		}
		if ah, ok := h.admin.(*adminHandler); ok {
			if !strings.EqualFold(r.Host, ah.host) {
				writeError(w, "openai", llm.Failure("permission_denied", "admin host does not match canonical origin", 403))
				return
			}
			if ah.secure {
				w.Header().Set("Strict-Transport-Security", "max-age=31536000")
			}
			select {
			case ah.slots <- struct{}{}:
				defer func() { <-ah.slots }()
			default:
				writeError(w, "openai", llm.Failure("overloaded", "admin capacity reached", 503))
				return
			}
		}
		if r.URL.Path == "/admin" {
			http.Redirect(w, r, "/admin/", http.StatusTemporaryRedirect)
			return
		}
		h.options.Console.ServeHTTP(w, r)
		return
	}
	if r.URL.Path == "/metrics" && !h.options.PrivateMetrics {
		if token := os.Getenv("METRICS_TOKEN"); token != "" {
			if !method(w, r, "GET") {
				return
			}
			want := sha256.Sum256([]byte("Bearer " + token))
			actual := sha256.Sum256([]byte(r.Header.Get("Authorization")))
			if subtle.ConstantTimeCompare(actual[:], want[:]) != 1 {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeError(w, "openai", llm.Failure("unauthorized", "valid metrics bearer token required", 401))
				return
			}
			h.metrics(w, r)
			return
		}
	}
	if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
		if !method(w, r, "GET") {
			return
		}
		if r.URL.Path == "/readyz" && h.app.Ready != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if e := h.app.Ready(ctx); e != nil {
				writeError(w, format(r), llm.Failure("not_ready", "service dependencies unavailable or incompatible", 503))
				return
			}
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
		return
	}
	if (h.options.Role == "admin" || h.options.Role == "worker") && r.URL.Path != "/metrics" {
		writeError(w, "openai", llm.Failure("not_found", "route unavailable", 404))
		return
	}
	select {
	case h.slots <- struct{}{}:
	default:
		writeError(w, format(r), &llm.Error{Control: true, Code: "overloaded", Message: "local request capacity reached", Status: 503, RetryAfter: "1"})
		return
	}
	defer func() { <-h.slots }()
	var p config.Principal
	var e error
	if h.options.Managed != nil {
		r, p, e = h.managedContext(r)
	} else {
		p, e = h.authenticate(r)
	}
	if e != nil {
		if llm.AsError(e).Status == 401 {
			w.Header().Set("WWW-Authenticate", "Bearer")
		}
		writeError(w, format(r), e)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(h.options.Server.RequestSeconds)*time.Second)
	defer cancel()
	backend := h.admission
	if r.URL.Path == "/metrics" {
		backend = h.metricsAdmission
	}
	permit, e := backend.Acquire(ctx, p.ID)
	if e != nil {
		writeError(w, format(r), e)
		return
	}
	defer func() {
		if err := permit.Complete(llm.AttemptOutcome{Kind: llm.OutcomeNeutral}); err != nil && h.options.Logger != nil {
			h.options.Logger.Warn("request_lease_release_failed", "code", llm.AsError(err).Code)
		}
	}()
	ctx = context.WithValue(permit.Context(), principalKey{}, p)
	r = r.WithContext(ctx)
	if h.options.Managed != nil {
		w.Header().Set("X-Request-ID", llm.Metadata(ctx).RequestID)
	} else {
		ctx = context.WithValue(ctx, recordKey{}, &requestRecord{})
	}
	r = r.WithContext(ctx)
	defer func() {
		rec, _ := ctx.Value(recordKey{}).(*requestRecord)
		if rec != nil && rec.started && !rec.ended {
			cause := rec.failure
			if cause == nil {
				cause = llm.Failure("request_interrupted", "request did not complete", 500)
			}
			_ = h.endInference(r, cause)
		}
	}()
	w.requestContext = ctx
	if deadline, ok := ctx.Deadline(); ok {
		_ = http.NewResponseController(w).SetReadDeadline(deadline)
	}
	interrupted := make(chan struct{})
	stopInterrupt := context.AfterFunc(ctx, func() { defer close(interrupted); w.interruptIO() })
	defer func() {
		if !stopInterrupt() {
			<-interrupted
		}
	}()
	h.admit.Observe(time.Since(start))
	h.mux.ServeHTTP(w, r.WithContext(ctx))
}
func (h *Handler) authenticate(r *http.Request) (config.Principal, error) {
	key, e := bearerKey(r)
	if e != nil {
		return config.Principal{}, e
	}
	if key != "" && len(key) <= 8192 {
		digest := sha256.Sum256([]byte(key))
		for _, p := range h.options.Principals {
			want := sha256.Sum256([]byte(p.Key))
			if subtle.ConstantTimeCompare(want[:], digest[:]) == 1 {
				return p.Principal, nil
			}
		}
	}
	if key == "" && len(r.Header.Values("Authorization")) == 0 && len(r.Header.Values("x-api-key")) == 0 && h.options.Server.AllowInsecureLocal {
		return config.Principal{ID: "local-development", AllowAgent: !h.app.GatewayOnly, Models: h.app.Policy.Models, Providers: h.app.Policy.Providers}, nil
	}
	return config.Principal{}, llm.Failure("unauthorized", "missing or invalid API credential", 401)
}

// interruptIO and SetWriteDeadline serialize deadline changes, not the
// potentially blocking Write itself. A cancelled stream cannot extend its own
// deadline again, and an unread request can still receive a JSON 503 response.
func (w *responseWriter) interruptIO() {
	w.ioMu.Lock()
	defer w.ioMu.Unlock()
	rc := http.NewResponseController(w.ResponseWriter)
	_ = rc.SetReadDeadline(time.Now())
	if w.streamActive {
		_ = rc.SetWriteDeadline(time.Now())
	}
}
func (w *responseWriter) SetWriteDeadline(deadline time.Time) error {
	w.ioMu.Lock()
	defer w.ioMu.Unlock()
	if w.requestContext != nil {
		if err := llm.ContextError(w.requestContext); err != nil {
			return err
		}
	}
	err := http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
	if err == nil || errors.Is(err, http.ErrNotSupported) {
		w.streamActive = true
	}
	return err
}
func method(w http.ResponseWriter, r *http.Request, want string) bool {
	if r.Method != want {
		w.Header().Set("Allow", want)
		writeError(w, format(r), llm.Failure("method_not_allowed", "method not allowed", 405))
		return false
	}
	return true
}
func readBody(w http.ResponseWriter, r *http.Request, max int) ([]byte, error) {
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/json" || r.Header.Get("Content-Encoding") != "" {
		return nil, llm.Failure("unsupported_media_type", "application/json without content encoding is required", 415)
	}
	b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(max)))
	if e != nil {
		if cause := llm.ContextError(r.Context()); cause != nil {
			return nil, cause
		}
		var limit *http.MaxBytesError
		if errors.As(e, &limit) {
			return nil, llm.Failure("request_too_large", "request body exceeds limit", 413)
		}
		return nil, llm.Invalid("request body could not be read")
	}
	return b, nil
}
func writeJSON(w http.ResponseWriter, status int, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		status = 500
		b = []byte(`{"error":{"code":"internal_error","message":"response encoding failed"}}`)
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	n, err := w.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	return err
}
func sanitizeRetryAfter(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 64 {
		return ""
	}
	if n, e := strconv.Atoi(v); e == nil && n >= 0 {
		if n > 3600 {
			n = 3600
		}
		return strconv.Itoa(n)
	}
	if _, e := http.ParseTime(v); e == nil {
		return v
	}
	return ""
}
func writeError(w http.ResponseWriter, f string, e error) {
	ue := llm.AsError(e)
	if retry := sanitizeRetryAfter(ue.RetryAfter); retry != "" {
		w.Header().Set("Retry-After", retry)
	}
	writeJSON(w, ue.Status, protocol.ErrorPayload(f, e))
}
func (h *Handler) compat(f string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !method(w, r, "POST") {
			return
		}
		b, e := readBody(w, r, h.options.Server.MaxBodyBytes)
		if e != nil {
			writeError(w, f, e)
			return
		}
		req, o, e := protocol.DecodeRequest(f, b)
		if e != nil {
			writeError(w, f, e)
			return
		}
		r, e = h.beginInference(r, req.Model, o.Stream, "")
		if e != nil {
			writeError(w, f, e)
			return
		}
		p := r.Context().Value(principalKey{}).(config.Principal)
		var sink llm.Sink
		var encoder *protocol.Encoder
		lazy := &streamWriter{w: w, seconds: h.options.Server.WriteSeconds}
		if o.Stream {
			encoder = protocol.NewEncoder(f, lazy, "msg_"+strings.ReplaceAll(agent.NewID(), "-", ""), req.Model, o.IncludeUsage)
			first := true
			sink = func(v llm.Event) error {
				if first && v.Type == "text_delta" && v.Text != "" {
					first = false
					h.firstTokens.Add(1)
					elapsed := time.Since(lazy.at)
					h.firstTokenNanos.Add(elapsed.Nanoseconds())
					h.ttft.Observe(elapsed)
				}
				return encoder.Event(v)
			}
			lazy.at = time.Now()
		}
		out, e := h.application(r).Execute(r.Context(), p, req, sink)
		if e == nil {
			e = llm.ContextError(r.Context())
		}
		var encoded []byte
		if e == nil && !o.Stream {
			encoded, e = protocol.EncodeResponse(f, out)
		}
		e = h.endInference(r, e)
		if e != nil {
			if lazy.started {
				h.streamFailed(w, r, e)
				_ = writeTerminalSSEError(w, f, f != "openai", e)
			} else {
				writeError(w, f, e)
			}
			return
		}
		if o.Stream {
			if e = encoder.Finish(out); e != nil {
				h.streamFailed(w, r, e)
				_ = writeTerminalSSEError(w, f, f != "openai", e)
			}
			return
		}
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Duration(h.options.Server.WriteSeconds) * time.Second))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		if _, err := w.Write(encoded); err != nil {
			h.streamFailed(w, r, err)
		}
	}
}
func (h *Handler) streamFailed(w http.ResponseWriter, r *http.Request, e error) {
	if rw, ok := w.(*responseWriter); ok {
		rw.interrupted = true
	}
	if h.options.Managed != nil {
		if rec, ok := r.Context().Value(recordKey{}).(*requestRecord); ok && rec.started {
			rec.deliveryFailed = true
			c, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
			status := 200
			if rw, ok := w.(*responseWriter); ok && rw.status != 0 {
				status = rw.status
			}
			failure := h.options.Managed.EndRequest(c, rec.id, cp.RequestEnd{Status: "failed", Delivery: "failed", ErrorCode: llm.AsError(e).Code, HTTPStatus: status})
			cancel()
			if failure == nil {
				rec.ended = true
				rec.failure = e
			}
			if failure != nil && h.options.Logger != nil {
				h.options.Logger.Error("delivery_accounting_failed", "request_id", rec.id, "code", llm.AsError(failure).Code)
			}
		}
	}
	h.failures.Add(1)
	if h.options.Logger != nil {
		h.options.Logger.Warn("stream_failed", "request_id", w.Header().Get("X-Request-ID"), "route", route(r), "code", llm.AsError(e).Code)
	}
}

func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "GET") {
		return
	}
	p := r.Context().Value(principalKey{}).(config.Principal)
	data := []any{}
	for _, m := range h.application(r).Catalog.Models() {
		if slices.Contains(p.Models, m.ID) && m.Permits(p.Providers) {
			data = append(data, map[string]any{"id": m.ID, "object": "model", "created": 0, "owned_by": "route-mind"})
		}
	}
	if p.AllowAgent {
		data = append(data, map[string]any{"id": "auto", "object": "model", "created": 0, "owned_by": "route-mind"})
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data})
}
func (h *Handler) metrics(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "GET") {
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	observability.Process(w)
	if h.options.RuntimeMetrics != nil {
		h.options.RuntimeMetrics(w)
	}
	h.duration.Write(w, "route_mind_request_duration_seconds")
	h.admit.Write(w, "route_mind_admission_seconds")
	h.processing.Write(w, "route_mind_gateway_processing_seconds")
	h.ttft.Write(w, "route_mind_text_first_token_seconds")
	fmt.Fprintln(w, "# TYPE route_mind_inference_requests_total counter")
	for i, label := range outcomeLabels {
		fmt.Fprintf(w, "route_mind_inference_requests_total{outcome=%q} %d\n", label, h.outcomes[i].Load())
	}
	fmt.Fprintf(w, "# TYPE route_mind_active_requests gauge\nroute_mind_active_requests %d\n# TYPE route_mind_active_streams gauge\nroute_mind_active_streams %d\n# TYPE route_mind_http_5xx_total counter\nroute_mind_http_5xx_total %d\n# TYPE route_mind_http_429_total counter\nroute_mind_http_429_total %d\n", len(h.slots), h.streams.Load(), h.serverErrors.Load(), h.denials.Load())
	m := &h.app.Gateway.Metrics
	h.app.Gateway.WritePrometheus(w)
	if h.options.CoordinationMetrics != nil {
		h.options.CoordinationMetrics(w)
	}
	_, _ = fmt.Fprintf(w, "route_mind_http_requests_total %d\nroute_mind_http_errors_total %d\nroute_mind_http_duration_seconds_sum %g\nroute_mind_first_token_seconds_sum %g\nroute_mind_first_token_seconds_count %d\nroute_mind_upstream_attempts_total %d\nroute_mind_upstream_retries_total %d\nroute_mind_upstream_errors_total %d\nroute_mind_upstream_inflight %d\n", h.requests.Load(), h.failures.Load(), float64(h.elapsed.Load())/1e9, float64(h.firstTokenNanos.Load())/1e9, h.firstTokens.Load(), m.Attempts.Load(), m.Retries.Load(), m.Errors.Load(), m.Inflight.Load())
	_, _ = fmt.Fprintf(w, "route_mind_reported_input_tokens_total %d\nroute_mind_reported_output_tokens_total %d\nroute_mind_unknown_usage_attempts_total %d\nroute_mind_model_calls_total{phase=\"decision\"} %d\nroute_mind_model_calls_total{phase=\"work\"} %d\nroute_mind_model_calls_total{phase=\"respond\"} %d\nroute_mind_model_calls_total{phase=\"direct\"} %d\n", m.InputTokens.Load(), m.OutputTokens.Load(), m.UnknownUsage.Load(), m.DecisionCalls.Load(), m.WorkCalls.Load(), m.RespondCalls.Load(), m.DirectCalls.Load())
}

type streamWriter struct {
	w       http.ResponseWriter
	started bool
	seconds int
	at      time.Time
}

func (s *streamWriter) Write(b []byte) (int, error) {
	controller := http.NewResponseController(s.w)
	if e := controller.SetWriteDeadline(time.Now().Add(time.Duration(s.seconds) * time.Second)); e != nil && !errors.Is(e, http.ErrNotSupported) {
		return 0, e
	}
	if !s.started {
		s.w.Header().Set("Content-Type", "text/event-stream")
		s.w.Header().Set("X-Accel-Buffering", "no")
		s.w.WriteHeader(200)
		s.started = true
	}
	n, e := s.w.Write(b)
	if e == nil {
		e = controller.Flush()
		if e != nil {
			if rw, ok := s.w.(*responseWriter); ok {
				rw.deliveryFailed = true
			}
		}
	}
	return n, e
}
func writeTerminalSSEError(w http.ResponseWriter, f string, withEventLine bool, err error) error {
	data, e := json.Marshal(protocol.ErrorPayload(f, err))
	if e != nil {
		return e
	}
	raw := w
	if rw, ok := w.(*responseWriter); ok {
		raw = rw.ResponseWriter
	}
	rc := http.NewResponseController(raw)
	_ = rc.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if withEventLine {
		_, e = fmt.Fprintf(raw, "event: error\ndata: %s\n\n", data)
	} else {
		_, e = fmt.Fprintf(raw, "data: %s\n\n", data)
	}
	if e == nil {
		e = rc.Flush()
	}
	return e
}
