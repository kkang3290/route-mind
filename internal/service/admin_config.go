package service

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func adminReply(w http.ResponseWriter, v any, e error) {
	if e != nil {
		writeError(w, "openai", e)
	} else {
		adminData(w, 200, v)
	}
}
func adminPageReply(w http.ResponseWriter, v any, e error) {
	if e != nil {
		writeError(w, "openai", e)
	} else {
		writeJSON(w, 200, v)
	}
}
func (h *adminHandler) configurationResource(w http.ResponseWriter, r *http.Request, parts []string, actor string, q cp.Query) bool {
	m := h.options.Store
	kind := parts[0]
	if kind == "instances" && len(parts) == 1 {
		if method(w, r, "GET") {
			v, e := m.Instances(r.Context())
			adminReply(w, v, e)
		}
		return true
	}
	if kind == "models" || kind == "deployments" || kind == "prices" {
		if len(parts) == 2 {
			h.editRoutingResource(w, r, kind, parts[1], actor)
			return true
		}
		if len(parts) != 1 {
			return false
		}
		if !method(w, r, "GET") {
			return true
		}
		state, e := m.Current(r.Context())
		if e != nil {
			writeError(w, "openai", e)
			return true
		}
		rev, e := m.Revision(r.Context(), state.DesiredRevision)
		if e != nil {
			writeError(w, "openai", e)
			return true
		}
		catalog, e := llm.NewCatalog(rev.Document.Models)
		if e != nil {
			writeError(w, "openai", e)
			return true
		}
		if kind == "models" {
			adminData(w, 200, catalog.Models())
			return true
		}
		if kind == "deployments" {
			type row struct {
				Model string `json:"model"`
				llm.Deployment
			}
			out := []row{}
			for _, model := range catalog.Models() {
				for _, d := range model.Deployments {
					out = append(out, row{model.ID, d})
				}
			}
			adminData(w, 200, out)
			return true
		}
		type row struct {
			Model        string     `json:"model"`
			DeploymentID string     `json:"deployment_id"`
			Price        *llm.Price `json:"price"`
		}
		out := []row{}
		for _, model := range catalog.Models() {
			for _, d := range model.Deployments {
				out = append(out, row{model.ID, d.ID, d.Price})
			}
		}
		adminData(w, 200, out)
		return true
	}
	if kind == "state" && len(parts) == 2 && parts[1] == "drain" {
		if !method(w, r, "PUT") {
			return true
		}
		var in struct {
			ExpectedRevision int64 `json:"expected_revision"`
			Draining         bool  `json:"draining"`
		}
		if adminDecode(w, r, &in, 4096) {
			v, e := m.SetDraining(r.Context(), in.ExpectedRevision, in.Draining, actor)
			adminReply(w, v, e)
		}
		return true
	}
	if kind != "config-revisions" {
		return false
	}
	if len(parts) == 1 {
		switch r.Method {
		case "GET":
			v, e := m.Revisions(r.Context(), q)
			adminPageReply(w, v, e)
		case "POST":
			var in struct {
				Document       cp.Document `json:"document"`
				SourceRevision int64       `json:"source_revision,omitempty"`
			}
			if !adminDecode(w, r, &in, 600<<10) {
				return true
			}
			v, e := m.CreateDraft(r.Context(), in.Document, in.SourceRevision, actor)
			if e != nil {
				writeError(w, "openai", e)
			} else {
				w.Header().Set("Location", fmt.Sprintf("/admin/api/v1/config-revisions/%d", v.ID))
				adminData(w, 201, v)
			}
		default:
			w.Header().Set("Allow", "GET, POST")
			writeError(w, "openai", llm.Failure("method_not_allowed", "method not allowed", 405))
		}
		return true
	}
	if len(parts) > 3 {
		return false
	}
	id, e := strconv.ParseInt(parts[1], 10, 64)
	if e != nil || id <= 0 {
		writeError(w, "openai", llm.Invalid("positive revision ID is required"))
		return true
	}
	if len(parts) == 2 {
		switch r.Method {
		case "GET":
			v, e := m.Revision(r.Context(), id)
			adminReply(w, v, e)
		case "PUT":
			var in struct {
				Version  int64       `json:"version"`
				Document cp.Document `json:"document"`
			}
			if adminDecode(w, r, &in, 600<<10) {
				v, e := m.SaveDraft(r.Context(), id, in.Version, in.Document, actor)
				adminReply(w, v, e)
			}
		default:
			w.Header().Set("Allow", "GET, PUT")
			writeError(w, "openai", llm.Failure("method_not_allowed", "method not allowed", 405))
		}
		return true
	}
	if !method(w, r, "POST") {
		return true
	}
	switch parts[2] {
	case "validation":
		var in struct{}
		if !adminDecode(w, r, &in, 4096) {
			return true
		}
		rev, e := m.ValidateRevision(r.Context(), id)
		if e != nil {
			writeError(w, "openai", e)
			return true
		}
		warnings := []string{}
		c, _ := llm.NewCatalog(rev.Document.Models)
		for _, model := range c.Models() {
			for _, d := range model.Deployments {
				if d.Price == nil {
					warnings = append(warnings, model.ID+"/"+d.ID+": unpriced; monetary budgets will reject this route")
				} else if d.Price.Demo {
					warnings = append(warnings, model.ID+"/"+d.ID+": demonstration price, not a supplier invoice")
				}
			}
		}
		adminData(w, 200, map[string]any{"valid": true, "warnings": warnings})
	case "publication":
		var in struct {
			Version          int64 `json:"version"`
			ExpectedRevision int64 `json:"expected_revision"`
		}
		if adminDecode(w, r, &in, 4096) {
			v, e := m.Publish(r.Context(), id, in.Version, in.ExpectedRevision, actor)
			adminReply(w, v, e)
		}
	case "rollback":
		var in struct {
			ExpectedRevision int64 `json:"expected_revision"`
		}
		if adminDecode(w, r, &in, 4096) {
			v, e := m.Rollback(r.Context(), id, in.ExpectedRevision, actor)
			adminReply(w, v, e)
		}
	default:
		return false
	}
	return true
}
func (h *adminHandler) ledgerResource(w http.ResponseWriter, r *http.Request, parts []string, actor string, q cp.Query) bool {
	m := h.options.Store
	kind := parts[0]
	if kind == "usage" && len(parts) == 1 {
		if method(w, r, "GET") {
			v, e := m.Usage(r.Context(), q)
			adminReply(w, v, e)
		}
		return true
	}
	if kind != "requests" && kind != "attempts" {
		return false
	}
	if len(parts) == 1 {
		if !method(w, r, "GET") {
			return true
		}
		if kind == "requests" {
			v, e := m.Requests(r.Context(), q)
			adminPageReply(w, v, e)
		} else {
			v, e := m.Attempts(r.Context(), q)
			adminPageReply(w, v, e)
		}
		return true
	}
	id := parts[1]
	if !cp.ValidID(id) {
		writeError(w, "openai", llm.Invalid("invalid ledger identity"))
		return true
	}
	if len(parts) == 2 {
		if method(w, r, "GET") {
			if kind == "requests" {
				v, e := m.Request(r.Context(), id)
				adminReply(w, v, e)
			} else {
				v, e := m.Attempt(r.Context(), id)
				adminReply(w, v, e)
			}
		}
		return true
	}
	if len(parts) != 3 {
		return false
	}
	if kind == "requests" && parts[2] == "attempts" {
		if method(w, r, "GET") {
			q.RequestID = id
			v, e := m.Attempts(r.Context(), q)
			adminPageReply(w, v, e)
		}
		return true
	}
	if kind != "attempts" {
		return false
	}
	switch parts[2] {
	case "events":
		if method(w, r, "GET") {
			v, e := m.LedgerEvents(r.Context(), id, q)
			adminPageReply(w, v, e)
		}
		return true
	case "reconciliations":
		if !method(w, r, "POST") {
			return true
		}
		var in struct {
			Version int64     `json:"version"`
			Usage   llm.Usage `json:"usage"`
			Reason  string    `json:"reason"`
		}
		if adminDecode(w, r, &in, 16384) {
			in.Reason = strings.TrimSpace(in.Reason)
			v, e := m.Reconcile(r.Context(), id, in.Version, in.Usage, in.Reason, actor)
			adminReply(w, v, e)
		}
		return true
	default:
		return false
	}
}
