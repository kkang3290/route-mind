package service

import (
	"net/http"
	"slices"

	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

// Resource-level editing is a CAS replacement within a draft, not a second
// live configuration store. Registry/binding validation still occurs before
// publication, exactly as for whole-document draft edits.
func (h *adminHandler) editRoutingResource(w http.ResponseWriter, r *http.Request, kind, id, actor string) {
	if !method(w, r, "PUT") {
		return
	}
	if !cp.ValidID(id) {
		writeError(w, "openai", llm.Invalid("valid resource identity is required"))
		return
	}
	var target cp.DraftTarget
	var model llm.Model
	var deployment llm.Deployment
	var price *llm.Price
	var modelID string
	switch kind {
	case "models":
		var in cp.ModelDraftInput
		if !adminDecode(w, r, &in, 600<<10) {
			return
		}
		target, model = in.DraftTarget, in.Model
		if model.ID != id {
			writeError(w, "openai", llm.Invalid("model identity must match path"))
			return
		}
	case "deployments":
		var in cp.DeploymentDraftInput
		if !adminDecode(w, r, &in, 32768) {
			return
		}
		target, modelID, deployment = in.DraftTarget, in.ModelID, in.Deployment
		if deployment.ID != id {
			writeError(w, "openai", llm.Invalid("deployment identity must match path"))
			return
		}
	case "prices":
		var in cp.PriceDraftInput
		if !adminDecode(w, r, &in, 4096) {
			return
		}
		target, modelID, price = in.DraftTarget, in.ModelID, in.Price
	}
	if target.RevisionID <= 0 || target.Version <= 0 || (kind != "models" && !cp.ValidID(modelID)) {
		writeError(w, "openai", llm.Invalid("draft identity, expected version and model identity are required"))
		return
	}
	rev, e := h.options.Store.Revision(r.Context(), target.RevisionID)
	if e != nil {
		writeError(w, "openai", e)
		return
	}
	if rev.State != "draft" || rev.Version != target.Version {
		writeError(w, "openai", llm.Failure("conflict", "draft changed or was already published", 409))
		return
	}
	index := slices.IndexFunc(rev.Document.Models, func(m llm.Model) bool {
		if kind == "models" {
			return m.ID == id
		}
		return m.ID == modelID
	})
	if kind == "models" {
		if index < 0 {
			rev.Document.Models = append(rev.Document.Models, model)
		} else {
			rev.Document.Models[index] = model
		}
	} else {
		if index < 0 {
			writeError(w, "openai", llm.Failure("not_found", "draft model not found", 404))
			return
		}
		selected := &rev.Document.Models[index]
		if len(selected.Deployments) == 0 {
			catalog, err := llm.NewCatalog(rev.Document.Models)
			if err != nil {
				writeError(w, "openai", err)
				return
			}
			normalized, ok := catalog.Get(selected.ID)
			if !ok {
				writeError(w, "openai", llm.Failure("not_found", "draft model not found", 404))
				return
			}
			*selected = normalized
		}
		di := slices.IndexFunc(selected.Deployments, func(d llm.Deployment) bool { return d.ID == id })
		if kind == "deployments" {
			if di < 0 {
				selected.Deployments = append(selected.Deployments, deployment)
			} else {
				selected.Deployments[di] = deployment
			}
		} else {
			if di < 0 {
				writeError(w, "openai", llm.Failure("not_found", "draft deployment not found", 404))
				return
			}
			selected.Deployments[di].Price = price
		}
	}
	saved, e := h.options.Store.SaveDraft(r.Context(), rev.ID, target.Version, rev.Document, actor)
	adminReply(w, saved, e)
}
