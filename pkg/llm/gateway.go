package llm

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// AttemptObserver is called for every upstream attempt. A successful Before is
// paired with exactly one After; a failed Before is never paired with After.
type AttemptObserver interface {
	Before(context.Context, Request) error
	After(context.Context, Request, Response, error) error
}
type ObserverFuncs struct {
	BeforeFunc func(context.Context, Request) error
	AfterFunc  func(context.Context, Request, Response, error) error
}

func (o ObserverFuncs) Before(c context.Context, r Request) error {
	if o.BeforeFunc != nil {
		return o.BeforeFunc(c, r)
	}
	return nil
}
func (o ObserverFuncs) After(c context.Context, r Request, v Response, e error) error {
	if o.AfterFunc != nil {
		return o.AfterFunc(c, r, v, e)
	}
	return nil
}

type observerKey struct{}

func WithObserver(c context.Context, o AttemptObserver) context.Context {
	return context.WithValue(c, observerKey{}, o)
}

type GatewayOptions struct {
	Trace func(context.Context, AttemptTrace)
	// ProviderResources is the operator-owned connection-to-quota-pool registry.
	// Omitted connections have their own pool. Catalog views cannot rebind it.
	ProviderResources  map[string]string
	Lifecycle          AttemptLifecycle
	Controller         AttemptController
	MaxConcurrent      int
	ProviderConcurrent int
	Retries            int
	BaseBackoff        time.Duration
	CircuitFailures    int
	CircuitCooldown    time.Duration
}
type Metrics struct {
	Attempts      atomic.Int64
	Retries       atomic.Int64
	Errors        atomic.Int64
	Inflight      atomic.Int64
	InputTokens   atomic.Int64
	OutputTokens  atomic.Int64
	UnknownUsage  atomic.Int64
	DecisionCalls atomic.Int64
	WorkCalls     atomic.Int64
	RespondCalls  atomic.Int64
	DirectCalls   atomic.Int64
}
type circuit struct {
	failures int
	until    time.Time
}
type Gateway struct {
	Catalog *Catalog
	*gatewayRuntime
}

// gatewayRuntime is shared by immutable catalog views. Publishing configuration
// cannot multiply local capacity, reset circuits or lose accumulated metrics.
type gatewayRuntime struct {
	providers     map[string]Provider
	options       GatewayOptions
	slots         chan struct{}
	providerSlots map[string]chan struct{}
	mu            sync.Mutex
	circuits      map[string]circuit
	Metrics       Metrics
	telemetry     map[metricLabels]attemptTelemetry
}

func NewGateway(c *Catalog, p map[string]Provider, o GatewayOptions) (*Gateway, error) {
	if c == nil {
		return nil, Invalid("model catalog is required")
	}
	if o.Retries < 0 || o.Retries > 3 {
		return nil, Invalid("retry count outside supported range")
	}
	if o.MaxConcurrent <= 0 {
		o.MaxConcurrent = 32
	}
	if o.ProviderConcurrent <= 0 {
		o.ProviderConcurrent = 8
	}
	if o.BaseBackoff <= 0 {
		o.BaseBackoff = 10 * time.Millisecond
	}
	if o.CircuitCooldown <= 0 {
		o.CircuitCooldown = 15 * time.Second
	}
	resources := map[string]string{}
	for id := range p {
		resource := o.ProviderResources[id]
		if resource == "" {
			resource = id
		}
		resources[id] = resource
	}
	for id := range o.ProviderResources {
		if p[id] == nil {
			return nil, Invalid("resource registry references an unknown provider")
		}
	}
	o.ProviderResources = resources
	g := &Gateway{Catalog: c, gatewayRuntime: &gatewayRuntime{providers: map[string]Provider{}, options: o, slots: make(chan struct{}, o.MaxConcurrent), providerSlots: map[string]chan struct{}{}, circuits: map[string]circuit{}}}
	for k, v := range p {
		if v == nil {
			return nil, Invalid("nil provider")
		}
		g.providers[k] = v
		resource := resources[k]
		if g.providerSlots[resource] == nil {
			g.providerSlots[resource] = make(chan struct{}, o.ProviderConcurrent)
		}
	}
	return g.View(c)
}

