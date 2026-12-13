package service

import (
	"context"
	"errors"
	"net/http"
)

const (
	completed = iota
	rejected
	cancelled
	gatewayFailed
	upstreamFailed
	deliveryFailed
)

var outcomeLabels = [...]string{"completed", "rejected", "cancelled", "gateway_failed", "upstream_failed", "delivery_failed"}

func isInference(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	switch route(r) {
	case "/v1/chat/completions", "/v1/messages", "/v1/embeddings", "/v1/agent/runs", "/v1/agent/runs/{id}":
		return true
	}
	return false
}

// Called once, after all execution and delivery defers, even if the client
// has already received a 200 header.
func inferenceOutcome(w *responseWriter, clientErr error, providerFailed bool) int {
	switch {
	case errors.Is(clientErr, context.Canceled) || w.status == 499:
		return cancelled
	case w.deliveryFailed:
		return deliveryFailed
	case w.interrupted || w.status >= 500:
		if providerFailed {
			return upstreamFailed
		}
		return gatewayFailed
	case w.status >= 400:
		return rejected
	default:
		return completed
	}
}
