package values

import (
	"errors"
	"fmt"
	"sort"

	"k8s.io/apimachinery/pkg/labels"
)

// Overlay is one overlay layer.
type Overlay struct {
	Name     string
	Priority int
	Values   map[string]any
}

// BuildInput is every layer of an instance's values.
type BuildInput struct {
	Defaults map[string]any
	Overlays []Overlay
	Instance map[string]any
	Vars     Vars
	Schema   *Schema
}

// Build renders each layer, merges defaults < overlays (lowest priority
// first, then by name) < instance, and validates the result. When only the schema
// refuses the result, the error is a *SchemaError and the merged values come with it.
func Build(in BuildInput) (map[string]any, error) {
	ovs := append([]Overlay(nil), in.Overlays...)
	sort.SliceStable(ovs, func(i, j int) bool {
		if ovs[i].Priority != ovs[j].Priority {
			return ovs[i].Priority < ovs[j].Priority
		}
		return ovs[i].Name < ovs[j].Name
	})
	layers := make([]map[string]any, 0, len(ovs)+2)
	add := func(name string, l map[string]any) error {
		if l == nil {
			return nil
		}
		r, err := Render(l, in.Vars)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		layers = append(layers, r)
		return nil
	}
	if err := add("default values", in.Defaults); err != nil {
		return nil, err
	}
	for _, o := range ovs {
		if err := add("overlay "+o.Name, o.Values); err != nil {
			return nil, err
		}
	}
	if err := add("instance values", in.Instance); err != nil {
		return nil, err
	}
	out := Merge(layers...)
	if in.Schema != nil {
		if err := in.Schema.Validate(out); err != nil {
			var se *SchemaError
			if errors.As(err, &se) {
				return out, err
			}
			return nil, err
		}
	}
	return out, nil
}

// Matches reports whether a Kubernetes label selector matches labels.
func Matches(selector string, l map[string]string) (bool, error) {
	s, err := labels.Parse(selector)
	if err != nil {
		return false, fmt.Errorf("selector %q: %w", selector, err)
	}
	return s.Matches(labels.Set(l)), nil
}
