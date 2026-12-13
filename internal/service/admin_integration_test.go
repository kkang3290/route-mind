//go:build integration

package service

import (
	"context"
	"encoding/json"
	"github.com/kkang3290/route-mind/internal/config"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/data/postgres"
	"github.com/kkang3290/route-mind/internal/migration"
	"github.com/kkang3290/route-mind/internal/testutil"
	"github.com/kkang3290/route-mind/pkg/llm"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

const adminCredential = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func adminFixture(t *testing.T) http.Handler {
	t.Helper()
	ctx := context.Background()
	dsn, pool, schema := testutil.Database(t)
	migr, e := migration.Open(ctx, dsn, migration.Options{Schema: schema})
	if e != nil {
		t.Fatal(e)
	}
	defer migr.Close()
	if e = migr.Up(ctx); e != nil {
		t.Fatal(e)
	}
	m, e := postgres.NewManaged(pool, schema, cp.Registry{Connections: []cp.Connection{{ID: "p", Resource: "p", Format: "openai"}}}, "admin-test")
	if e != nil {
		t.Fatal(e)
	}
	if e = m.Bootstrap(ctx, cp.BootstrapSpec{Digest: cp.Digest("test"), ResourceEpoch: "admin-test", Document: cp.Document{Models: []llm.Model{{ID: "small", Provider: "p", Upstream: "native", MaxInputBytes: 4096, MaxOutputTokens: 1024}}, Agent: cp.AgentSettings{DecisionModel: "small", Models: []string{"small"}, Providers: []string{"p"}}}, Principals: []cp.BootstrapPrincipal{{ID: "alice", Models: []string{"small"}, Providers: []string{"p"}, KeyDigest: cp.Digest("inference-test")}}}); e != nil {
		t.Fatal(e)
	}
	h, e := NewAdmin(AdminOptions{Store: m, Config: config.Admin{Enabled: true, Origin: "https://admin.example", SessionSeconds: 28800, IdleSeconds: 1800}, Credential: adminCredential})
	if e != nil {
		t.Fatal(e)
	}
	return h
}
func adminCall(h http.Handler, method, path, body, origin, csrf string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://admin.example/admin/api/v1/"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func adminLogin(t *testing.T, h http.Handler) (*http.Cookie, string) {
	t.Helper()
	w := adminCall(h, "POST", "auth/login", `{"credential":"`+adminCredential+`"}`, "https://admin.example", "", nil)
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Domain != "" {
		t.Fatalf("unsafe cookie: %+v", cookies)
	}
	var response struct {
		Data cp.Session `json:"data"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &response); e != nil {
		t.Fatal(e)
	}
	if response.Data.CSRFToken == "" {
		t.Fatal("CSRF token absent")
	}
	return cookies[0], response.Data.CSRFToken
}
func TestAdminPolicyUpdateIsLiveAndRejectsStaleRevision(t *testing.T) {
	h := adminFixture(t)
	cookie, csrf := adminLogin(t, h)
	w := adminCall(h, "GET", "policies/projects/default", "", "", "", cookie)
	if w.Code != 200 {
		t.Fatalf("policy read: %d %s", w.Code, w.Body.String())
	}
	var old struct {
		Data cp.PolicyRecord `json:"data"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &old); e != nil {
		t.Fatal(e)
	}
	body := `{"revision":` + strconv.FormatInt(old.Data.Revision, 10) + `,"policy":{"monthly_budget_micros":123}}`
	w = adminCall(h, "PUT", "policies/projects/default", body, "https://admin.example", csrf, cookie)
	if w.Code != 200 {
		t.Fatalf("policy save: %d %s", w.Code, w.Body.String())
	}
	w = adminCall(h, "PUT", "policies/projects/default", body, "https://admin.example", csrf, cookie)
	if w.Code != 409 {
		t.Fatalf("stale policy accepted: %d %s", w.Code, w.Body.String())
	}
	w = adminCall(h, "GET", "projects/default", "", "", "", cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"monthly_budget_micros":123`) {
		t.Fatalf("policy not live on owner: %d %s", w.Code, w.Body.String())
	}
}
func TestAdminRejectsInferenceBearerAndCrossOriginLogin(t *testing.T) {
	h := adminFixture(t)
	r := httptest.NewRequest("GET", "https://admin.example/admin/api/v1/state", nil)
	r.Header.Set("Authorization", "Bearer inference-test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("inference key granted admin access: %d", w.Code)
	}
	w = adminCall(h, "POST", "auth/login", `{"credential":"`+adminCredential+`"}`, "https://attacker.example", "", nil)
	if w.Code != 403 || len(w.Result().Cookies()) != 0 {
		t.Fatal("cross-origin login accepted")
	}
}
func TestAdminMutationsRequireSessionOriginCSRFAndStrictDTO(t *testing.T) {
	h := adminFixture(t)
	cookie, csrf := adminLogin(t, h)
	body := `{"id":"project-x","parent_id":"default","name":"Project X"}`
	for _, input := range []struct{ origin, csrf string }{{"https://admin.example", ""}, {"https://attacker.example", csrf}, {"", csrf}} {
		w := adminCall(h, "POST", "projects", body, input.origin, input.csrf, cookie)
		if w.Code != 403 {
			t.Fatalf("mutation bypassed CSRF/origin: %d %s", w.Code, w.Body.String())
		}
	}
	w := adminCall(h, "POST", "projects", body, "https://admin.example", csrf, cookie)
	if w.Code != 201 || w.Header().Get("Location") == "" {
		t.Fatalf("project creation: %d %s", w.Code, w.Body.String())
	}
	w = adminCall(h, "POST", "projects", `{"name":"bad","base_url":"http://127.0.0.1/"}`, "https://admin.example", csrf, cookie)
	if w.Code != 400 {
		t.Fatalf("unknown DTO accepted: %d", w.Code)
	}
	w = adminCall(h, "GET", "not-an-api", "", "", "", cookie)
	if w.Code != 404 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatal("unknown API was swallowed by UI fallback")
	}
	w = adminCall(h, "POST", "auth/logout", `{}`, "https://admin.example", csrf, cookie)
	if w.Code != 204 {
		t.Fatalf("logout: %d %s", w.Code, w.Body.String())
	}
	w = adminCall(h, "GET", "state", "", "", "", cookie)
	if w.Code != 401 {
		t.Fatal("logged-out session remained usable")
	}
}
func TestAdminValidationRejectsHistoricalDeploymentRebinding(t *testing.T) {
	h := adminFixture(t)
	cookie, csrf := adminLogin(t, h)
	var rev struct {
		Data cp.Revision `json:"data"`
	}
	w := adminCall(h, "GET", "config-revisions/1", "", "", "", cookie)
	if e := json.Unmarshal(w.Body.Bytes(), &rev); e != nil {
		t.Fatal(e)
	}
	rev.Data.Document.Models[0].Upstream = "different-target"
	body, _ := json.Marshal(map[string]any{"document": rev.Data.Document, "source_revision": 1})
	w = adminCall(h, "POST", "config-revisions", string(body), "https://admin.example", csrf, cookie)
	if w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	if e := json.Unmarshal(w.Body.Bytes(), &rev); e != nil {
		t.Fatal(e)
	}
	w = adminCall(h, "POST", "config-revisions/"+strconv.FormatInt(rev.Data.ID, 10)+"/validation", `{}`, "https://admin.example", csrf, cookie)
	if w.Code != 409 {
		t.Fatalf("validation promised publishable immutable binding: %d %s", w.Code, w.Body.String())
	}
}

func TestAdminPublishesConfigurationAndServesRealReadModels(t *testing.T) {
	h := adminFixture(t)
	cookie, csrf := adminLogin(t, h)
	get := func(path string) *httptest.ResponseRecorder { return adminCall(h, "GET", path, "", "", "", cookie) }
	stateResponse := get("state")
	var state struct {
		Data cp.State `json:"data"`
	}
	if e := json.Unmarshal(stateResponse.Body.Bytes(), &state); e != nil {
		t.Fatal(e)
	}
	current := get("config-revisions/" + strconv.FormatInt(state.Data.DesiredRevision, 10))
	if current.Code != 200 {
		t.Fatalf("revision detail: %d %s", current.Code, current.Body.String())
	}
	var revision struct {
		Data cp.Revision `json:"data"`
	}
	if e := json.Unmarshal(current.Body.Bytes(), &revision); e != nil {
		t.Fatal(e)
	}
	body, _ := json.Marshal(map[string]any{"document": revision.Data.Document, "source_revision": revision.Data.ID})
	draft := adminCall(h, "POST", "config-revisions", string(body), "https://admin.example", csrf, cookie)
	if draft.Code != 201 {
		t.Fatalf("draft: %d %s", draft.Code, draft.Body.String())
	}
	if e := json.Unmarshal(draft.Body.Bytes(), &revision); e != nil {
		t.Fatal(e)
	}
	prefix := "config-revisions/" + strconv.FormatInt(revision.Data.ID, 10)
	validation := adminCall(h, "POST", prefix+"/validation", `{}`, "https://admin.example", csrf, cookie)
	if validation.Code != 200 {
		t.Fatalf("validation: %d %s", validation.Code, validation.Body.String())
	}
	body, _ = json.Marshal(map[string]int64{"version": revision.Data.Version, "expected_revision": state.Data.Revision})
	published := adminCall(h, "POST", prefix+"/publication", string(body), "https://admin.example", csrf, cookie)
	if published.Code != 200 {
		t.Fatalf("publication: %d %s", published.Code, published.Body.String())
	}
	for _, path := range []string{"config-revisions", "models", "deployments", "prices", "instances", "requests", "attempts", "usage"} {
		w := get(path)
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Errorf("read model %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	invalid := adminCall(h, "POST", "keys/not-a-collection", `{}`, "https://admin.example", csrf, cookie)
	if invalid.Code != 405 {
		t.Fatalf("unsupported method silently succeeded: %d", invalid.Code)
	}
}
func TestAdminRoutingResourceEditsAreDraftOnlyAndCASProtected(t *testing.T) {
	h := adminFixture(t)
	cookie, csrf := adminLogin(t, h)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		return adminCall(h, method, path, body, "https://admin.example", csrf, cookie)
	}
	var revision struct {
		Data cp.Revision `json:"data"`
	}
	w := call("GET", "config-revisions/1", "")
	if e := json.Unmarshal(w.Body.Bytes(), &revision); e != nil {
		t.Fatal(e)
	}
	body, _ := json.Marshal(map[string]any{"source_revision": 1, "document": revision.Data.Document})
	w = call("POST", "config-revisions", string(body))
	if w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	if e := json.Unmarshal(w.Body.Bytes(), &revision); e != nil {
		t.Fatal(e)
	}
	model := llm.Model{ID: "new-model", Provider: "p", Upstream: "native", MaxInputBytes: 4096, MaxOutputTokens: 1024}
	for _, edit := range []struct {
		path    string
		field   string
		value   any
		modelID string
	}{
		{"models/new-model", "model", model, ""},
		{"deployments/new-model@p", "deployment", llm.Deployment{ID: "new-model@p", Provider: "p", Resource: "p", Upstream: "native", Weight: 2}, "new-model"},
		{"prices/new-model@p", "price", llm.Price{Version: "test-v1", InputMicros: 123, OutputMicros: 456}, "new-model"},
	} {
		input := map[string]any{"revision_id": revision.Data.ID, "version": revision.Data.Version, edit.field: edit.value}
		if edit.modelID != "" {
			input["model_id"] = edit.modelID
		}
		body, _ = json.Marshal(input)
		w = call("PUT", edit.path, string(body))
		if w.Code != 200 {
			t.Fatalf("draft resource %s: %d %s", edit.path, w.Code, w.Body.String())
		}
		if e := json.Unmarshal(w.Body.Bytes(), &revision); e != nil {
			t.Fatal(e)
		}
		stale := call("PUT", edit.path, string(body))
		if stale.Code != 409 {
			t.Fatalf("stale resource mutation accepted: %d %s", stale.Code, stale.Body.String())
		}
	}
	w = call("GET", "models", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), `"new-model"`) {
		t.Fatalf("draft leaked into live route: %d %s", w.Code, w.Body.String())
	}
	found := false
	for _, model := range revision.Data.Document.Models {
		if model.ID == "new-model" {
			found = true
			if len(model.Deployments) != 1 || model.Deployments[0].Price == nil || model.Deployments[0].Price.InputMicros != 123 {
				t.Fatalf("resource edits lost: %+v", model)
			}
		}
	}
	if !found {
		t.Fatal("draft model missing")
	}
	body, _ = json.Marshal(map[string]any{"revision_id": 1, "version": 1, "model": model})
	w = call("PUT", "models/new-model", string(body))
	if w.Code != 409 {
		t.Fatalf("published revision was editable: %d %s", w.Code, w.Body.String())
	}
}

func TestAdminKeySecretIsOnlyReturnedOnce(t *testing.T) {
	h := adminFixture(t)
	cookie, csrf := adminLogin(t, h)
	w := adminCall(h, "POST", "keys", `{"principal_id":"alice","name":"Application"}`, "https://admin.example", csrf, cookie)
	if w.Code != 201 {
		t.Fatalf("key creation: %d %s", w.Code, w.Body.String())
	}
	var response struct {
		Data cp.KeyCreated `json:"data"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &response); e != nil {
		t.Fatal(e)
	}
	if response.Data.Secret == "" {
		t.Fatal("one-time key missing")
	}
	for _, path := range []string{"keys", "keys/" + response.Data.Key.ID, "audit-events"} {
		w = adminCall(h, "GET", path, "", "", "", cookie)
		if w.Code != 200 || strings.Contains(w.Body.String(), response.Data.Secret) {
			t.Fatalf("secret exposure at %s: %d %s", path, w.Code, w.Body.String())
		}
	}
}

func TestAdminNormalSignInsDoNotConsumeFailureQuota(t *testing.T) {
	h := adminFixture(t)
	for range 12 {
		adminLogin(t, h)
	}
}

func TestProxyIdentityBoundary(t *testing.T) {
	handler := adminFixture(t).(*adminHandler)
	r := httptest.NewRequest("POST", "https://admin.example/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "192.0.2.1, 192.0.2.3, 10.0.0.2")
	if got := handler.clientAddress(r); got != "10.0.0.1" {
		t.Fatalf("untrusted proxy: %s", got)
	}
	opts := handler.options
	opts.Config.TrustedProxyCIDRs = []string{"10.0.0.0/24"}
	trusted, err := NewAdmin(opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := trusted.(*adminHandler).clientAddress(r); got != "192.0.2.3" {
		t.Fatalf("wrong peer: %s", got)
	}
	opts.Config.TrustedProxyCIDRs = []string{"0.0.0.0/0"}
	if _, err := NewAdmin(opts); err == nil {
		t.Fatal("trusted every peer")
	}
}
func TestAdminFailedLoginBudget(t *testing.T) {
	h := adminFixture(t)
	for i := 0; i < 11; i++ {
		w := adminCall(h, "POST", "auth/login", `{"credential":"invalid"}`, "https://admin.example", "", nil)
		if i < 10 && w.Code != 401 || i == 10 && w.Code != 429 {
			t.Fatalf("attempt %d status %d", i, w.Code)
		}
	}
}
