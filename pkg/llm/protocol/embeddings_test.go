package protocol_test

import (
	"encoding/json"
	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/protocol"
	"testing"
)

func TestEmbeddingWireContractIsStrictAndPreservesKnownUsageOnBadData(t *testing.T) {
	for _, input := range []string{`"hello"`, `["hello","world"]`} {
		r, e := protocol.DecodeEmbeddingRequest([]byte(`{"model":"e","input":` + input + `,"encoding_format":"float"}`))
		if e != nil || len(r.Input) == 0 {
			t.Fatalf("string input rejected: %+v %v", r, e)
		}
	}
	for _, body := range []string{`{"model":"e","input":[1,2]}`, `{"model":"auto","input":"x"}`, `{"model":"e","input":"x","stream":true}`, `{"model":"e","input":"x","encoding_format":"base64"}`, `{"model":"e","input":null}`, `{"model":"e","input":"x","dimensions":null}`} {
		if _, e := protocol.DecodeEmbeddingRequest([]byte(body)); e == nil {
			t.Fatalf("unsupported input accepted: %s", body)
		}
	}
	r := llm.EmbeddingRequest{Model: "e", Input: []string{"x"}}
	v, e := protocol.DecodeEmbeddingResponse(r, []byte(`{"object":"list","data":[{"object":"embedding","index":1,"embedding":[1,2]}],"model":"native","usage":{"prompt_tokens":3,"total_tokens":3}}`))
	if e == nil || !v.Usage.Known || v.Usage.InputTokens != 3 {
		t.Fatalf("bad vectors must not erase usage: %+v %v", v, e)
	}
	b, e := protocol.EncodeEmbeddingResponse(llm.EmbeddingResponse{Model: "e", Data: []llm.Embedding{{Index: 0, Embedding: []float64{1, 2}}}, Usage: llm.Usage{Known: true, InputTokens: 3}})
	if e != nil {
		t.Fatal(e)
	}
	var out struct {
		Object string
		Usage  struct {
			Prompt int `json:"prompt_tokens"`
			Total  int `json:"total_tokens"`
		}
	}
	if json.Unmarshal(b, &out) != nil || out.Object != "list" || out.Usage.Prompt != 3 || out.Usage.Total != 3 {
		t.Fatalf("invalid OpenAI envelope: %s", b)
	}
}
