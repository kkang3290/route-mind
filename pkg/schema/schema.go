// Package schema applies the same bounded, offline JSON Schema policy to tools
// and structured model output. It has no dependency on agent or llm.
package schema

import (
	"bytes"
	"errors"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"strings"
)

type denyLoader struct{}

func (denyLoader) Load(string) (any, error) {
	return nil, errors.New("external schema resources are forbidden")
}
func Compile(data []byte) (*jsonschema.Schema, error) {
	v, e := parse(data, true)
	if e != nil {
		return nil, e
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(denyLoader{})
	if e = c.AddResource("urn:route-mind:schema", v); e != nil {
		return nil, errors.New("invalid schema")
	}
	s, e := c.Compile("urn:route-mind:schema")
	if e != nil {
		return nil, errors.New("invalid schema")
	}
	return s, nil
}
func parse(data []byte, isSchema bool) (any, error) {
	if len(data) > 32768 {
		return nil, errors.New("JSON exceeds size limit")
	}
	v, e := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if e != nil {
		return nil, errors.New("invalid JSON")
	}
	nodes, refs := 0, 0
	if !bounded(v, 0, &nodes, &refs, isSchema) {
		return nil, errors.New("JSON references or complexity are not permitted")
	}
	return v, nil
}
func Validate(s *jsonschema.Schema, data []byte) error {
	v, e := parse(data, false)
	if e != nil {
		return e
	}
	if s == nil || s.Validate(v) != nil {
		return errors.New("JSON does not match schema")
	}
	return nil
}
func bounded(v any, depth int, nodes, refs *int, isSchema bool) bool {
	*nodes++
	if depth > 32 || *nodes > 2048 {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		for k, y := range x {
			if isSchema && (k == "$ref" || k == "$dynamicRef" || k == "$recursiveRef") {
				*refs++
				if *refs > 16 {
					return false
				}
				s, ok := y.(string)
				if !ok || !strings.HasPrefix(s, "#") {
					return false
				}
			}
			if !bounded(y, depth+1, nodes, refs, isSchema) {
				return false
			}
		}
	case []any:
		for _, y := range x {
			if !bounded(y, depth+1, nodes, refs, isSchema) {
				return false
			}
		}
	}
	return true
}
