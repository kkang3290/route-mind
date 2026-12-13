// Package webui serves the console independently from the JSON API boundary.
package webui

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

const policy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; font-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

func headers(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", policy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-store")
}
func missing(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(404)
	_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"console resource not found"}}`))
}
func New(assets fs.FS) http.Handler {
	files := http.FileServerFS(assets)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers(w)
		if r.Method != "GET" && r.Method != "HEAD" {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(405)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/admin/") || strings.HasPrefix(r.URL.Path, "/admin/api/") {
			missing(w)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/admin/")
		if name != "" && !fs.ValidPath(name) {
			missing(w)
			return
		}
		if name == "" || name == "index.html" {
			serveIndex(w, r, assets)
			return
		}
		if strings.HasPrefix(name, "assets/") {
			if info, e := fs.Stat(assets, name); e != nil || info.IsDir() {
				missing(w)
				return
			}
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			clone := r.Clone(r.Context())
			u := *r.URL
			u.Path = "/" + name
			clone.URL = &u
			files.ServeHTTP(w, clone)
			return
		}
		if path.Ext(name) == "" && strings.Contains(r.Header.Get("Accept"), "text/html") {
			serveIndex(w, r, assets)
			return
		}
		missing(w)
	})
}
func serveIndex(w http.ResponseWriter, r *http.Request, assets fs.FS) {
	b, e := fs.ReadFile(assets, "index.html")
	if e != nil {
		w.WriteHeader(503)
		return
	}
	random := make([]byte, 18)
	if _, err := rand.Read(random); err != nil {
		w.WriteHeader(503)
		return
	}
	nonce := base64.RawStdEncoding.EncodeToString(random)
	b = bytes.ReplaceAll(b, []byte("ROUTE_MIND_NONCE"), []byte(nonce))
	w.Header().Set("Content-Security-Policy", strings.Replace(policy, "style-src 'self'", "style-src 'self' 'nonce-"+nonce+"'", 1))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method != "HEAD" {
		_, _ = w.Write(b)
	}
}
