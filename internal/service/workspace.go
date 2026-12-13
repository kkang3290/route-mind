package service

import (
	"net/http"
	"strconv"

	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func (h *adminHandler) workspace(w http.ResponseWriter, r *http.Request, path string, s cp.Session) bool {
	ctx, m, q := r.Context(), h.options.Store, r.URL.Query()
	switch path {
	case "analytics", "me/usage":
		if method(w, r, "GET") {
			days, _ := strconv.Atoi(q.Get("days"))
			v, e := m.Analyze(ctx, s, cp.Analysis{ProjectID: q.Get("project_id"), GroupID: q.Get("group_id"), UserID: q.Get("user_id"), Model: q.Get("model"), Provider: q.Get("provider"), Deployment: q.Get("deployment"), Dimension: q.Get("dimension"), Days: days, Personal: path == "me/usage"})
			adminReply(w, v, e)
		}
	case "reports":
		var in cp.Analysis
		id := ""
		if r.Method == "GET" {
			id = q.Get("id")
			if !cp.ValidID(id) {
				writeError(w, "openai", llm.Invalid("missing report ID"))
				return true
			}
		} else if !method(w, r, "POST") || !adminDecode(w, r, &in, 4096) {
			return true
		}
		v, e := m.Export(ctx, s, in, id)
		adminReply(w, v, e)
	case "me/quota":
		if !method(w, r, "GET") {
			return true
		}
		for _, g := range s.Grants {
			if g.GroupID == q.Get("group_id") {
				v, e := m.Policy(ctx, "groups", g.GroupID)
				adminReply(w, v, e)
				return true
			}
		}
		writeError(w, "openai", llm.Failure("permission_denied", "需要用户组成员权限", 403))

	case "me/projects", "users", "groups", "roles", "me/keys", "me/audit":
		if r.Method == "GET" {
			v, e := m.Directory(ctx, s, path, q.Get("project_id"), q.Get("group_id"), q.Get("cursor"), q.Get("search"))
			adminPageReply(w, v, e)
			return true
		}
		switch path {
		case "roles":
			var in cp.Role
			if method(w, r, "POST") && adminDecode(w, r, &in, 8192) {
				v, e := m.SaveRole(ctx, s, in)
				adminReply(w, v, e)
			}
		case "groups":
			var in cp.Group
			if method(w, r, "POST") && adminDecode(w, r, &in, 65536) {
				v, e := m.SaveGroup(ctx, s, in)
				adminReply(w, v, e)
			}
		case "me/keys":
			var in cp.PersonalKey
			if method(w, r, "POST") && adminDecode(w, r, &in, 4096) {
				v, e := m.PersonalKey(ctx, s, in)
				adminReply(w, v, e)
			}
		default:
			method(w, r, "GET")
		}
	case "invitations":
		var in cp.Invitation
		if method(w, r, "POST") && adminDecode(w, r, &in, 4096) {
			v, e := m.Invite(ctx, s, in)
			adminReply(w, v, e)
		}
	case "users/status", "users/reset", "users/remove", "me/revoke":
		var in cp.WorkspaceAction
		if method(w, r, "POST") && adminDecode(w, r, &in, 4096) {
			if path == "me/revoke" {
				if e := m.RevokePersonal(ctx, s, in); e != nil {
					writeError(w, "openai", e)
				} else {
					w.WriteHeader(204)
				}
			} else {
				v, e := m.UserAction(ctx, s, path[6:], in)
				adminReply(w, v, e)
			}
		}
	default:
		return false
	}
	return true
}
