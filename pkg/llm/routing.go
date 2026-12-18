package llm

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"slices"
	"sort"
)

// Deployment names one immutable upstream target. Resource identifies the quota
// pool shared by deployments; Provider identifies the trusted transport client.
type Deployment struct {
	logicalModel      string
	ID                string `json:"id" yaml:"id"`
	Provider          string `json:"provider" yaml:"provider"`
	Upstream          string `json:"upstream" yaml:"upstream"`
	Resource          string `json:"resource,omitempty" yaml:"resource,omitempty"`
	Priority          int    `json:"priority" yaml:"priority"`
	Weight            int    `json:"weight" yaml:"weight"`
	Disabled          bool   `json:"disabled" yaml:"disabled"`
	MaxInputBytes     int    `json:"max_input_bytes,omitempty" yaml:"max_input_bytes,omitempty"`
	MaxOutputTokens   int    `json:"max_output_tokens,omitempty" yaml:"max_output_tokens,omitempty"`
	Stream            bool   `json:"stream" yaml:"stream"`
	Tools             bool   `json:"tools" yaml:"tools"`
	ForcedTools       bool   `json:"forced_tools" yaml:"forced_tools"`
	JSONMode          bool   `json:"json_mode" yaml:"json_mode"`
	JSONSchema        bool   `json:"json_schema" yaml:"json_schema"`
	StructuredProfile string `json:"structured_profile,omitempty" yaml:"structured_profile,omitempty"`
	Dimensions        bool   `json:"dimensions" yaml:"dimensions"`
	Price             *Price `json:"price,omitempty" yaml:"price,omitempty"`
}

func cloneModel(m Model) Model {
	m.Fallbacks = append([]string(nil), m.Fallbacks...)
	m.Deployments = append([]Deployment(nil), m.Deployments...)
	for i := range m.Deployments {
		if p := m.Deployments[i].Price; p != nil {
			v := *p
			m.Deployments[i].Price = &v
		}
	}
	return m
}
func normalizeModel(m Model) (Model, error) {
	m = cloneModel(m)
	if m.Kind == "" {
		m.Kind = "chat"
	}
	if m.Kind != "chat" && m.Kind != "embedding" {
		return m, Invalid("model kind must be chat or embedding")
	}
	if m.ID == "" || len(m.ID) > 128 || m.ID == "auto" || m.MaxInputBytes <= 0 || m.MaxInputBytes > 2<<20 || m.MaxOutputTokens < 0 || (m.Kind == "chat" && m.MaxOutputTokens == 0) {
		return m, Invalid("invalid model configuration")
	}
	if len(m.Deployments) == 0 {
		if m.Provider == "" || m.Upstream == "" {
			return m, Invalid("a model requires at least one deployment")
		}
		m.Deployments = []Deployment{{ID: m.ID + "@" + m.Provider, Provider: m.Provider, Upstream: m.Upstream, Resource: m.Provider, Weight: 1, MaxInputBytes: m.MaxInputBytes, MaxOutputTokens: m.MaxOutputTokens, Stream: m.Stream, Tools: m.Tools, ForcedTools: m.ForcedTools}}
	}
	if len(m.Deployments) > 32 {
		return m, Invalid("too many model deployments")
	}
	ids := map[string]bool{}
	for i := range m.Deployments {
		d := &m.Deployments[i]
		d.logicalModel = m.ID
		if d.ID == "" || len(d.ID) > 256 || ids[d.ID] || d.Provider == "" || d.Upstream == "" || len(d.Upstream) > 256 || d.Weight < 0 || d.Weight > 10000 || d.Priority < 0 || d.Priority > 1000 {
			return m, Invalid("invalid deployment configuration")
		}
		ids[d.ID] = true
		if d.Resource == "" {
			d.Resource = d.Provider
		}
		if d.Weight == 0 {
			d.Weight = 1
		}
		if d.MaxInputBytes == 0 {
			d.MaxInputBytes = m.MaxInputBytes
		}
		if d.MaxOutputTokens == 0 {
			d.MaxOutputTokens = m.MaxOutputTokens
		}
		if d.MaxInputBytes < 1 || d.MaxInputBytes > 2<<20 || d.MaxOutputTokens < 0 {
			return m, Invalid("invalid deployment limits")
		}
		if p := d.Price; p != nil && (p.Version == "" || len(p.Version) > 128 || p.InputMicros < 0 || p.OutputMicros < 0) {
			return m, Invalid("invalid deployment price")
		}
	}
	// Legacy fields remain a compatibility view, never an authorization shortcut.
	if m.Provider == "" {
		m.Provider = m.Deployments[0].Provider
	}
	if m.Upstream == "" {
		m.Upstream = m.Deployments[0].Upstream
	}
	return m, nil
}

