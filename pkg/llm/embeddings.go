package llm

import (
	"context"
	"math"
	"unicode/utf8"
)

// EmbeddingProvider is optional; the original chat Provider interface is unchanged.
type EmbeddingProvider interface {
	Embed(context.Context, EmbeddingRequest) (EmbeddingResponse, error)
}
type EmbeddingRequest struct {
	Model      string   `json:"model"`
	Input      []string `json:"input"`
	Dimensions int      `json:"dimensions,omitempty"`
}
type Embedding struct {
	Index     int       `json:"index"`
	Embedding []float64 `json:"embedding"`
}
type EmbeddingResponse struct {
	UpstreamRequestID string      `json:"-"`
	Model             string      `json:"model"`
	Data              []Embedding `json:"data"`
	Usage             Usage       `json:"usage"`
}

func (r EmbeddingRequest) InputBytes() int {
	n := 0
	for _, s := range r.Input {
		n += len(s) + 4
	}
	return n
}
func (r EmbeddingRequest) Validate() error {
	if r.Model == "" || r.Model == "auto" || len(r.Input) < 1 || len(r.Input) > 128 || r.Dimensions < 0 || r.Dimensions > 16384 {
		return Invalid("embeddings require a concrete model, 1–128 strings and bounded dimensions")
	}
	for _, s := range r.Input {
		if len(s) == 0 || !utf8.ValidString(s) {
			return Invalid("embedding inputs must be nonempty UTF-8 strings")
		}
	}
	if r.InputBytes() > 2<<20 {
		return Invalid("embedding input exceeds size limit")
	}
	return nil
}
func ValidateEmbeddings(r EmbeddingRequest, v EmbeddingResponse) error {
	if !validUsage(v.Usage) || v.Usage.OutputTokens != 0 || len(v.Data) != len(r.Input) {
		return ProtocolError("invalid embedding response usage or vector count")
	}
	seen := make([]bool, len(v.Data))
	size, total := 0, 0
	for _, d := range v.Data {
		if d.Index < 0 || d.Index >= len(seen) || seen[d.Index] || len(d.Embedding) == 0 || len(d.Embedding) > 16384 {
			return ProtocolError("invalid embedding index or dimensions")
		}
		seen[d.Index] = true
		if size == 0 {
			size = len(d.Embedding)
		}
		if len(d.Embedding) != size || r.Dimensions != 0 && size != r.Dimensions {
			return ProtocolError("inconsistent embedding dimensions")
		}
		total += size
		if total > 262144 {
			return ProtocolError("embedding response exceeds vector limit")
		}
		for _, n := range d.Embedding {
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return ProtocolError("nonfinite embedding value")
			}
		}
	}
	return nil
}
func (g *Gateway) Embed(ctx context.Context, r EmbeddingRequest) (EmbeddingResponse, error) {
	if e := r.Validate(); e != nil {
		return EmbeddingResponse{}, e
	}
	m, ok := g.Catalog.Get(r.Model)
	if !ok {
		return EmbeddingResponse{}, Failure("model_not_found", "model is not registered", 404)
	}
	if m.Kind != "embedding" || r.InputBytes() > m.MaxInputBytes {
		return EmbeddingResponse{}, Invalid("model kind or embedding context limit does not match")
	}
	md := Metadata(ctx)
	if !md.AllowsModel(m.ID) {
		return EmbeddingResponse{}, &Error{Control: true, Code: "permission_denied", Message: "model is not permitted", Status: 403}
	}
	candidates := []Deployment{}
	ordinal := invocationNumber(ctx)
	for _, target := range g.Catalog.fallbackModels(m.ID) {
		if !md.AllowsModel(target.ID) || r.InputBytes() > target.MaxInputBytes {
			continue
		}
		eligible := []Deployment{}
		for _, d := range target.Deployments {
			if d.Disabled || !md.AllowsProvider(d.Provider) || r.InputBytes() > d.MaxInputBytes || r.Dimensions != 0 && !d.Dimensions {
				continue
			}
			ep, ok := g.providers[d.Provider].(EmbeddingProvider)
			if !ok {
				continue
			}
			if capability, ok := ep.(interface{ SupportsEmbeddings() bool }); ok && !capability.SupportsEmbeddings() {
				continue
			}
			eligible = append(eligible, d)
		}
		candidates = append(candidates, rankDeployments(md, ordinal, target.ID, eligible)...)
	}
	if len(candidates) == 0 {
		return EmbeddingResponse{}, &Error{Control: true, Code: "no_eligible_deployment", Message: "no deployment satisfies embedding permissions and capabilities", Status: 403}
	}
	op := operation{model: r.Model, inputBytes: r.InputBytes(), purpose: "embedding", state: &streamState{}, deployments: candidates}
	op.invoke = func(c context.Context, d Deployment) (callValue, error) {
		native := r
		native.Model = d.Upstream
		v, e := g.providers[d.Provider].(EmbeddingProvider).Embed(c, native)
		v.Model = r.Model
		if !validUsage(v.Usage) || v.Usage.OutputTokens != 0 {
			v.Usage = Usage{}
			e = ProtocolError("invalid embedding usage")
		}
		if e == nil {
			e = ValidateEmbeddings(r, v)
		}
		return callValue{payload: v, usage: v.Usage, response: Response{UpstreamRequestID: v.UpstreamRequestID}}, e
	}
	out, e := g.execute(ctx, op)
	v, _ := out.payload.(EmbeddingResponse)
	return v, e
}
