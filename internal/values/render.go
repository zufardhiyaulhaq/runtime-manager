package values

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"text/template/parse"
)

// Vars are the variables a values template may read.
type Vars struct {
	Cluster   ClusterVars
	Instance  string
	Namespace string
}

// ClusterVars are the cluster fields a template may read.
type ClusterVars struct {
	Name, Env, Provider string
	Labels              map[string]string
}

// Render renders every string value (not keys) of v. Only plain references
// such as {{ .Cluster.Name }} are allowed: no functions, pipelines or control
// flow. An unknown reference fails. The error names the key, and never holds the value.
func Render(v map[string]any, vars Vars) (map[string]any, error) {
	out, err := renderAny(v, vars)
	if err != nil {
		return nil, err
	}
	return out.(map[string]any), nil
}

func renderAny(v any, vars Vars) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			r, err := renderAny(x, vars)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			r, err := renderAny(x, vars)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = r
		}
		return out, nil
	case string:
		return renderString(t, vars)
	}
	return v, nil
}

var errTemplate = errors.New("the template is not valid: only references such as {{ .Cluster.Name }} are allowed")

func renderString(s string, vars Vars) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	trees, err := parse.Parse("v", s, "{{", "}}")
	if err != nil {
		return "", errTemplate // err can have parts of s
	}
	var b strings.Builder
	for _, n := range trees["v"].Root.Nodes {
		switch n := n.(type) {
		case *parse.TextNode:
			b.Write(n.Text)
		case *parse.ActionNode:
			field, ok := plainField(n)
			if !ok {
				return "", errTemplate
			}
			val, err := lookup(field, vars)
			if err != nil {
				return "", err
			}
			b.WriteString(val)
		default:
			return "", errTemplate
		}
	}
	return b.String(), nil
}

func plainField(n *parse.ActionNode) ([]string, bool) {
	p := n.Pipe
	if p == nil || len(p.Decl) > 0 || len(p.Cmds) != 1 || len(p.Cmds[0].Args) != 1 {
		return nil, false
	}
	f, ok := p.Cmds[0].Args[0].(*parse.FieldNode)
	if !ok {
		return nil, false
	}
	return f.Ident, true
}

func lookup(path []string, vars Vars) (string, error) {
	ref := "." + strings.Join(path, ".")
	switch {
	case len(path) == 1 && path[0] == "Instance":
		return vars.Instance, nil
	case len(path) == 1 && path[0] == "Namespace":
		return vars.Namespace, nil
	case len(path) == 2 && path[0] == "Cluster":
		switch path[1] {
		case "Name":
			return vars.Cluster.Name, nil
		case "Env":
			return vars.Cluster.Env, nil
		case "Provider":
			return vars.Cluster.Provider, nil
		}
	case len(path) == 3 && path[0] == "Cluster" && path[1] == "Labels":
		if v, ok := vars.Cluster.Labels[path[2]]; ok {
			return v, nil
		}
		msg := fmt.Sprintf("cluster label %q is not set", path[2])
		if odd := nonIdentifierKeys(vars.Cluster.Labels); len(odd) > 0 {
			msg += fmt.Sprintf("; label keys %q cannot be used in a template (use letters, digits and _ only)", odd)
		}
		return "", fmt.Errorf("%s (in %s)", msg, ref)
	}
	return "", fmt.Errorf("unknown template variable %s", ref)
}

func nonIdentifierKeys(labels map[string]string) []string {
	var out []string
	for k := range labels {
		if !isIdentifier(k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func isIdentifier(s string) bool {
	for i, r := range s {
		ok := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (i > 0 && r >= '0' && r <= '9')
		if !ok {
			return false
		}
	}
	return s != ""
}
