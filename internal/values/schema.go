package values

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Schema is a compiled values schema.
type Schema struct {
	raw map[string]any
	s   *jsonschema.Schema
}

// SchemaError lists the JSON pointers that failed validation.
type SchemaError struct {
	Pointers []string
	Detail   string
}

func (e *SchemaError) Error() string {
	return "values do not match the schema at " + strings.Join(e.Pointers, ", ") + ": " + e.Detail
}

// CompileSchema compiles a JSON Schema (draft 2020-12 by default).
func CompileSchema(raw json.RawMessage) (*Schema, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("values.schema.json", doc); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	s, err := c.Compile("values.schema.json")
	if err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	m, _ := doc.(map[string]any)
	return &Schema{raw: m, s: s}, nil
}

// Validate checks v against the schema.
func (s *Schema) Validate(v map[string]any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return err
	}
	err = s.s.Validate(inst)
	var ve *jsonschema.ValidationError
	if !errors.As(err, &ve) {
		return err
	}
	ptrs := map[string]bool{}
	collect(ve, ptrs)
	out := make([]string, 0, len(ptrs))
	for p := range ptrs {
		out = append(out, p)
	}
	sort.Strings(out)
	return &SchemaError{Pointers: out, Detail: ve.Error()}
}

func collect(ve *jsonschema.ValidationError, into map[string]bool) {
	if len(ve.Causes) == 0 {
		into["/"+strings.Join(ve.InstanceLocation, "/")] = true
		return
	}
	for _, c := range ve.Causes {
		collect(c, into)
	}
}

// Outside returns the dotted paths in v that the schema does not declare
// under "properties". A declared property without its own "properties" is an
// open map: keys below it count as declared. $ref is not followed.
func (s *Schema) Outside(v map[string]any) []string {
	var out []string
	outside(s.raw, v, "", &out)
	sort.Strings(out)
	return out
}

func outside(schema map[string]any, v map[string]any, prefix string, out *[]string) {
	props, _ := schema["properties"].(map[string]any)
	for k, x := range v {
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		sub, ok := props[k].(map[string]any)
		if !ok {
			*out = append(*out, path)
			continue
		}
		if child, isMap := x.(map[string]any); isMap {
			if _, has := sub["properties"]; has {
				outside(sub, child, path, out)
			}
		}
	}
}
