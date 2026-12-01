package app

import (
	"github.com/kkang3290/route-mind/internal/config"
	"testing"
)

func TestRetryPolicyDoesNotChangeInfrastructureEpoch(t *testing.T) {
	r := &config.Runtime{Config: config.Config{Gateway: config.Gateway{Retries: 1}}}
	_, before := bootstrapManifest(r)
	r.Config.Gateway.Retries = 2
	_, after := bootstrapManifest(r)
	if before.ResourceEpoch != after.ResourceEpoch {
		t.Fatal("retry-only policy unnecessarily requires resource drain")
	}
	r.Config.Gateway.ProviderConcurrent = 4
	_, changed := bootstrapManifest(r)
	if changed.ResourceEpoch == after.ResourceEpoch {
		t.Fatal("capacity change escaped epoch fencing")
	}
}

func TestBootstrapManifestPreservesSharedOperatorPools(t *testing.T) {
	r := &config.Runtime{Config: config.Config{Providers: []config.Provider{{ID: "p", Resource: "shared", Format: "openai"}, {ID: "q", Resource: "shared", Format: "openai"}}}}
	registry, _ := bootstrapManifest(r)
	if len(registry.Resources) != 1 || registry.Resources[0].ID != "shared" || len(registry.Resources[0].Providers) != 2 {
		t.Fatalf("pool split during bootstrap: %+v", registry)
	}
	for _, c := range registry.Connections {
		if c.Resource != "shared" {
			t.Fatalf("connection escaped pool: %+v", c)
		}
	}
}
