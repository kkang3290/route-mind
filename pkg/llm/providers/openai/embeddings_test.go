package openai_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/providers/openai"
	"github.com/kkang3290/route-mind/pkg/llm/providers/transport"
)

func TestEmbeddingsUseBoundedSharedHTTPTransport(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || r.URL.Path != "/v1/embeddings" || r.Header.Get("Authorization") != "Bearer local-test" || body["encoding_format"] != "float" {
			t.Error("invalid embedding upstream contract")
		}
		w.Header().Set("X-Request-ID", "upstream-embedding-123")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"index":0,"embedding":[0.2,0.3]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`))
	}))
	defer server.Close()
	p, e := openai.New(transport.Options{BaseURL: server.URL + "/v1", AllowHTTP: true, APIKey: "local-test"})
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	v, e := p.Embed(context.Background(), llm.EmbeddingRequest{Model: "native", Input: []string{"hi"}, Dimensions: 2})
	if v.UpstreamRequestID != "upstream-embedding-123" {
		t.Fatalf("upstream header correlation lost: %+v", v)
	}
	if e != nil || calls != 1 || !v.Usage.Known || len(v.Data) != 1 || len(v.Data[0].Embedding) != 2 {
		t.Fatalf("embedding transport: %+v %v calls=%d", v, e, calls)
	}
}
