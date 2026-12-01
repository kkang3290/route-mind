//go:build !console

package webui

import "net/http"

// Ordinary Go libraries, tests and migration builds never require Node/assets.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers(w)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"error":{"code":"console_not_built","message":"build the frontend and compile with -tags=console"}}`))
	})
}
