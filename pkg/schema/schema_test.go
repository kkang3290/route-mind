package schema_test

import (
	"github.com/kkang3290/route-mind/pkg/schema"
	"strings"
	"testing"
)

func TestSharedSchemaRejectsRemoteReferencesAndBoundsComplexity(t *testing.T) {
	for _, s := range []string{`{"$ref":"https://example.com/schema"}`, `{"$dynamicRef":"file:///etc/passwd"}`, strings.Repeat("[", 34) + "0" + strings.Repeat("]", 34), strings.Repeat(" ", 32769) + `{}`} {
		if _, e := schema.Compile([]byte(s)); e == nil {
			t.Fatalf("unsafe schema accepted: %.100s", s)
		}
	}
	compiled, e := schema.Compile([]byte(`{"type":"object","required":["ok"],"properties":{"ok":{"type":"boolean"}},"additionalProperties":false}`))
	if e != nil {
		t.Fatal(e)
	}
	if e = schema.Validate(compiled, []byte(`{"ok":true}`)); e != nil {
		t.Fatal(e)
	}
	for _, v := range []string{`{"ok":"true"}`, `{} {}`, `{"ok":true,"other":1}`, strings.Repeat("[", 34) + "0" + strings.Repeat("]", 34)} {
		if schema.Validate(compiled, []byte(v)) == nil {
			t.Fatalf("invalid output accepted: %.100s", v)
		}
	}
}
