package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kkang3290/route-mind/internal/config"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/internal/data/postgres"
	"github.com/kkang3290/route-mind/pkg/llm"
)

type AdminOptions struct {
	Limiter interface {
		LoginFailures(context.Context, string, int, bool) error
	}
	Store      *postgres.Managed
	Config     config.Admin
	Credential string
}
type adminHandler struct {
	proxies                             []netip.Prefix
	options                             AdminOptions
	host, cookieName, cookiePath, epoch string
	secure                              bool
	slots                               chan struct{}
}

func NewAdmin(o AdminOptions) (http.Handler, error) {
	u, e := url.Parse(o.Config.Origin)
	if o.Store == nil || !o.Config.Enabled || len(o.Credential) < 32 || e != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, llm.Invalid("invalid admin configuration")
	}
	secure := u.Scheme == "https"
	if !secure {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "http" || !o.Config.AllowInsecureLocal || ip == nil || !ip.IsLoopback() {
			return nil, llm.Invalid("admin origin requires HTTPS or explicit literal-loopback development")
		}
	}
	if o.Config.SessionSeconds < 300 || o.Config.SessionSeconds > 86400 || o.Config.IdleSeconds < 60 || o.Config.IdleSeconds > o.Config.SessionSeconds {
		return nil, llm.Invalid("invalid session lifetime")
	}
	name, path := "__Host-route_mind_admin", "/"
	if !secure {
		name = "route_mind_admin_dev"
		path = "/admin/"
	}
	proxies, err := o.Config.ProxyNetworks()
	if err != nil {
		return nil, err
	}
	if o.Limiter == nil {
		o.Limiter = o.Store
	}
	return &adminHandler{proxies: proxies, options: o, host: u.Host, cookieName: name, cookiePath: path, secure: secure, epoch: cp.Digest(o.Credential), slots: make(chan struct{}, 32)}, nil
}
func (h *adminHandler) ServeHTTP(raw http.ResponseWriter, r *http.Request) {
	w := &responseWriter{ResponseWriter: raw}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	if h.secure {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
	defer func() {
		if recover() != nil && w.status == 0 {
			writeError(w, "openai", llm.Failure("internal_error", "internal error", 500))
		}
	}()
	if !strings.EqualFold(r.Host, h.host) {
		writeError(w, "openai", llm.Failure("permission_denied", "admin host does not match canonical origin", 403))
		return
	}
	if r.Method != "GET" && r.Header.Get("Origin") != h.options.Config.Origin {
		writeError(w, "openai", llm.Failure("permission_denied", "exact canonical Origin is required", 403))
		return
	}
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" && sfs != "none" {
		writeError(w, "openai", llm.Failure("permission_denied", "cross-site administration is forbidden", 403))
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		writeError(w, "openai", llm.Failure("overloaded", "admin capacity reached", 503))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	w.requestContext = ctx
	if deadline, ok := ctx.Deadline(); ok {
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(deadline)
		_ = rc.SetWriteDeadline(deadline)
	}
	interrupted := make(chan struct{})
	stopInterrupt := context.AfterFunc(ctx, func() { defer close(interrupted); w.interruptIO() })
	defer func() {
		if !stopInterrupt() {
			<-interrupted
		}
	}()
	r = r.WithContext(ctx)
	path := strings.TrimPrefix(r.URL.Path, "/admin/api/v1/")
	if path == "auth/login" || path == "auth/activate" {
		h.login(w, r)
		return
	}
	cookie, e := r.Cookie(h.cookieName)
	if e != nil || len(r.CookiesNamed(h.cookieName)) != 1 {
		writeError(w, "openai", llm.Failure("unauthorized", "admin session required", 401))
		return
	}
	csrf := ""
	if r.Method != "GET" {
		csrf = r.Header.Get("X-CSRF-Token")
		if csrf == "" {
			writeError(w, "openai", llm.Failure("permission_denied", "CSRF token required", 403))
			return
		}
	}
	session, e := h.options.Store.Session(ctx, cookie.Value, h.epoch, csrf, time.Duration(h.options.Config.IdleSeconds)*time.Second)
	if e != nil {
		writeError(w, "openai", e)
		return
	}
	if path == "auth/session" {
		if method(w, r, "GET") {
			adminData(w, 200, session)
		}
		return
	}
	if path == "auth/logout" {
		if !method(w, r, "POST") {
			return
		}
		if e = h.options.Store.RevokeSession(ctx, cookie.Value, h.epoch); e != nil {
			writeError(w, "openai", e)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: h.cookieName, Path: h.cookiePath, MaxAge: -1, HttpOnly: true, Secure: h.secure, SameSite: http.SameSiteStrictMode})
		w.WriteHeader(204)
		return
	}
	if h.workspace(w, r, path, session) {
		return
	}
	if !session.Platform {
		writeError(w, "openai", llm.Failure("permission_denied", "需要平台管理权限", 403))
		return
	}
	actor := session.UserID
	if actor == "" {
		actor = session.ID
	}
	h.resource(w, r, path, actor)
}
func (h *adminHandler) login(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	ip := h.clientAddress(r)
	// Only invalid credentials consume quota. In-flight password work has
	// separate per-process concurrency limits (admin slots and hash slots).
	network := cp.Digest("network:" + ip)
	account := ""
	accountLimit := 10
	check := func(scope string, limit int) bool {
		if err := h.options.Limiter.LoginFailures(r.Context(), scope, limit, false); err != nil {
			writeError(w, "openai", err)
			return false
		}
		return true
	}
	reject := func(cause error) {
		c, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Second)
		defer cancel()
		if e := h.options.Limiter.LoginFailures(c, network, 900, true); e != nil {
			cause = e
		}
		if account != "" {
			if e := h.options.Limiter.LoginFailures(c, account, accountLimit, true); e != nil {
				cause = e
			}
		}
		writeError(w, "openai", cause)
	}
	if !check(network, 900) {
		return
	}
	if strings.HasSuffix(r.URL.Path, "/auth/activate") {
		account = cp.Digest("activate:" + ip)
		accountLimit = 20
		if !check(account, accountLimit) {
			return
		}
		var in struct {
			Token    string `json:"token"`
			Password string `json:"password"`
		}
		if !adminDecode(w, r, &in, 16384) {
			return
		}
		if err := h.options.Store.Activate(r.Context(), in.Token, in.Password); err != nil {
			if llm.AsError(err).Status == 400 {
				reject(err)
			} else {
				writeError(w, "openai", err)
			}
			return
		}
		w.WriteHeader(204)
		return
	}
	var in cp.LoginInput
	if !adminDecode(w, r, &in, 16384) {
		return
	}
	var uid, hash string
	var e error
	if in.Login != "" {
		account = cp.Digest("account:" + strings.ToLower(strings.TrimSpace(in.Login)))
		if !check(account, 10) {
			return
		}
		uid, hash, e = h.options.Store.VerifyPassword(r.Context(), in.Login, in.Credential)
		if e != nil {
			if llm.AsError(e).Status == 401 {
				reject(e)
			} else {
				writeError(w, "openai", e)
			}
			return
		}
	} else {
		account = cp.Digest("bootstrap:" + ip)
		if !check(account, 10) {
			return
		}
		actual, want := sha256.Sum256([]byte(in.Credential)), sha256.Sum256([]byte(h.options.Credential))
		if subtle.ConstantTimeCompare(actual[:], want[:]) != 1 {
			reject(llm.Failure("unauthorized", "invalid admin credential", 401))
			return
		}
	}
	token, s, e := h.options.Store.LoginSession(r.Context(), h.epoch, time.Duration(h.options.Config.SessionSeconds)*time.Second, time.Duration(h.options.Config.IdleSeconds)*time.Second, uid, hash)
	if e != nil {
		if in.Login == "" && llm.AsError(e).Status == 401 {
			reject(llm.Failure("unauthorized", "invalid admin credential", 401))
			return
		}
		writeError(w, "openai", e)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: h.cookieName, Value: token, Path: h.cookiePath, HttpOnly: true, Secure: h.secure, SameSite: http.SameSiteStrictMode, MaxAge: h.options.Config.SessionSeconds})
	adminData(w, 200, s)
}
func adminData(w http.ResponseWriter, status int, data any) {
	writeJSON(w, status, map[string]any{"data": data})
}
func adminDecode(w http.ResponseWriter, r *http.Request, dst any, max int) bool {
	b, e := readBody(w, r, max)
	if e == nil {
		e = decodeStrict(b, dst)
	}
	if e != nil {
		writeError(w, "openai", e)
		return false
	}
	return true
}
func adminQuery(r *http.Request) (cp.Query, error) {
	var q cp.Query
	allowed := map[string]bool{"cursor": true, "limit": true, "project_id": true, "model": true, "state": true, "request_id": true, "from": true, "to": true}
	values, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return q, llm.Invalid("invalid query")
	}
	for k, v := range values {
		if !allowed[k] || len(v) != 1 || len(v[0]) > 1024 {
			return q, llm.Invalid("unsupported or repeated query parameter")
		}
	}
	q.Cursor = values.Get("cursor")
	q.ProjectID = values.Get("project_id")
	q.Model = values.Get("model")
	q.State = values.Get("state")
	q.RequestID = values.Get("request_id")
	q.Limit = 50
	if s := values.Get("limit"); s != "" {
		q.Limit, e = strconv.Atoi(s)
		if e != nil || q.Limit < 1 || q.Limit > 200 {
			return q, llm.Invalid("limit must be between 1 and 200")
		}
	}
	q.To = time.Now().UTC()
	q.From = q.To.Add(-24 * time.Hour)
	for name, dst := range map[string]*time.Time{"from": &q.From, "to": &q.To} {
		if s := values.Get(name); s != "" {
			*dst, e = time.Parse(time.RFC3339, s)
			if e != nil {
				return q, llm.Invalid("from/to must be RFC3339 timestamps")
			}
		}
	}
	if !q.To.After(q.From) || q.To.Sub(q.From) > 31*24*time.Hour || q.To.After(time.Now().Add(5*time.Minute)) {
		return q, llm.Invalid("query time range must be positive and at most 31 days")
	}
	for _, s := range []string{q.ProjectID, q.Model, q.RequestID} {
		if s != "" && !cp.ValidID(s) {
			return q, llm.Invalid("invalid query resource identity")
		}
	}
	return q, nil
}
func (h *adminHandler) resource(w http.ResponseWriter, r *http.Request, path, actor string) {
	parts := strings.Split(path, "/")
	kind := parts[0]
	id := ""
	if len(parts) > 1 {
		id = parts[1]
	}
	m := h.options.Store
	q, e := adminQuery(r)
	if e != nil {
		writeError(w, "openai", e)
		return
	}
	if kind == "policies" && len(parts) == 3 {
		switch r.Method {
		case "GET":
			v, e := m.Policy(r.Context(), parts[1], parts[2])
			adminReply(w, v, e)
		case "PUT":
			var in struct {
				Revision int64     `json:"revision"`
				Policy   cp.Policy `json:"policy"`
			}
			if adminDecode(w, r, &in, 65536) {
				v, e := m.UpdatePolicy(r.Context(), parts[1], parts[2], in.Revision, in.Policy, actor)
				adminReply(w, v, e)
			}
		default:
			w.Header().Set("Allow", "GET, PUT")
			writeError(w, "openai", llm.Failure("method_not_allowed", "method not allowed", 405))
		}
		return
	}
	if kind == "tenants" || kind == "projects" || kind == "principals" {
		if len(parts) > 2 {
			writeError(w, "openai", llm.Failure("not_found", "admin route not found", 404))
			return
		}
		switch r.Method {
		case "GET":
			if id == "" {
				v, e := m.Entities(r.Context(), kind, q)
				adminPageReply(w, v, e)
			} else {
				v, e := m.Entity(r.Context(), kind, id)
				adminReply(w, v, e)
			}
		case "POST", "PUT":
			if r.Method == "POST" && id != "" || r.Method == "PUT" && id == "" {
				writeError(w, "openai", llm.Invalid("create uses collection POST; replace uses resource PUT"))
				return
			}
			var in cp.EntityInput
			if !adminDecode(w, r, &in, 65536) {
				return
			}
			v, e := m.PutEntity(r.Context(), kind, id, in, actor)
			if e != nil {
				writeError(w, "openai", e)
				return
			}
			status := 200
			if id == "" {
				status = 201
				w.Header().Set("Location", "/admin/api/v1/"+kind+"/"+v.ID)
			}
			adminData(w, status, v)
		default:
			w.Header().Set("Allow", "GET, POST, PUT")
			writeError(w, "openai", llm.Failure("method_not_allowed", "method not allowed", 405))
		}
		return
	}
	if kind == "keys" {
		if len(parts) == 3 {
			if !method(w, r, "POST") {
				return
			}
			switch parts[2] {
			case "revocation":
				var in struct {
					Revision int64 `json:"revision"`
				}
				if !adminDecode(w, r, &in, 4096) {
					return
				}
				e = m.RevokeKey(r.Context(), id, in.Revision, actor)
				if e == nil {
					w.WriteHeader(204)
					return
				}
			case "rotation":
				var in struct {
					Revision  int64 `json:"revision"`
					RevokeOld bool  `json:"revoke_old,omitempty"`
				}
				if !adminDecode(w, r, &in, 4096) {
					return
				}
				v, err := m.RotateKey(r.Context(), id, in.Revision, in.RevokeOld, actor)
				if err == nil {
					w.Header().Set("Location", "/admin/api/v1/keys/"+v.Key.ID)
					adminData(w, 201, v)
					return
				}
				e = err
			default:
				e = llm.Failure("not_found", "key action not found", 404)
			}
			writeError(w, "openai", e)
			return
		}
		if len(parts) > 2 {
			writeError(w, "openai", llm.Failure("not_found", "admin route not found", 404))
			return
		}
		if r.Method == "GET" {
			if id == "" {
				v, e := m.Keys(r.Context(), q)
				adminPageReply(w, v, e)
			} else {
				v, e := m.Key(r.Context(), id)
				adminReply(w, v, e)
			}
			return
		}
		if id != "" {
			w.Header().Set("Allow", "GET")
			writeError(w, "openai", llm.Failure("method_not_allowed", "method not allowed", 405))
			return
		}
		if !method(w, r, "POST") {
			return
		}
		var in cp.KeyInput
		if !adminDecode(w, r, &in, 65536) {
			return
		}
		v, e := m.CreateKey(r.Context(), in, actor)
		if e != nil {
			writeError(w, "openai", e)
			return
		}
		w.Header().Set("Location", "/admin/api/v1/keys/"+v.Key.ID)
		adminData(w, 201, v)
		return
	}
	switch path {
	case "state":
		if method(w, r, "GET") {
			v, e := m.Current(r.Context())
			adminReply(w, v, e)
		}
		return
	case "provider-connections":
		if method(w, r, "GET") {
			adminData(w, 200, m.Registry().Connections)
		}
		return
	case "quota-resources":
		if method(w, r, "GET") {
			adminData(w, 200, m.Registry().Resources)
		}
		return
	case "audit-events":
		if method(w, r, "GET") {
			v, e := m.AuditEvents(r.Context(), q)
			adminPageReply(w, v, e)
		}
		return
	}
	if h.configurationResource(w, r, parts, actor, q) || h.ledgerResource(w, r, parts, actor, q) {
		return
	}
	writeError(w, "openai", llm.Failure("not_found", "admin route not found", 404))
}

// Walk the proxy chain from the TCP peer. Stop at the first untrusted hop;
// an untrusted caller cannot supply its own rate-limit identity.
func (h *adminHandler) clientAddress(r *http.Request) string {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return "unknown"
	}
	ip := peer.Addr().Unmap()
	trusted := func(ip netip.Addr) bool {
		for _, p := range h.proxies {
			if p.Contains(ip) {
				return true
			}
		}
		return false
	}
	if !trusted(ip) {
		return ip.String()
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0 && trusted(ip); i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil || hop.Zone() != "" {
			return peer.Addr().Unmap().String()
		}
		ip = hop.Unmap()
	}
	return ip.String()
}
