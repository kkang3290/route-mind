package protocol_test

import (
	"bytes"
	"github.com/kkang3290/route-mind/pkg/llm/protocol"
	"testing"
)

func TestStructuredOutputWireRoundTripRejectsUnsupportedMappings(t *testing.T) {
	body := []byte(`{"model":"small","messages":[{"role":"user","content":"answer"}],"response_format":{"type":"json_schema","json_schema":{"name":"result","strict":true,"schema":{"type":"object"}}}}`)
	r, _, e := protocol.DecodeRequest("openai", body)
	if e != nil || r.ResponseFormat == nil {
		t.Fatalf("structured input missing: %v", e)
	}
	encoded, e := protocol.EncodeRequest("openai", r, false)
	if e != nil || !bytes.Contains(encoded, []byte(`"response_format"`)) {
		t.Fatalf("format stripped upstream: %s %v", encoded, e)
	}
	if _, e = protocol.EncodeRequest("anthropic", r, false); e == nil {
		t.Fatal("unsupported strict profile silently translated")
	}
	if _, _, e = protocol.DecodeRequest("openai", bytes.Replace(body, []byte(`"strict":true`), []byte(`"strict":false`), 1)); e == nil {
		t.Fatal("non-strict schema silently accepted")
	}
	if _, _, e = protocol.DecodeRequest("openai", bytes.Replace(body, []byte(`"response_format":`), []byte(`"stream":true,"response_format":`), 1)); e == nil {
		t.Fatal("unverifiable structured stream accepted")
	}
}
func TestRefusalRetainsValidatedUsage(t *testing.T) {
	v, e := protocol.DecodeResponse("openai", []byte(`{"choices":[{"message":{"role":"assistant","content":null,"refusal":"cannot comply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`))
	if e == nil || !v.Usage.Known || v.Usage.InputTokens != 4 || v.Usage.OutputTokens != 2 {
		t.Fatalf("refusal became successful or free: %+v %v", v, e)
	}
}