// Permits reports whether a logical alias has any enabled provider intersection.
func (m Model) Permits(providers []string) bool {
	for _, d := range m.Deployments {
		if !d.Disabled && slices.Contains(providers, d.Provider) {
			return true
		}
	}
	return false
}

// PermitsRequest checks capabilities on the same deployment as the provider
// permission, rather than combining capabilities from a forbidden deployment.
func (m Model) PermitsRequest(r Request, stream bool, providers []string) bool {
	if stream && r.ResponseFormat.structured() {
		return false
	}
	inputBytes := r.InputBytes()
	for _, d := range m.Deployments {
		if len(providers) > 0 && !slices.Contains(providers, d.Provider) {
			continue
		}
		if d.supports(r, stream, inputBytes) {
			return true
		}
	}
	return false
}
func (d Deployment) supports(r Request, stream bool, inputBytes int) bool {
	return !d.Disabled && r.ResponseFormat.permits(d) && inputBytes <= d.MaxInputBytes && r.MaxTokens <= d.MaxOutputTokens && (!stream || d.Stream) && (len(r.Tools) == 0 || r.ToolChoice.Mode == "none" || d.Tools) && ((r.ToolChoice.Mode != "required" && r.ToolChoice.Mode != "named") || d.ForcedTools)
}

// fallbackModels is deterministic and bounded by catalog validation.
func (c *Catalog) fallbackModels(id string) []Model {
	var out []Model
	seen := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		m := c.byID[id]
		out = append(out, m)
		for _, next := range m.Fallbacks {
			visit(next)
		}
	}
	visit(id)
	return out
}
func writeHashField(h interface{ Write([]byte) (int, error) }, s string) {
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(s)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(s))
}
func rankDeployments(md CallMetadata, ordinal uint64, alias string, deployments []Deployment) []Deployment {
	if md.RequestID == "" {
		md.RequestID = NewAttemptID()
	}
	base := sha256.New()
	writeHashField(base, "weighted-rendezvous-v1")
	writeHashField(base, md.RequestID)
	writeHashField(base, md.OperationID)
	var numBuf [16]byte
	binary.BigEndian.PutUint64(numBuf[:8], uint64(md.Revision))
	binary.BigEndian.PutUint64(numBuf[8:], ordinal)
	_, _ = base.Write(numBuf[:])
	writeHashField(base, alias)
	seed := base.Sum(nil)
	type ranked struct {
		d     Deployment
		score float64
	}
	values := make([]ranked, 0, len(deployments))
	for _, d := range deployments {
		h := sha256.New()
		_, _ = h.Write(seed)
		writeHashField(h, d.ID)
		sum := h.Sum(nil)
		u := (float64(binary.BigEndian.Uint64(sum[:8])>>11) + 1) / 9007199254740994
		values = append(values, ranked{d, -math.Log(u) / float64(d.Weight)})
	}
	sort.Slice(values, func(i, j int) bool {
		a, b := values[i], values[j]
		if a.d.Priority != b.d.Priority {
			return a.d.Priority < b.d.Priority
		}
		if a.score != b.score {
			return a.score < b.score
		}
		return a.d.ID < b.d.ID
	})
	out := make([]Deployment, len(values))
	for i, v := range values {
		out[i] = v.d
	}
	return out
}

// Prices are USD micros per million tokens, immutable within a revision.
type Price struct {
	Version      string `json:"version" yaml:"version"`
	InputMicros  int64  `json:"input_micros_per_million" yaml:"input_micros_per_million"`
	OutputMicros int64  `json:"output_micros_per_million" yaml:"output_micros_per_million"`
	Demo         bool   `json:"demo" yaml:"demo"`
}
