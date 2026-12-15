package adaptercontract_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	apispec "github.com/zufardhiyaulhaq/runtime-manager/api"
	adapterspec "github.com/zufardhiyaulhaq/runtime-manager/api/adapters"
)

// schemaFile gives the schemas of an OpenAPI file. get puts the target in place
// of each $ref.
type schemaFile map[string]any

func readSchemas(t *testing.T, b []byte) schemaFile {
	t.Helper()
	var doc struct {
		Components struct{ Schemas map[string]any }
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Components.Schemas
}

func (f schemaFile) get(t *testing.T, name string) map[string]any {
	t.Helper()
	s, ok := f[name].(map[string]any)
	if !ok {
		t.Fatalf("no schema %q", name)
	}
	return f.resolve(t, s).(map[string]any)
}

func (f schemaFile) resolve(t *testing.T, v any) any {
	t.Helper()
	switch v := v.(type) {
	case map[string]any:
		if ref, ok := v["$ref"].(string); ok {
			return f.get(t, strings.TrimPrefix(ref, "#/components/schemas/"))
		}
		out := map[string]any{}
		for k, e := range v {
			out[k] = f.resolve(t, e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = f.resolve(t, e)
		}
		return out
	}
	return v
}

// writable gives the properties of an API schema that a client may send, and
// its required list. It joins the parts of allOf.
func writable(s map[string]any) (props map[string]any, required []any) {
	props = map[string]any{}
	parts, _ := s["allOf"].([]any)
	for _, p := range append(parts, s) {
		p := p.(map[string]any)
		req, _ := p["required"].([]any)
		required = append(required, req...)
		more, _ := p["properties"].(map[string]any)
		for name, prop := range more {
			if prop.(map[string]any)["readOnly"] != true {
				props[name] = prop
			}
		}
	}
	return props, required
}

// optionalNull changes the API properties in the one way that the catalog
// differs everywhere: an optional field can be null, also in an object inside.
// values_schema cannot: the core refuses it.
func optionalNull(props map[string]any, required []any) {
	for name, p := range props {
		p := p.(map[string]any)
		if !slices.Contains(required, any(name)) && name != "values_schema" {
			if one, ok := p["type"].(string); ok {
				p["type"] = []any{one, "null"}
			}
			if enum, ok := p["enum"].([]any); ok {
				p["enum"] = append(enum, nil)
			}
		}
		for _, in := range []any{p, p["items"]} {
			if in, ok := in.(map[string]any); ok {
				if inner, ok := in["properties"].(map[string]any); ok {
					req, _ := in["required"].([]any)
					optionalNull(inner, req)
				}
			}
		}
	}
}

// The catalog file copies the writable part of 3 API schemas. The list of
// differences is here, and nowhere else:
//
//   - an optional field can be null, but not values_schema (optionalNull)
//   - a version has no status "missing": only runtime-manager sets it
//   - status and uninstall_policy can be "": it means the default
//   - an addon also has the lists versions and overlays. Both are required and
//     cannot be null: no list must not look like an empty list, which removes
func TestCatalogSchemasMatchAPI(t *testing.T) {
	api, cat := readSchemas(t, apispec.OpenAPI), readSchemas(t, adapterspec.Files["catalog"])
	for _, c := range []struct {
		catalog, api string
		own          []string                   // properties that only the catalog has
		change       func(props map[string]any) // the differences of this schema
	}{
		{"CatalogAddon", "Addon", []string{"versions", "overlays"}, func(props map[string]any) {
			p := props["uninstall_policy"].(map[string]any)
			p["enum"] = append(p["enum"].([]any), "")
		}},
		{"CatalogVersion", "AddonVersion", nil, func(props map[string]any) {
			p := props["status"].(map[string]any)
			enum := p["enum"].([]any)
			i := slices.Index(enum, any("missing"))
			if i < 0 {
				t.Fatal(`the API has no status "missing"`)
			}
			p["enum"] = append(slices.Delete(enum, i, i+1), "")
		}},
		{"CatalogOverlay", "Overlay", nil, func(map[string]any) {}},
	} {
		t.Run(c.catalog, func(t *testing.T) {
			got := cat.get(t, c.catalog)
			if _, ok := got["allOf"]; ok || got["additionalProperties"] != false || got["type"] != "object" {
				t.Error("must be one flat object with additionalProperties: false")
			}
			gotProps, _ := got["properties"].(map[string]any)
			for _, name := range c.own {
				if p, ok := gotProps[name].(map[string]any); !ok || p["type"] != "array" {
					t.Errorf("%s is not there, or its type is not only array", name)
				}
				delete(gotProps, name)
			}
			want, required := writable(api.get(t, c.api))
			for _, name := range []string{"source", "addon", "created_at", "updated_at"} {
				if want[name] != nil {
					t.Errorf("the API property %q is not read-only any more", name)
				}
			}
			c.change(want)
			optionalNull(want, required)
			for _, name := range c.own {
				required = append(required, name)
			}

			if g, w := slices.Sorted(maps.Keys(gotProps)), slices.Sorted(maps.Keys(want)); !slices.Equal(g, w) {
				t.Errorf("properties = %v, want %v", g, w)
			}
			if g, w := asJSON(t, got["required"]), asJSON(t, required); g != w {
				t.Errorf("required = %s, want %s", g, w)
			}
			for name, w := range want {
				if g, w := asJSON(t, gotProps[name]), asJSON(t, w); g != w {
					t.Errorf("%s = %s, want %s", name, g, w)
				}
			}
		})
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
