package redis

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"testing"
)

func TestCoordinationKeysPreservePoolIdentityAndDeploymentCircuitBinding(t *testing.T) {
	c := &Coordinator{prefix: "rm:{v2:test}:", policy: Policy{Resources: map[string]string{"p": "shared"}}}
	hash := func(s string) string { v := sha256.Sum256([]byte(s)); return hex.EncodeToString(v[:]) }
	for _, tc := range []struct{ kind, scope, circuit, subject, state string }{
		{"request", "alice", "", "alice", "bucket:" + hash("alice")},
		{"upstream", "p", "", "shared", "circuit:" + hash("shared")},
		{"upstream", "p", `["d","p","native"]`, "shared", "circuit:" + hash(`["d","p","native"]`)},
	} {
		want := []string{c.prefix + "policy", c.prefix + tc.kind + ":global", c.prefix + tc.kind + ":scope:" + hash(tc.subject), c.prefix + tc.kind + ":" + tc.state, c.prefix + tc.kind + ":permit:operation"}
		if got := c.keys(tc.kind, tc.scope, "operation", tc.circuit); !reflect.DeepEqual(got, want) {
			t.Fatalf("keys=%v want=%v", got, want)
		}
	}
}
