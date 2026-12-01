package llm_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kkang3290/route-mind/pkg/llm"
)

// Candidate fanout must not multiply full-request serialization allocations.
func BenchmarkDeploymentPermissionInputSize(b *testing.B) {
	for _, count := range []int{1, 32} {
		b.Run(fmt.Sprintf("deployments-%d", count), func(b *testing.B) {
			model := llm.Model{Deployments: make([]llm.Deployment, count)}
			for i := range model.Deployments {
				model.Deployments[i] = llm.Deployment{Provider: "p", MaxInputBytes: 1, MaxOutputTokens: 32}
			}
			req := llm.Request{Model: "large", MaxTokens: 16, Messages: []llm.Message{llm.TextMessage("user", strings.Repeat("x", 1<<19))}}
			b.ReportAllocs()
			for b.Loop() {
				if model.PermitsRequest(req, false, nil) {
					b.Fatal("oversize input was permitted")
				}
			}
		})
	}
}
