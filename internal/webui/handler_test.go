package webui_test

import (
	"github.com/kkang3290/route-mind/internal/webui"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestConsoleFallbackNeverSwallowsAPIOrMissingAssets(t *testing.T) {
	handler := webui.New(fstest.MapFS{"index.html": {Data: []byte(`<html><div id="root"></div></html>`)}, "assets/app.js": {Data: []byte(`console.log("ui")`)}})
	for _, tc := range []struct {
		path, accept string
		status       int
		html         bool
	}{{"/admin/models", "text/html", 200, true}, {"/admin/api/v1/missing", "text/html", 404, false}, {"/admin/assets/missing.js", "text/html", 404, false}, {"/admin/models", "application/json", 404, false}, {"/admin/assets/app.js", "*/*", 200, false}} {
		r := httptest.NewRequest("GET", tc.path, nil)
		r.Header.Set("Accept", tc.accept)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status || strings.Contains(w.Body.String(), `id="root"`) != tc.html {
			t.Fatalf("UI fallback %s: %d %s", tc.path, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") || strings.Contains(w.Header().Get("Content-Security-Policy"), "unsafe-inline") {
			t.Fatal("unsafe UI CSP")
		}
	}
}
