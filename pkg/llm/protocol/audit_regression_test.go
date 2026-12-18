package protocol_test

import (
	"strings"
	"testing"

	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/protocol"
)

func TestOpenAIStreamAcceptsNullReasoningAndNullError(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"id":"c1","model":"m","error":null,"choices":[{"index":0,"delta":{"content":"hi","reasoning_content":null},"finish_reason":null}]}`,
		``,
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"content":"!","reasoning_content":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	out, err := protocol.DecodeStream("openai", strings.NewReader(sse), func(llm.Event) error { return nil })
	if err != nil {
		t.Fatalf("unexpected stream decode error: %v", err)
	}
	if out.Text() != "hi!" || out.FinishReason != "stop" {
		t.Fatalf("unexpected decoded response: %+v", out)
	}
}
