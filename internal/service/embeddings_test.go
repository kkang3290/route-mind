package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/providers/openai"
	"github.com/kkang3290/route-mind/pkg/llm/providers/transport"
)

func TestManagedEmbeddingsUseInferenceAdmissionAndNativeUpstream(t *testing.T) {
	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/embeddings" {
			t.Error("wrong upstream endpoint")
		}
		fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,2]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`)
	}))
	defer up.Close()
	p, e := openai.New(transport.Options{BaseURL: up.URL + "/v1", AllowHTTP: true, APIKey: "local"})
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	c, e := llm.NewCatalog([]llm.Model{{ID: "small", Kind: "embedding", Provider: "p", Upstream: "native", MaxInputBytes: 4096}})
	if e != nil {
		t.Fatal(e)
	}
	g, e := llm.NewGateway(c, map[string]llm.Provider{"p": p}, llm.GatewayOptions{})
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := boundary(t, nil)
	h := raw.(*Handler)
	h.app.Catalog = c
	h.app.Gateway = g
	m := &managedBoundary{}
	h.options.Managed = m
	for _, denied := range []bool{false, true} {
		m.denyStart = denied
		r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"small","input":"hello"}`))
		r.Header.Set("Authorization", "Bearer dynamic-key")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if denied {
			if w.Code != 429 || calls != 1 {
				t.Fatalf("embedding budget bypass: %d calls=%d %s", w.Code, calls, w.Body.String())
			}
		} else if w.Code != 200 || calls != 1 || m.request.Route != "/v1/embeddings" || m.end.Status != "completed" || !strings.Contains(w.Body.String(), `"object":"embedding"`) {
			t.Fatalf("embedding boundary: %d %s request=%+v end=%+v calls=%d", w.Code, w.Body.String(), m.request, m.end, calls)
		}
	}
}
