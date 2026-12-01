package controlplane_test

import (
	"encoding/json"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"strings"
	"testing"
)

func TestAdminContractIsDeterministicAndDocumentsCreationStatuses(t *testing.T) {
	first, _ := json.Marshal(cp.AdminContract())
	for range 10 {
		next, _ := json.Marshal(cp.AdminContract())
		if string(next) != string(first) {
			t.Fatal("contract generation is nondeterministic")
		}
	}
	doc := cp.AdminContract()
	paths := doc["paths"].(map[string]any)
	for path, status := range map[string]string{"/keys": "201", "/tenants": "201", "/projects": "201", "/principals": "201", "/config-revisions": "201", "/auth/logout": "204", "/keys/{id}/rotation": "201", "/keys/{id}/revocation": "204"} {
		op := paths[path].(map[string]any)["post"].(map[string]any)
		responses := op["responses"].(map[string]any)
		if responses[status] == nil || responses["200"] != nil {
			t.Fatalf("%s missing HTTP %s or retains HTTP 200", path, status)
		}
		if status == "204" && responses[status].(map[string]any)["content"] != nil {
			t.Fatalf("%s documents a body for HTTP 204", path)
		}
	}
}
func TestAdminContractDistinguishesAgentAndQuotaLimits(t *testing.T) {
	schemas := cp.AdminContract()["components"].(map[string]any)["schemas"].(map[string]any)
	limits := schemas["AgentSettings"].(map[string]any)["properties"].(map[string]any)["limits"].(map[string]any)
	if limits["$ref"] != "#/components/schemas/AgentLimits" {
		t.Fatalf("agent limits confused with quotas: %v", limits)
	}
	props := schemas["AgentLimits"].(map[string]any)["properties"].(map[string]any)
	if props["max_calls"] == nil {
		t.Fatal("agent execution limits missing")
	}
}
func TestAdminContractPreservesNullPermissionInheritance(t *testing.T) {
	schemas := cp.AdminContract()["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"Entity", "EntityInput", "KeyInfo", "KeyInput"} {
		for _, key := range []string{"models", "providers"} {
			field := schemas[name].(map[string]any)["properties"].(map[string]any)[key].(map[string]any)
			if field["anyOf"] == nil {
				t.Fatalf("%s.%s loses null=inherit permission contract", name, key)
			}
		}
	}
	field := schemas["Document"].(map[string]any)["properties"].(map[string]any)["models"].(map[string]any)
	if field["type"] != "array" || field["anyOf"] != nil {
		t.Fatal("ordinary model arrays must not become nullable")
	}
}
func TestAdminContractIncludesSafeDTOsAndIndependentSessionSecurity(t *testing.T) {
	b, e := json.Marshal(cp.AdminContract())
	if e != nil {
		t.Fatal(e)
	}
	var doc map[string]any
	if e = json.Unmarshal(b, &doc); e != nil {
		t.Fatal(e)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"Entity", "EntityInput", "KeyInfo", "KeyCreated", "Document", "Revision", "UsageReport", "RequestRecord", "AttemptRecord", "Session", "PolicyRecord"} {
		if schemas[name] == nil {
			t.Fatalf("missing DTO: %s", name)
		}
	}
	key, _ := json.Marshal(schemas["KeyInfo"])
	if strings.Contains(string(key), "digest") || strings.Contains(string(key), "secret") {
		t.Fatal("key metadata contract exposes credential")
	}
	props := schemas["UsageTotals"].(map[string]any)["properties"].(map[string]any)
	if props["cost_micros"].(map[string]any)["type"] != "string" {
		t.Fatal("aggregate monetary precision lost")
	}
	if !strings.Contains(string(b), "/policies/{scope}/{id}") || !strings.Contains(string(b), "adminSession") {
		t.Fatal("policy route or session security missing")
	}
}
