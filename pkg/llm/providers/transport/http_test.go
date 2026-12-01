package transport_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/providers/transport"
)

func TestSuccessfulChatResponsesRetainSafeCorrelation(t *testing.T) {
	for _, stream := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("request-id", "supplier-success:123")
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			} else {
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
			}
		}))
		client, err := transport.New("openai", transport.Options{BaseURL: server.URL, AllowHTTP: true, APIKey: "disposable-fixture"})
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		req := llm.Request{Model: "native", MaxTokens: 32, Messages: []llm.Message{llm.TextMessage("user", "hi")}}
		var out llm.Response
		if stream {
			out, err = client.Stream(context.Background(), req, func(llm.Event) error { return nil })
		} else {
			out, err = client.Generate(context.Background(), req)
		}
		client.Close()
		server.Close()
		if err != nil || out.UpstreamRequestID != "supplier-success:123" {
			t.Fatalf("stream=%v correlation=%q error=%v", stream, out.UpstreamRequestID, err)
		}
	}
}

func TestFailedUpstreamResponsesRetainSafeCorrelationWithoutContent(t *testing.T) {
	for _, scenario := range []string{"status", "wrong-sse", "oversize", "read-failure", "unsafe-id"} {
		t.Run(scenario, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("x-request-id", "supplier-123")
				switch scenario {
				case "unsafe-id":
					w.Header().Set("x-request-id", "secret with spaces")
					w.WriteHeader(503)
				case "status":
					w.WriteHeader(429)
					fmt.Fprint(w, "secret-response-content")
				case "wrong-sse":
					fmt.Fprint(w, "not a stream")
				case "oversize":
					fmt.Fprint(w, strings.Repeat("x", (8<<20)+1))
				case "read-failure":
					w.Header().Set("Content-Length", "999")
					fmt.Fprint(w, "short")
				}
			}))
			defer server.Close()
			client, e := transport.New("openai", transport.Options{BaseURL: server.URL, AllowHTTP: true, APIKey: "disposable-fixture"})
			if e != nil {
				t.Fatal(e)
			}
			defer client.Close()
			req := llm.Request{Model: "native", MaxTokens: 32, Messages: []llm.Message{llm.TextMessage("user", "hi")}}
			var out llm.Response
			if scenario == "wrong-sse" {
				out, e = client.Stream(context.Background(), req, func(llm.Event) error { return nil })
			} else {
				out, e = client.Generate(context.Background(), req)
			}
			want := "supplier-123"
			if scenario == "unsafe-id" {
				want = ""
			}
			if e == nil || out.UpstreamRequestID != want {
				t.Fatalf("lost or unsafe correlation: id=%q error=%v", out.UpstreamRequestID, e)
			}
			if scenario == "status" || scenario == "oversize" || scenario == "read-failure" {
				embedded, err := client.Embed(context.Background(), llm.EmbeddingRequest{Model: "native", Input: []string{"hi"}})
				if err == nil || embedded.UpstreamRequestID != "supplier-123" {
					t.Fatalf("embedding lost failure correlation: %+v %v", embedded, err)
				}
			}
			if strings.Contains(e.Error(), "secret") {
				t.Fatal("upstream body leaked through error")
			}
		})
	}
}
