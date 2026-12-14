package values

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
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
	const nowhere = "\x00" // no problem is there, so each text says where it is
	return &SchemaError{Problems: texts(problems(ve), nowhere)}
}

// problem is one failed check: the JSON pointer of the field, and why.
type problem struct{ at, text string }

// texts are the problems as sorted texts, each one once. A problem at here does not
// say where it is.
func texts(list []problem, here string) []string {
	out := make([]string, 0, len(list))
	for _, p := range list {
		if p.at == here {
			out = append(out, p.text)
		} else {
			out = append(out, fmt.Sprintf("at '%s': %s", p.at, p.text))
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// problems lists the failed checks of ve. The texts of the library can have the value
// of a field, so only the ones that are known to have none are used. The name of a key
// is the name of a field, so it can be in a text.
func problems(ve *jsonschema.ValidationError) []problem {
	at := ""
	for _, p := range ve.InstanceLocation {
		at += "/" + p
	}
	one := func(format string, a ...any) []problem { return []problem{{at, fmt.Sprintf(format, a...)}} }
	switch k := ve.ErrorKind.(type) {
	case *kind.Type, *kind.Enum, *kind.Const, *kind.Required, *kind.Dependency, *kind.DependentRequired, *kind.AdditionalProperties,
		*kind.MinProperties, *kind.MaxProperties, *kind.MinItems, *kind.MaxItems, *kind.AdditionalItems, *kind.UniqueItems,
		*kind.MinLength, *kind.MaxLength:
		bare := &jsonschema.ValidationError{SchemaURL: ve.SchemaURL, ErrorKind: ve.ErrorKind}
		return one("%s", strings.TrimPrefix(bare.Error(), "at '': "))
	case *kind.Pattern:
		return one("does not match pattern '%s'", k.Want)
	case *kind.Format:
		return one("is not a valid %s", k.Want)
	case *kind.Minimum:
		return one("must be at least %s", decimal(k.Want))
	case *kind.Maximum:
		return one("must be at most %s", decimal(k.Want))
	case *kind.ExclusiveMinimum:
		return one("must be more than %s", decimal(k.Want))
	case *kind.ExclusiveMaximum:
		return one("must be less than %s", decimal(k.Want))
	case *kind.MultipleOf:
		return one("must be a multiple of %s", decimal(k.Want))
	case *kind.PropertyNames:
		// The causes are about the name, so their place is empty.
		why := texts(causes(ve), "")
		if len(why) == 0 {
			why = []string{"does not match the schema"}
		}
		return one("the name of the key '%s' is wrong: %s", k.Property, strings.Join(why, " and "))
	case *kind.AnyOf:
		return one("%s", rules(ve, at))
	case *kind.OneOf:
		if len(k.Subschemas) > 0 {
			return one("only one of the rules of 'oneOf' may match, and more than one does")
		}
		return one("%s", rules(ve, at))
	case *kind.Contains, *kind.MinContains:
		// The causes are about each item, but not every item must match.
		return one("'%s' failed", ve.ErrorKind.KeywordPath()[0])
	}
	if len(ve.Causes) > 0 {
		return causes(ve)
	}
	if path := ve.ErrorKind.KeywordPath(); len(path) > 0 {
		return one("'%s' failed", path[0])
	}
	return one("does not match the schema")
}

func causes(ve *jsonschema.ValidationError) []problem {
	var out []problem
	for _, c := range ve.Causes {
		out = append(out, problems(c)...)
	}
	return out
}

// rules is the text of an anyOf or a oneOf at which no rule matches. Each cause is one
// rule.
func rules(ve *jsonschema.ValidationError, at string) string {
	var out []string
	for _, c := range ve.Causes {
		out = append(out, "("+strings.Join(texts(problems(c), at), " and ")+")")
	}
	return "one of these rules must match: " + strings.Join(out, " or ")
}

// decimal writes a limit as a schema does, and not as a fraction.
func decimal(r *big.Rat) string {
	digits, _ := r.FloatPrec()
	return r.FloatString(digits)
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
