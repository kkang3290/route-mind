package llm

import (
	"encoding/json"
	"github.com/kkang3290/route-mind/pkg/schema"
	"regexp"
)

// The version identifies the adapter contract, not an arbitrary prompt emulation.
const StructuredProfileOpenAI = "openai-chat-2024-08-06"

type JSONSchema struct {
	Name   string          `json:"name"`
	Strict bool            `json:"strict"`
	Schema json.RawMessage `json:"schema"`
}
type ResponseFormat struct {
	Type       string      `json:"type"`
	JSONSchema *JSONSchema `json:"json_schema,omitempty"`
}

var schemaName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func (f *ResponseFormat) Validate() error {
	if f == nil {
		return nil
	}
	switch f.Type {
	case "text", "json_object":
		if f.JSONSchema != nil {
			return Invalid("json_schema is only valid for schema output")
		}
		return nil
	case "json_schema":
		if f.JSONSchema == nil || !f.JSONSchema.Strict || !schemaName.MatchString(f.JSONSchema.Name) {
			return Invalid("schema output requires a name and strict=true")
		}
		if _, e := schema.Compile(f.JSONSchema.Schema); e != nil {
			return Invalid("output schema is invalid or exceeds safe complexity")
		}
		return nil
	default:
		return Invalid("unsupported response_format")
	}
}
func (f *ResponseFormat) structured() bool { return f != nil && f.Type != "text" }
func (f *ResponseFormat) permits(d Deployment) bool {
	if !f.structured() {
		return true
	}
	if d.StructuredProfile != StructuredProfileOpenAI {
		return false
	}
	if f.Type == "json_schema" {
		return d.JSONSchema
	}
	return d.JSONMode
}
func validateStructured(r Request, v Response) error {
	if !r.ResponseFormat.structured() {
		return nil
	}
	if v.FinishReason != "stop" {
		return Failure("structured_output_incomplete", "model did not complete structured output", 502)
	}
	for _, b := range v.Content {
		if b.Type != "text" {
			return ProtocolError("structured output must contain only text")
		}
	}
	raw := []byte(v.Text())
	var s []byte
	if r.ResponseFormat.Type == "json_object" {
		s = []byte(`{"type":"object"}`)
	} else {
		s = r.ResponseFormat.JSONSchema.Schema
	}
	compiled, e := schema.Compile(s)
	if e != nil || schema.Validate(compiled, raw) != nil {
		return Failure("invalid_structured_output", "model output does not match requested JSON format", 502)
	}
	return nil
}
