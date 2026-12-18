package service

import (
	"github.com/kkang3290/route-mind/internal/config"
	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/protocol"
	"net/http"
	"time"
)

func (h *Handler) embeddings(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	b, e := readBody(w, r, h.options.Server.MaxBodyBytes)
	if e != nil {
		writeError(w, "openai", e)
		return
	}
	req, e := protocol.DecodeEmbeddingRequest(b)
	if e != nil {
		writeError(w, "openai", e)
		return
	}
	r, e = h.beginInference(r, req.Model, false, "")
	if e != nil {
		writeError(w, "openai", e)
		return
	}
	p := r.Context().Value(principalKey{}).(config.Principal)
	out, e := h.application(r).Gateway.Embed(llm.RestrictCall(r.Context(), p.Models, p.Providers), req)
	if e == nil {
		e = llm.ContextError(r.Context())
	}
	if e == nil {
		b, e = protocol.EncodeEmbeddingResponse(out)
	}
	e = h.endInference(r, e)
	if e != nil {
		writeError(w, "openai", e)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Duration(h.options.Server.WriteSeconds) * time.Second))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	if _, e = w.Write(b); e != nil {
		h.streamFailed(w, r, e)
	}
}
