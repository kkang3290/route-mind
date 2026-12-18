package anthropic_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/providers/anthropic"
	"github.com/kkang3290/route-mind/pkg/llm/providers/transport"
)

func TestAnthropicOverloaded529IsRetryableAnd413IsClientError(t *testing.T) {
	status := 529
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	defer srv.Close()

	client, err := anthropic.New(transport.Options{BaseURL: srv.URL, APIKey: "test-key", AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	if client.SupportsEmbeddings() {
		t.Fatal("anthropic client must not claim embedding support")
	}

	req := llm.Request{Model: "claude", Messages: []llm.Message{llm.TextMessage("user", "hi")}, MaxTokens: 32}
	_, err = client.Generate(context.Background(), req)
	ue := llm.AsError(err)
	if !ue.Retryable {
		t.Fatalf("expected HTTP 529 to be retryable, got %+v", ue)
	}

	status = 413
	_, err = client.Generate(context.Background(), req)
	ue = llm.AsError(err)
	if ue.Status != 413 || ue.Retryable {
		t.Fatalf("expected HTTP 413 to be non-retryable 413, got %+v", ue)
	}
}
