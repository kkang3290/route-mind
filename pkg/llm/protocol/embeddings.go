package protocol

import (
	"bytes"
	"encoding/json"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func DecodeEmbeddingRequest(data []byte) (llm.EmbeddingRequest, error) {
	var v struct {
		Model      string          `json:"model"`
		Input      json.RawMessage `json:"input"`
		Encoding   string          `json:"encoding_format,omitempty"`
		Dimensions json.RawMessage `json:"dimensions,omitempty"`
	}
	var r llm.EmbeddingRequest
	if e := strict(data, &v); e != nil {
		return r, e
	}
	r.Model = v.Model
	if v.Encoding != "" && v.Encoding != "float" {
		return r, llm.Invalid("only float embedding encoding is supported")
	}
	if len(v.Dimensions) > 0 {
		if bytes.Equal(bytes.TrimSpace(v.Dimensions), []byte("null")) || json.Unmarshal(v.Dimensions, &r.Dimensions) != nil || r.Dimensions <= 0 {
			return r, llm.Invalid("dimensions must be a positive integer")
		}
	}
	var one string
	if json.Unmarshal(v.Input, &one) == nil && len(one) > 0 {
		r.Input = []string{one}
	} else if json.Unmarshal(v.Input, &r.Input) != nil {
		return r, llm.Invalid("embedding input must be a string or string array")
	}
	return r, r.Validate()
}
func EncodeEmbeddingRequest(r llm.EmbeddingRequest) ([]byte, error) {
	if e := r.Validate(); e != nil {
		return nil, e
	}
	return json.Marshal(struct {
		llm.EmbeddingRequest
		Encoding string `json:"encoding_format"`
	}{r, "float"})
}
func DecodeEmbeddingResponse(r llm.EmbeddingRequest, data []byte) (llm.EmbeddingResponse, error) {
	var v struct {
		Model string          `json:"model"`
		Data  json.RawMessage `json:"data"`
		Usage *struct {
			Prompt *int64 `json:"prompt_tokens"`
			Total  *int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	out := llm.EmbeddingResponse{}
	if json.Unmarshal(data, &v) != nil {
		return out, llm.ProtocolError("invalid embedding response JSON")
	}
	out.Model = v.Model
	if v.Usage != nil && v.Usage.Prompt != nil && v.Usage.Total != nil && *v.Usage.Prompt >= 0 && *v.Usage.Prompt <= 1<<40 && *v.Usage.Total == *v.Usage.Prompt {
		out.Usage = llm.Usage{Known: true, InputTokens: *v.Usage.Prompt}
	}
	if json.Unmarshal(v.Data, &out.Data) != nil {
		return out, llm.ProtocolError("invalid embedding vector data")
	}
	return out, llm.ValidateEmbeddings(r, out)
}
func EncodeEmbeddingResponse(v llm.EmbeddingResponse) ([]byte, error) {
	data := make([]map[string]any, len(v.Data))
	for i, d := range v.Data {
		data[i] = map[string]any{"object": "embedding", "index": d.Index, "embedding": d.Embedding}
	}
	var usage any
	if v.Usage.Known {
		usage = map[string]int64{"prompt_tokens": v.Usage.InputTokens, "total_tokens": v.Usage.InputTokens}
	}
	return json.Marshal(map[string]any{"object": "list", "data": data, "model": v.Model, "usage": usage})
}
