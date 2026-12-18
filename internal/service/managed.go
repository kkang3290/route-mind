package service

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/kkang3290/route-mind/internal/config"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
	"go.opentelemetry.io/otel"
)

// ManagedAdmission owns durable business admission, separately from short-lived
// infrastructure capacity/rate permits.
type ManagedAdmission interface {
	Authenticate(context.Context, string) (cp.Identity, error)
	Current(context.Context) (cp.State, error)
	StartRequest(context.Context, cp.Identity, cp.RequestStart) error
	EndRequest(context.Context, string, cp.RequestEnd) error
}
type applicationKey struct{}
type identityKey struct{}
type recordKey struct{}
type requestRecord struct {
	started, ended bool
	id             string
	failure        error
	deliveryFailed bool
	stream         bool
}

func (h *Handler) application(r *http.Request) *Dependencies {
	if a, ok := r.Context().Value(applicationKey{}).(*Dependencies); ok {
		return a
	}
	return &h.app
}
func (h *Handler) managedContext(r *http.Request) (*http.Request, config.Principal, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	key, e := bearerKey(r)
	if e != nil {
		return r, config.Principal{}, e
	}
	authCtx, authSpan := otel.Tracer("route-mind").Start(ctx, "identity.authenticate")
	id, e := h.options.Managed.Authenticate(authCtx, key)
	authSpan.End()
	if e != nil {
		return r, config.Principal{}, e
	}
	state, e := h.options.Managed.Current(ctx)
	if e != nil {
		return r, config.Principal{}, e
	}
	if state.Draining {
		return r, config.Principal{}, llm.Failure("not_ready", "gateway is draining", 503)
	}
	a := h.app
	if h.options.Resolve != nil {
		a, e = h.options.Resolve(ctx, state)
		if e != nil {
			return r, config.Principal{}, e
		}
	}
	md := id.Metadata
	md.RequestID = llm.NewAttemptID()
	md.Revision = state.DesiredRevision
	md.AllowedModels = id.Models
	md.AllowedProviders = id.Providers
	md.Restricted = true
	c := context.WithValue(r.Context(), applicationKey{}, &a)
	c = context.WithValue(c, identityKey{}, id)
	c = context.WithValue(c, recordKey{}, &requestRecord{id: md.RequestID})
	return r.WithContext(llm.WithCallMetadata(c, md)), config.Principal{ID: md.PrincipalID, Models: id.Models, Providers: id.Providers, AllowAgent: id.AllowAgent, ServerTools: id.ServerTools}, nil
}
func (h *Handler) beginInference(r *http.Request, model string, stream bool, run string) (*http.Request, error) {
	rec, _ := r.Context().Value(recordKey{}).(*requestRecord)
	if h.options.Managed == nil {
		if rec != nil {
			rec.started = true
			if stream {
				rec.stream = true
				h.streams.Add(1)
			}
		}
		return r, nil
	}
	id, ok := r.Context().Value(identityKey{}).(cp.Identity)
	if !ok {
		return r, llm.Failure("unauthorized", "managed identity missing", 401)
	}
	md := llm.Metadata(r.Context())
	deadline, _ := r.Context().Deadline()
	if e := h.options.Managed.StartRequest(r.Context(), id, cp.RequestStart{ID: md.RequestID, Route: route(r), Model: model, RunID: run, Revision: md.Revision, Stream: stream, Deadline: deadline}); e != nil {
		return r, e
	}
	rec.started = true
	if stream {
		rec.stream = true
		h.streams.Add(1)
	}
	md.RunID = run
	return r.WithContext(llm.WithCallMetadata(r.Context(), md)), nil
}
func (h *Handler) endInference(r *http.Request, err error) error {
	rec, _ := r.Context().Value(recordKey{}).(*requestRecord)
	if rec == nil || !rec.started || rec.ended {
		return err
	}
	if rec.stream {
		rec.stream = false
		h.streams.Add(-1)
	}
	if h.options.Managed == nil {
		rec.ended = true
		rec.failure = err
		return err
	}
	status, code, httpStatus := "completed", "", 200
	if err != nil {
		status = "failed"
		code = llm.AsError(err).Code
		httpStatus = llm.AsError(err).Status
		if code == "cancelled" {
			status = "cancelled"
		}
	}
	c, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	delivery := "unconfirmed"
	if rec.deliveryFailed {
		delivery = "failed"
	}
	if e := h.options.Managed.EndRequest(c, rec.id, cp.RequestEnd{Status: status, Delivery: delivery, ErrorCode: code, HTTPStatus: httpStatus}); e != nil {
		rec.failure = e
		return e
	}
	rec.ended = true
	rec.failure = err
	return err
}
func bearerKey(r *http.Request) (string, error) {
	auth := r.Header.Get("Authorization")
	key := ""
	if len(r.Header.Values("Authorization")) > 1 {
		return "", llm.Failure("unauthorized", "ambiguous API credential", 401)
	}
	if auth != "" {
		parts := strings.Fields(auth)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			return "", llm.Failure("unauthorized", "invalid API credential", 401)
		}
		key = parts[1]
	}
	if x := r.Header.Get("x-api-key"); x != "" {
		if r.URL.Path != "/v1/messages" || auth != "" || len(r.Header.Values("x-api-key")) != 1 {
			return "", llm.Failure("unauthorized", "ambiguous API credential", 401)
		}
		key = x
	}
	return key, nil
}
