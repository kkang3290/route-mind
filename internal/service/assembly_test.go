package service

import (
	"sync/atomic"
	"testing"

	"github.com/kkang3290/route-mind/internal/config"
	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func TestServiceRequiresEngineExceptForStaticGatewayWithoutRunStore(t *testing.T) {
	catalog, err := llm.NewCatalog([]llm.Model{{ID: "small", Provider: "p", Upstream: "native", MaxInputBytes: 4096, MaxOutputTokens: 1024}})
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := llm.NewGateway(catalog, map[string]llm.Provider{"p": boundaryProvider{new(atomic.Int64)}}, llm.GatewayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	options := Options{Server: config.Server{Address: "127.0.0.1:0", AllowInsecureLocal: true}}
	for _, tc := range []struct {
		name    string
		only    bool
		store   agent.RunStore
		allowed bool
	}{
		{name: "full"},
		{name: "static", only: true, allowed: true},
		{name: "static-with-store", only: true, store: struct{ agent.RunStore }{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(options, Dependencies{Catalog: catalog, Gateway: gateway, GatewayOnly: tc.only, Store: tc.store})
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%v error=%v", tc.allowed, err)
			}
		})
	}
}
