package values

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// Schema is a compiled values schema.
type Schema struct {
	raw map[string]any
	s   *jsonschema.Schema
}

// SchemaError lists the fields that failed validation, and why. Viewers can read it,
// so it holds no value of a field.
type SchemaError struct {
	Problems []string
}

func (e *SchemaError) Error() string {
	return "values do not match the schema: " + strings.Join(e.Problems, "; ")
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
	var out []string
	collect(ve, &out)
	sort.Strings(out)
	return &SchemaError{Problems: slices.Compact(out)}
}

func collect(ve *jsonschema.ValidationError, into *[]string) {
	if len(ve.Causes) == 0 {
		*into = append(*into, problem(ve))
		return
	}
	for _, c := range ve.Causes {
		collect(c, into)
	}
}

// problem is the text of one failed check. The texts of the library can have the value
// of the field, so only the ones that are known to have none are used.
func problem(ve *jsonschema.ValidationError) string {
	var text string
	switch k := ve.ErrorKind.(type) {
	case *kind.Type, *kind.Enum, *kind.Const, *kind.Required, *kind.Dependency, *kind.DependentRequired, *kind.AdditionalProperties,
		*kind.MinProperties, *kind.MaxProperties, *kind.MinItems, *kind.MaxItems, *kind.AdditionalItems, *kind.UniqueItems,
		*kind.MinLength, *kind.MaxLength:
		return ve.Error()
	case *kind.Pattern:
		text = fmt.Sprintf("does not match pattern '%s'", k.Want)
	case *kind.Format:
		text = "is not a valid " + k.Want
	case *kind.Minimum:
		text = "must be at least " + k.Want.RatString()
	case *kind.Maximum:
		text = "must be at most " + k.Want.RatString()
	case *kind.ExclusiveMinimum:
		text = "must be more than " + k.Want.RatString()
	case *kind.ExclusiveMaximum:
		text = "must be less than " + k.Want.RatString()
	case *kind.MultipleOf:
		text = "must be a multiple of " + k.Want.RatString()
	default:
		text = "does not match the schema"
		if path := ve.ErrorKind.KeywordPath(); len(path) > 0 {
			text = fmt.Sprintf("'%s' failed", path[0])
		}
	}
	at := ""
	for _, p := range ve.InstanceLocation {
		at += "/" + p
	}
	return fmt.Sprintf("at '%s': %s", at, text)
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
