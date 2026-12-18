package agent

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/schema"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

type ServerTool struct {
	Spec    ToolSpec
	Execute func(context.Context, json.RawMessage) (string, error)
}
type ToolRegistry struct {
	tools   map[string]ServerTool
	schemas map[string]*jsonschema.Schema
}

func NewToolRegistry(tools []ServerTool) (*ToolRegistry, error) {
	r := &ToolRegistry{tools: map[string]ServerTool{}, schemas: map[string]*jsonschema.Schema{}}
	for _, t := range tools {
		if t.Spec.Executor != "server" || t.Spec.Version == "" || t.Spec.Definition.Name == "" || t.Execute == nil {
			return nil, llm.Invalid("invalid server tool registration")
		}
		if _, ok := r.tools[t.Spec.Definition.Name]; ok {
			return nil, llm.Invalid("duplicate server tool")
		}
		compiled, e := compileSchema(t.Spec.Definition.Parameters)
		if e != nil {
			return nil, e
		}
		t.Spec.Definition.Parameters = append(json.RawMessage(nil), t.Spec.Definition.Parameters...)
		r.tools[t.Spec.Definition.Name] = t
		r.schemas[t.Spec.Definition.Name] = compiled
	}
	return r, nil
}
func (r *ToolRegistry) Spec(name string) (ToolSpec, bool) {
	if r == nil {
		return ToolSpec{}, false
	}
	t, ok := r.tools[name]
	s := t.Spec
	s.Definition.Parameters = append(json.RawMessage(nil), s.Definition.Parameters...)
	return s, ok
}
func (r *ToolRegistry) get(name string) (ServerTool, bool) {
	if r == nil {
		return ServerTool{}, false
	}
	t, ok := r.tools[name]
	return t, ok
}

func (r *ToolRegistry) schema(name string) *jsonschema.Schema {
	if r == nil {
		return nil
	}
	return r.schemas[name]
}

func compileSchema(data json.RawMessage) (*jsonschema.Schema, error) {
	s, e := schema.Compile(data)
	if e != nil {
		return nil, llm.Invalid("tool schema references, size or complexity are not permitted")
	}
	return s, nil
}
func validateArgs(spec ToolSpec, cached *jsonschema.Schema, args json.RawMessage) error {
	s := cached
	if s == nil {
		var e error
		s, e = compileSchema(spec.Definition.Parameters)
		if e != nil {
			return e
		}
	}
	if schema.Validate(s, args) != nil {
		return llm.Invalid("tool arguments do not match schema or exceed complexity limits")
	}
	return nil
}

// ApplyResults validates an entire client batch before changing any state.
func ApplyResults(r *Run, results []ToolResult) error {
	if r.Status != "awaiting_tool_results" {
		return llm.Failure("conflict", "run is not awaiting client tools", 409)
	}
	wanted := map[string]int{}
	for i, c := range r.ToolCalls {
		if slices.Contains(r.Batch, c.ID) && c.Executor == "client" && c.Status == "waiting" {
			wanted[c.ID] = i
		}
	}
	if len(wanted) == 0 || len(results) != len(wanted) {
		return llm.Invalid("submit the complete pending client tool batch")
	}
	seen := map[string]bool{}
	for _, v := range results {
		if _, ok := wanted[v.CallID]; !ok || seen[v.CallID] || len(v.Content) > 32768 {
			return llm.Invalid("unknown, duplicate or oversized client tool result")
		}
		seen[v.CallID] = true
	}
	for _, v := range results {
		i := wanted[v.CallID]
		copy := v
		r.ToolCalls[i].Result = &copy
		r.ToolCalls[i].Status = "succeeded"
		if v.IsError {
			r.ToolCalls[i].Status = "failed"
		}
	}
	appendBatchResults(r)
	r.Status = "running"
	return nil
}
func appendBatchResults(r *Run) {
	var blocks []llm.Block
	for _, id := range r.Batch {
		for _, c := range r.ToolCalls {
			if c.ID == id && c.Result != nil {
				blocks = append(blocks, llm.Block{Type: "tool_result", CallID: c.ID, Text: c.Result.Content, IsError: c.Result.IsError})
			}
		}
	}
	if len(blocks) > 0 {
		r.History = append(r.History, llm.Message{Role: "tool", Content: blocks})
	}
	r.Batch = nil
}