// View pins an immutable catalog while retaining the same transports and control state.
func (g *Gateway) View(c *Catalog) (*Gateway, error) {
	if c == nil {
		return nil, Invalid("model catalog is required")
	}
	for _, m := range c.Models() {
		for _, d := range m.Deployments {
			if g.providers[d.Provider] == nil || d.Resource != g.options.ProviderResources[d.Provider] {
				return nil, Invalid("deployment references an unknown provider or unregistered quota resource")
			}
		}
	}
	return &Gateway{Catalog: c, gatewayRuntime: g.gatewayRuntime}, nil
}
func (g *Gateway) Generate(c context.Context, r Request) (Response, error) {
	return g.invoke(c, r, nil)
}
func (g *Gateway) Stream(c context.Context, r Request, s Sink) (Response, error) {
	if s == nil {
		return Response{}, Invalid("stream sink is required")
	}
	return g.invoke(c, r, s)
}
func (g *Gateway) invoke(ctx context.Context, r Request, sink Sink) (Response, error) {
	if sink != nil && r.ResponseFormat.structured() {
		return Response{}, Invalid("structured output is supported only without streaming")
	}
	m, e := g.Catalog.Resolve(r, sink != nil)
	if e != nil {
		return Response{}, e
	}
	if r.ToolChoice.Mode == "none" {
		r.Tools = nil
	}
	md := Metadata(ctx)
	if !md.AllowsModel(r.Model) && !(r.Purpose == "decision" && md.DecisionModel == r.Model) {
		return Response{}, &Error{Control: true, Code: "permission_denied", Message: "model is not permitted", Status: 403}
	}
	candidates := []Deployment{}
	inputBytes := r.InputBytes()
	ordinal := invocationNumber(ctx)
	aliases := g.Catalog.fallbackModels(m.ID)
	if r.Purpose == "decision" {
		aliases = aliases[:1]
	}
	for _, target := range aliases {
		if target.ID != m.ID && !md.AllowsModel(target.ID) {
			continue
		}
		probe := r
		probe.Model = target.ID
		if _, err := g.Catalog.Resolve(probe, sink != nil); err != nil {
			continue
		}
		eligible := []Deployment{}
		for _, d := range target.Deployments {
			if !md.AllowsProvider(d.Provider) || !d.supports(r, sink != nil, inputBytes) {
				continue
			}
			eligible = append(eligible, d)
		}
		candidates = append(candidates, rankDeployments(md, ordinal, target.ID, eligible)...)
	}
	if len(candidates) == 0 {
		return Response{}, &Error{Control: true, Code: "no_eligible_deployment", Message: "no deployment satisfies permissions and requested capabilities", Status: 403}
	}
	state := &streamState{}
	op := operation{model: m.ID, request: &r, inputBytes: inputBytes, maxOutput: r.MaxTokens, purpose: r.Purpose, stream: sink != nil, state: state, deployments: candidates}
	op.invoke = func(c context.Context, d Deployment) (callValue, error) {
		native := r
		native.Model = d.Upstream
		var out Response
		var err error
		if sink == nil {
			out, err = g.providers[d.Provider].Generate(c, native)
		} else {
			out, err = g.providers[d.Provider].Stream(c, native, func(event Event) error {
				if ce := ContextError(c); ce != nil {
					return ce
				}
				state.emitted = true
				if event.Type == "text_delta" && event.Text != "" && state.first == 0 {
					state.first = time.Since(state.start)
				}
				se := sink(event)
				state.sinkFailed = state.sinkFailed || se != nil
				return se
			})
		}
		out.Model = r.Model
		if !validUsage(out.Usage) {
			out.Usage = Usage{}
			err = ProtocolError("invalid usage counters")
		}
		if err == nil {
			err = ValidateResponse(r, out)
		}
		if err == nil {
			err = validateStructured(r, out)
		}
		return callValue{response: out, usage: out.Usage}, err
	}
	out, e := g.execute(ctx, op)
	return out.response, e
}
func (g *Gateway) acquire(id string) (func(), error) {
	select {
	case g.slots <- struct{}{}:
	default:
		return nil, &Error{Control: true, Code: "overloaded", Message: "upstream concurrency limit reached", Status: 503, RetryAfter: "1"}
	}
	select {
	case g.providerSlots[id] <- struct{}{}:
		return sync.OnceFunc(func() { <-g.providerSlots[id]; <-g.slots }), nil
	default:
		<-g.slots
		return nil, &Error{Control: true, Code: "overloaded", Message: "provider concurrency limit reached", Status: 503, RetryAfter: "1"}
	}
}
func (g *Gateway) open(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	v := g.circuits[id]
	if !v.until.IsZero() {
		if time.Now().Before(v.until) {
			return true
		}
		g.circuits[id] = circuit{}
	}
	return false
}
func (g *Gateway) outcome(id string, kind OutcomeKind) {
	if g.options.CircuitFailures <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if kind == OutcomeSuccess {
		g.circuits[id] = circuit{}
		return
	}
	v := g.circuits[id]
	v.failures++
	if v.failures >= g.options.CircuitFailures {
		v.until = time.Now().Add(g.options.CircuitCooldown)
	}
	g.circuits[id] = v
}
func deploymentCircuit(d Deployment) string { return d.ID + "\x00" + d.Provider + "\x00" + d.Upstream }
func (g *Gateway) execute(ctx context.Context, op operation) (callValue, error) {
	var out callValue
	var last error
	skippedDeployments := map[string]bool{}
	skippedResources := map[string]bool{}
	for n := 0; n <= g.options.Retries; n++ {
		if e := ContextError(ctx); e != nil {
			return out, e
		}
		var d Deployment
		found := false
		for scanned := 0; scanned < len(op.deployments); scanned++ {
			candidate := op.deployments[(n+scanned)%len(op.deployments)]
			if skippedDeployments[deploymentCircuit(candidate)] || skippedResources[candidate.Resource] {
				continue
			}
			if g.options.Controller == nil && g.open(deploymentCircuit(candidate)) {
				continue
			}
			d = candidate
			found = true
			break
		}
		if !found {
			if last != nil {
				return out, last
			}
			e := &Error{Control: true, Code: "circuit_open", Message: "all eligible upstream circuits are open", Status: 503}
			g.observeRejection(op.model, "__none__", op.purpose, e)
			return out, e
		}
		out, last = g.attempt(ctx, op, d)
		if last == nil {
			return out, nil
		}
		g.Metrics.Errors.Add(1)
		var ue *Error
		if !errors.As(last, &ue) || op.state.emitted || ctx.Err() != nil {
			return out, last
		}
		// Allow immediate failover to another eligible deployment/resource when a
		// deployment-scoped circuit is open or a single provider resource is saturated.
		if ue.Control && (ue.Code == "circuit_open" || (ue.Code == "overloaded" && ue.Message == "provider concurrency limit reached")) && len(op.deployments) > 1 {
			if ue.Code == "circuit_open" {
				skippedDeployments[deploymentCircuit(d)] = true
			} else {
				skippedResources[d.Resource] = true
			}
			hasRemaining := false
			for _, candidate := range op.deployments {
				if skippedDeployments[deploymentCircuit(candidate)] || skippedResources[candidate.Resource] {
					continue
				}
				if g.options.Controller == nil && g.open(deploymentCircuit(candidate)) {
					continue
				}
				hasRemaining = true
				break
			}
			if hasRemaining {
				n-- // deployment admission denial did not consume an upstream dispatch retry
				continue
			}
			return out, last
		}
		if n == g.options.Retries || !ue.Retryable || ue.Control {
			return out, last
		}
		nextDeployment := op.deployments[(n+1)%len(op.deployments)]
		sameResource := nextDeployment.Resource == d.Resource
		delay := g.options.BaseBackoff * time.Duration(1<<n)
		delay += time.Duration(time.Now().UnixNano() % int64(delay/2+1))
		if ue.RetryAfter != "" && sameResource {
			if seconds, e := strconv.Atoi(ue.RetryAfter); e == nil && seconds >= 0 {
				if seconds > 30 {
					return out, last
				}
				delay = time.Duration(seconds) * time.Second
			} else if date, e := http.ParseTime(ue.RetryAfter); e == nil {
				delay = time.Until(date)
				if delay < 0 {
					delay = 0
				}
			}
		}
		if delay > 30*time.Second {
			return out, last
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
			return out, last
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return out, context.Cause(ctx)
		case <-timer.C:
		}
		g.Metrics.Retries.Add(1)
	}
	return out, last
}
func validUsage(u Usage) bool {
	return u.InputTokens >= 0 && u.OutputTokens >= 0 && u.InputTokens <= 1<<40 && u.OutputTokens <= 1<<40
}
func ValidateResponse(r Request, v Response) error {
	if !validUsage(v.Usage) {
		return ProtocolError("invalid usage counters")
	}
	if len(v.Content) > 512 {
		return ProtocolError("too many content blocks")
	}
	names := map[string]bool{}
	for _, t := range r.Tools {
		names[t.Name] = true
	}
	ids := map[string]bool{}
	count := 0
	for _, b := range v.Content {
		switch b.Type {
		case "text":
			if len(b.Text) > 1<<20 {
				return ProtocolError("oversized text")
			}
		case "tool_call":
			count++
			if r.ToolChoice.Mode == "none" || !names[b.Name] || b.ID == "" || ids[b.ID] || len(b.Arguments) > 32768 {
				return ProtocolError("invalid tool invocation")
			}
			if r.ToolChoice.Mode == "named" && b.Name != r.ToolChoice.Name {
				return ProtocolError("forced tool mismatch")
			}
			var obj map[string]any
			if jsonUnmarshalObject(b.Arguments, &obj) != nil {
				return ProtocolError("invalid tool arguments")
			}
			ids[b.ID] = true
		default:
			return ProtocolError("unsupported response content")
		}
	}
	if count > 16 {
		return ProtocolError("too many calls")
	}
	if (r.ToolChoice.Mode == "required" || r.ToolChoice.Mode == "named") && count == 0 {
		return ProtocolError("forced tool not called")
	}
	if v.FinishReason != "stop" && v.FinishReason != "length" && v.FinishReason != "tool_calls" {
		return ProtocolError("missing finish reason")
	}
	if (count > 0) != (v.FinishReason == "tool_calls") {
		return ProtocolError("tool finish reason mismatch")
	}
	return nil
}
