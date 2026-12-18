package llm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"sync/atomic"
	"time"
)

// CallMetadata is installed by a trusted application boundary, never decoded
// from a model request. Empty metadata keeps the standalone Go library usable.
type CallMetadata struct {
	TenantID          string   `json:"tenant_id,omitempty"`
	ProjectID         string   `json:"project_id,omitempty"`
	PrincipalID       string   `json:"principal_id,omitempty"`
	KeyID             string   `json:"key_id,omitempty"`
	RequestID         string   `json:"request_id,omitempty"`
	RunID             string   `json:"run_id,omitempty"`
	OperationID       string   `json:"operation_id,omitempty"`
	Revision          int64    `json:"revision,omitempty"`
	AllowedModels     []string `json:"-"`
	AllowedProviders  []string `json:"-"`
	Restricted        bool     `json:"-"`
	RestrictModels    bool     `json:"-"`
	RestrictProviders bool     `json:"-"`
	DecisionModel     string   `json:"-"`
}

func (m CallMetadata) AllowsModel(id string) bool {
	if !m.Restricted && !m.RestrictModels {
		return true
	}
	return slices.Contains(m.AllowedModels, id)
}
func (m CallMetadata) AllowsProvider(id string) bool {
	if !m.Restricted && !m.RestrictProviders {
		return true
	}
	return slices.Contains(m.AllowedProviders, id)
}

type callContext struct {
	metadata CallMetadata
	sequence *atomic.Uint64
}
type metadataKey struct{}

func WithCallMetadata(ctx context.Context, m CallMetadata) context.Context {
	m.AllowedModels = append([]string(nil), m.AllowedModels...)
	m.AllowedProviders = append([]string(nil), m.AllowedProviders...)
	seq := new(atomic.Uint64)
	if old, ok := ctx.Value(metadataKey{}).(callContext); ok {
		seq = old.sequence
	}
	return context.WithValue(ctx, metadataKey{}, callContext{m, seq})
}

// RestrictCall narrows trusted context permissions; nested policy cannot widen them.
func RestrictCall(ctx context.Context, models, providers []string) context.Context {
	ctx = RestrictModels(ctx, models)
	return RestrictProviders(ctx, providers)
}

// RestrictModels narrows allowed logical models without widening prior restrictions.
func RestrictModels(ctx context.Context, models []string) context.Context {
	m := Metadata(ctx)
	if !m.Restricted && !m.RestrictModels {
		m.AllowedModels = append([]string(nil), models...)
	} else {
		out := []string{}
		for _, id := range m.AllowedModels {
			if slices.Contains(models, id) {
				out = append(out, id)
			}
		}
		m.AllowedModels = out
	}
	m.RestrictModels = true
	if m.RestrictProviders {
		m.Restricted = true
	}
	return WithCallMetadata(ctx, m)
}

// RestrictProviders narrows allowed upstream providers without widening prior restrictions.
func RestrictProviders(ctx context.Context, providers []string) context.Context {
	m := Metadata(ctx)
	if !m.Restricted && !m.RestrictProviders {
		m.AllowedProviders = append([]string(nil), providers...)
	} else {
		out := []string{}
		for _, id := range m.AllowedProviders {
			if slices.Contains(providers, id) {
				out = append(out, id)
			}
		}
		m.AllowedProviders = out
	}
	m.RestrictProviders = true
	if m.RestrictModels {
		m.Restricted = true
	}
	return WithCallMetadata(ctx, m)
}
func Metadata(ctx context.Context) CallMetadata {
	v, _ := ctx.Value(metadataKey{}).(callContext)
	m := v.metadata
	m.AllowedModels = append([]string(nil), m.AllowedModels...)
	m.AllowedProviders = append([]string(nil), m.AllowedProviders...)
	return m
}
func invocationNumber(ctx context.Context) uint64 {
	if v, ok := ctx.Value(metadataKey{}).(callContext); ok {
		return v.sequence.Add(1)
	}
	return 1
}
func NewAttemptID() string {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic("secure random source unavailable")
	}
	return hex.EncodeToString(b[:])
}

// TokenEstimator is trusted application code, never supplied by an HTTP client.
// It receives content-free operation metadata and must be bounded, deterministic
// and safe for concurrent calls. An estimate is not a supplier tokenizer guarantee.
type TokenEstimator interface {
	EstimateTokens(context.Context, AttemptSpec) (TokenEstimate, error)
}
type TokenEstimate struct {
	Version      string `json:"version"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}

// AttemptLifecycle is separate from AttemptObserver: an Agent observer may hold
// a lock between successful Before and After. Prepare must not dispatch models.
type AttemptLifecycle interface {
	Prepare(context.Context, AttemptSpec) (AttemptHandle, error)
}
type AttemptHandle interface {
	// Dispatch records a conservative dispatch-intent and rechecks authorization.
	Dispatch(context.Context) error
	// Abort releases only a provably prepared, non-dispatched reservation.
	Abort(context.Context, error) error
	Finalize(context.Context, AttemptResult) error
}
type AttemptSpec struct {
	RequestedModel  string       `json:"requested_model"`
	ID              string       `json:"id"`
	Metadata        CallMetadata `json:"metadata"`
	Model           string       `json:"model"`
	Deployment      Deployment   `json:"deployment"`
	Purpose         string       `json:"purpose"`
	InputBytes      int          `json:"input_bytes"`
	MaxOutputTokens int          `json:"max_output_tokens"`
	Stream          bool         `json:"stream"`
	StartedAt       time.Time    `json:"started_at"`
}
type AttemptResult struct {
	Usage             Usage         `json:"usage"`
	Dispatched        bool          `json:"dispatched"`
	ErrorCode         string        `json:"error_code,omitempty"`
	ProviderError     string        `json:"provider_error,omitempty"`
	DeliveryFailed    bool          `json:"delivery_failed"`
	Duration          time.Duration `json:"duration"`
	FirstToken        time.Duration `json:"first_token"`
	UpstreamRequestID string        `json:"upstream_request_id,omitempty"`
}
