package llm

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

type streamState struct {
	emitted, sinkFailed bool
	start               time.Time
	first               time.Duration
}
type callValue struct {
	response Response
	payload  any
	usage    Usage
}
type operation struct {
	model                 string
	request               *Request
	inputBytes, maxOutput int
	purpose               string
	stream                bool
	deployments           []Deployment
	state                 *streamState
	invoke                func(context.Context, Deployment) (callValue, error)
}

// attempt is the sole external-call seam for all operation kinds. Cleanup is
// installed before calling any extension and never loses a paired observer.
func (g *Gateway) attempt(ctx context.Context, op operation, d Deployment) (out callValue, err error) {
	if op.purpose == "" {
		op.purpose = "direct"
	}
	dispatched := false
	defer func() {
		if !dispatched && err != nil {
			g.observeRejection(op.model, d.ID, op.purpose, err)
		}
	}()
	requestedModel := op.model
	if d.logicalModel != "" && d.logicalModel != op.model {
		op.model = d.logicalModel
		if op.request != nil {
			r := *op.request
			r.Model = d.logicalModel
			op.request = &r
		}
	}
	release, e := g.acquire(d.Resource)
	if e != nil {
		return out, e
	}
	defer release()
	callCtx := ctx
	var permit Permit
	if g.options.Controller != nil {
		if controller, ok := g.options.Controller.(DeploymentController); ok {
			permit, e = controller.AcquireDeployment(ctx, d)
		} else {
			permit, e = g.options.Controller.Acquire(ctx, d.Provider)
		}
		if e != nil {
			return out, e
		}
		callCtx = permit.Context()
	}
	started := time.Now()
	attemptID := NewAttemptID()
	md := Metadata(ctx)
	trace := traceID(md.RequestID)
	callCtx, span := otel.Tracer("route-mind").Start(callCtx, "provider."+op.purpose)
	span.SetAttributes(attribute.String("model", op.model), attribute.String("deployment", d.ID), attribute.String("attempt.id", attemptID))
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, telemetryError(err))
		}
		span.End()
	}()
	spanID, flags := attemptID[:16], "00"
	if sc := span.SpanContext(); sc.IsValid() {
		trace = sc.TraceID().String()
		spanID = sc.SpanID().String()
		if sc.IsSampled() {
			flags = "01"
		}
	}
	callCtx = context.WithValue(callCtx, spanKey{}, outboundSpan{trace, spanID, flags})
	op.state.start = started
	op.state.first = 0
	observer, _ := ctx.Value(observerKey{}).(AttemptObserver)
	beforeOK, inflight, dispatchRecorded := false, false, false
	var handle AttemptHandle
	var providerErr error
	var clock *ProviderClock
	clockStarted := false
	defer func() {
		if recover() != nil {
			err = &Error{Control: true, Code: "provider_panic", Message: "upstream adapter panicked; operation not replayed", Status: 502}
			providerErr = err
			out.usage = Usage{}
		}
		if clockStarted {
			clock.finish(err)
		}
		if inflight {
			g.Metrics.Inflight.Add(-1)
		}
		release()
		if cause := ContextError(callCtx); cause != nil {
			code := AsError(err).Code
			if err == nil || (code != "storage_unavailable" && code != "conflict") {
				err = cause
			}
		}
		if !validUsage(out.usage) {
			out.usage = Usage{}
			out.response.Usage = Usage{}
			err = ProtocolError("invalid usage counters")
		}
		if dispatched {
			if out.usage.Known {
				g.Metrics.InputTokens.Add(out.usage.InputTokens)
				g.Metrics.OutputTokens.Add(out.usage.OutputTokens)
			}
			if !out.usage.Known {
				g.Metrics.UnknownUsage.Add(1)
			}
		}
		outcome := classifyOutcome(err, op.state.sinkFailed || ContextError(callCtx) != nil)
		outcome.Dispatched = dispatched
		if g.options.Controller == nil && dispatched && outcome.Kind != OutcomeNeutral {
			g.outcome(deploymentCircuit(d), outcome.Kind)
		}
		if permit != nil {
			if ce := permit.Complete(outcome); ce != nil {
				err = ce
			}
		}
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		if handle != nil {
			var ce error
			if dispatched {
				result := AttemptResult{Usage: out.usage, Dispatched: true, DeliveryFailed: op.state.sinkFailed, Duration: time.Since(started), FirstToken: op.state.first, UpstreamRequestID: out.response.UpstreamRequestID}
				if err != nil {
					result.ErrorCode = AsError(err).Code
				}
				if providerErr != nil {
					result.ProviderError = AsError(providerErr).Code
				}
				ce = handle.Finalize(cleanup, result)
			} else if dispatchRecorded {
				// Dispatch-intent was committed before provider invocation was aborted;
				// settle with known zero usage instead of calling Abort on a dispatched row.
				result := AttemptResult{Usage: Usage{Known: true}, Dispatched: true, Duration: time.Since(started)}
				if err != nil {
					result.ErrorCode = AsError(err).Code
				}
				ce = handle.Finalize(cleanup, result)
			} else {
				ce = handle.Abort(cleanup, err)
			}
			if ce != nil {
				err = terminalAccounting(ce)
			}
		}
		if beforeOK {
			if ce := safeAfter(observer, cleanup, *op.request, out.response, err); ce != nil {
				err = terminalAccounting(ce)
			}
		}
		if cause := ContextError(ctx); cause != nil {
			code := AsError(err).Code
			if err == nil || (code != "storage_unavailable" && code != "conflict" && !AsError(err).Control) {
				err = cause
			}
		}
		if dispatched {
			g.observeAttempt(ctx, AttemptTrace{TraceID: trace, SpanID: spanID, RequestID: md.RequestID, AttemptID: attemptID, Model: op.model, Deployment: d.ID, Provider: d.Provider, Resource: d.Resource, Phase: op.purpose, ErrorCode: telemetryError(err), UpstreamRequestID: out.response.UpstreamRequestID, Duration: time.Since(started), FirstToken: op.state.first, Dispatched: true, UsageKnown: out.usage.Known, DeliveryFailed: op.state.sinkFailed}, out.usage, err)
		}
	}()
	check := func() error {
		if ce := ContextError(callCtx); ce != nil {
			return ce
		}
		if permit != nil {
			return permit.Check()
		}
		return nil
	}
	if ce := check(); ce != nil {
		return out, ce
	}
	if g.options.Lifecycle != nil {
		spec := AttemptSpec{RequestedModel: requestedModel, ID: attemptID, Metadata: Metadata(ctx), Model: op.model, Deployment: d, Purpose: op.purpose, InputBytes: op.inputBytes, MaxOutputTokens: op.maxOutput, Stream: op.stream, StartedAt: started}
		handle, e = g.options.Lifecycle.Prepare(callCtx, spec)
		if e != nil {
			return out, terminalAccounting(e)
		}
		if handle == nil {
			return out, Failure("storage_unavailable", "accounting did not grant an attempt", 503)
		}
	}
	if observer != nil && op.request != nil {
		if e = observer.Before(callCtx, *op.request); e != nil {
			code := AsError(e).Code
			if code != "storage_unavailable" && code != "conflict" {
				if cause := ContextError(callCtx); cause != nil {
					e = cause
				}
			}
			return out, e
		}
		beforeOK = true
	}
	if ce := check(); ce != nil {
		return out, ce
	}
	if handle != nil {
		if e = handle.Dispatch(callCtx); e != nil {
			return out, terminalAccounting(e)
		}
		dispatchRecorded = true
	}
	if ce := check(); ce != nil {
		return out, ce
	}
	dispatched = true
	inflight = true
	g.Metrics.Attempts.Add(1)
	g.Metrics.Inflight.Add(1)
	switch op.purpose {
	case "decision":
		g.Metrics.DecisionCalls.Add(1)
	case "work":
		g.Metrics.WorkCalls.Add(1)
	case "respond":
		g.Metrics.RespondCalls.Add(1)
	default:
		g.Metrics.DirectCalls.Add(1)
	}
	if clock, _ = ctx.Value(providerClockKey{}).(*ProviderClock); clock != nil {
		clock.start()
		clockStarted = true
	}
	out, err = op.invoke(callCtx, d)
	providerErr = err
	return out, err
}
func terminalAccounting(err error) error {
	e := AsError(err)
	if e.Control {
		return err
	}
	copy := *e
	copy.Control = true
	copy.Retryable = false
	copy.Cause = err
	return &copy
}
func safeAfter(o AttemptObserver, c context.Context, r Request, v Response, e error) (result error) {
	defer func() {
		if recover() != nil {
			result = Failure("storage_unavailable", "attempt observer cleanup failed", 503)
		}
	}()
	return o.After(c, r, v, e)
}
