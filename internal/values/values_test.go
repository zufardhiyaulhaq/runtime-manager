package values

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func m(s string) map[string]any {
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		panic(err)
	}
	return v
}

func eq(t *testing.T, got, want map[string]any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Errorf("got %s, want %s", g, w)
	}
}

var vars = Vars{Cluster: ClusterVars{Name: "c1", Env: "prod", Provider: "p", Labels: map[string]string{"region": "r1"}}, Instance: "cert-manager", Namespace: "cm"}

func TestMergeMapsDeep(t *testing.T) {
	eq(t, Merge(m(`{"a":{"b":1,"c":2}}`), m(`{"a":{"c":3}}`)), m(`{"a":{"b":1,"c":3}}`))
}

func TestMergeListReplaces(t *testing.T) {
	eq(t, Merge(m(`{"l":[1,2]}`), m(`{"l":[3]}`)), m(`{"l":[3]}`))
}

func TestMergeNullRemoves(t *testing.T) {
	eq(t, Merge(m(`{"a":1,"b":2}`), m(`{"b":null}`)), m(`{"a":1}`))
}

func TestMergeDoesNotMutate(t *testing.T) {
	a, b := m(`{"a":{"b":1}}`), m(`{"a":{"c":2},"d":null}`)
	ac, bc := m(`{"a":{"b":1}}`), m(`{"a":{"c":2},"d":null}`)
	_ = Merge(a, b)
	if !reflect.DeepEqual(a, ac) || !reflect.DeepEqual(b, bc) {
		t.Errorf("inputs changed: %v %v", a, b)
	}
}

func TestRenderVars(t *testing.T) {
	got, err := Render(m(`{"name":"{{ .Cluster.Name }}-{{ .Instance }}","n":{"x":"{{.Cluster.Labels.region}}"}}`), vars)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got, m(`{"name":"c1-cert-manager","n":{"x":"r1"}}`))
}

func TestRenderKeepsNonStrings(t *testing.T) {
	got, err := Render(m(`{"n":3,"b":true,"l":["{{ .Namespace }}",1]}`), vars)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got, m(`{"n":3,"b":true,"l":["cm",1]}`))
}

func TestRenderUnknownKeyFails(t *testing.T) {
	_, err := Render(m(`{"x":"{{ .Cluster.Region }}"}`), vars)
	if err == nil || !strings.Contains(err.Error(), ".Cluster.Region") {
		t.Fatalf("err = %v", err)
	}
}

func TestRenderMissingLabelFails(t *testing.T) {
	_, err := Render(m(`{"x":"{{ .Cluster.Labels.team }}"}`), vars)
	if err == nil || !strings.Contains(err.Error(), "team") {
		t.Fatalf("err = %v", err)
	}
}

func TestRenderRejectsFunctions(t *testing.T) {
	for _, s := range []string{`{{ printf "%s" .Instance }}`, `{{ if .Instance }}x{{ end }}`, `{{ $x := .Instance }}`, `{{ .Instance | len }}`} {
		b, _ := json.Marshal(map[string]any{"x": s})
		if _, err := Render(m(string(b)), vars); err == nil {
			t.Errorf("%s: want error", s)
		}
	}
}

func TestRenderLabelKeyNotIdentifier(t *testing.T) {
	v := vars
	v.Cluster.Labels = map[string]string{"topology.kubernetes.io/zone": "a"}
	if _, err := Render(m(`{"x":"y"}`), v); err != nil {
		t.Fatalf("plain values: %v", err)
	}
	_, err := Render(m(`{"x":"{{ .Cluster.Labels.zone }}"}`), v)
	if err == nil || !strings.Contains(err.Error(), "topology.kubernetes.io/zone") || !strings.Contains(err.Error(), "cannot be used in a template") {
		t.Fatalf("err = %v", err)
	}
}

func TestOverlayOrder(t *testing.T) {
	got, err := Build(BuildInput{Overlays: []Overlay{{Name: "hi", Priority: 10, Values: m(`{"r":10}`)}, {Name: "lo", Priority: 5, Values: m(`{"r":5}`)}}, Vars: vars})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got, m(`{"r":10}`))
}

func TestOverlayTieByName(t *testing.T) {
	got, err := Build(BuildInput{Overlays: []Overlay{{Name: "b", Values: m(`{"r":"b"}`)}, {Name: "a", Values: m(`{"r":"a"}`)}}, Vars: vars})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got, m(`{"r":"b"}`))
}

func TestBuildLayerOrder(t *testing.T) {
	got, err := Build(BuildInput{Defaults: m(`{"a":1,"b":1,"c":1}`), Overlays: []Overlay{{Name: "o", Values: m(`{"b":2,"c":2}`)}}, Instance: m(`{"c":3}`), Vars: vars})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got, m(`{"a":1,"b":2,"c":3}`))
}

const replicasSchema = `{"type":"object","properties":{"replicas":{"type":"integer"}}}`

func TestBuildValidatesFinal(t *testing.T) {
	s, err := CompileSchema(json.RawMessage(replicasSchema))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Build(BuildInput{Defaults: m(`{"replicas":1}`), Instance: m(`{"replicas":"two"}`), Vars: vars, Schema: s})
	if err == nil || !strings.Contains(err.Error(), "/replicas") {
		t.Fatalf("err = %v", err)
	}
	if _, err := Build(BuildInput{Defaults: m(`{"replicas":1}`), Instance: m(`{"replicas":2}`), Vars: vars, Schema: s}); err != nil {
		t.Fatalf("valid values: %v", err)
	}
}

func TestCompileSchemaRejectsBad(t *testing.T) {
	if _, err := CompileSchema(json.RawMessage(`{"type":"nope"}`)); err == nil {
		t.Fatal("want error")
	}
}

func TestOutside(t *testing.T) {
	s, err := CompileSchema(json.RawMessage(`{"type":"object","properties":{"a":{"type":"object","properties":{"b":{}}},"m":{"type":"object"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	got := s.Outside(m(`{"a":{"b":1,"x":2},"y":3,"m":{"free":1}}`))
	if strings.Join(got, ",") != "a.x,y" {
		t.Errorf("outside = %v, want [a.x y]", got)
	}
}

func TestOutsideEmptySchema(t *testing.T) {
	s, _ := CompileSchema(json.RawMessage(`{}`))
	if got := s.Outside(m(`{"k":1}`)); strings.Join(got, ",") != "k" {
		t.Errorf("outside = %v, want [k]", got)
	}
}

func TestMatchesSelector(t *testing.T) {
	ok, err := Matches("env in (prod,stg),tier=edge", map[string]string{"env": "prod", "tier": "edge"})
	if err != nil || !ok {
		t.Errorf("ok = %v err = %v", ok, err)
	}
	ok, _ = Matches("env=stg", map[string]string{"env": "prod"})
	if ok {
		t.Error("env=stg matched prod")
	}
	if _, err := Matches("env in (", nil); err == nil {
		t.Error("want parse error")
	}
}

// An error of a build is stored, and viewers read it. It names the field and what the
// schema wants, never the value.
func TestBuildErrorHasNoValue(t *testing.T) {
	for name, tc := range map[string]struct{ schema, values, want string }{
		"pattern":          {`{"properties":{"a":{"pattern":"^x$"}}}`, `{"a":"s3cret"}`, `at '/a': does not match pattern '^x$'`},
		"format":           {`{"$schema":"http://json-schema.org/draft-07/schema#","properties":{"a":{"format":"ipv4"}}}`, `{"a":"s3cret"}`, `at '/a': is not a valid ipv4`},
		"minimum":          {`{"properties":{"a":{"minimum":8000}}}`, `{"a":7331}`, `at '/a': must be at least 8000`},
		"exclusiveMaximum": {`{"properties":{"a":{"exclusiveMaximum":8}}}`, `{"a":7331}`, `at '/a': must be less than 8`},
		"multipleOf":       {`{"properties":{"a":{"multipleOf":2}}}`, `{"a":7331}`, `at '/a': must be a multiple of 2`},
		"type":             {`{"properties":{"a":{"type":"integer"}}}`, `{"a":"s3cret"}`, `at '/a': got string, want integer`},
		"enum":             {`{"properties":{"a":{"enum":["x","y"]}}}`, `{"a":"s3cret"}`, `at '/a': value must be one of 'x', 'y'`},
		"required":         {`{"required":["b"]}`, `{"a":"s3cret"}`, `at '': missing property 'b'`},
		"2 fields":         {`{"properties":{"a":{"type":"integer"}},"required":["b"]}`, `{"a":"s3cret"}`, `at '/a': got string, want integer`},
		"not":              {`{"properties":{"a":{"not":{"type":"string"}}}}`, `{"a":"s3cret"}`, `at '/a': does not match the schema`},
		"fraction":         {`{"properties":{"a":{"maximum":0.1}}}`, `{"a":7331}`, `at '/a': must be at most 0.1`},
		"small fraction":   {`{"properties":{"a":{"multipleOf":0.125}}}`, `{"a":7331.3}`, `at '/a': must be a multiple of 0.125`},
		"property names":   {`{"properties":{"a":{"propertyNames":{"pattern":"^x$"}}}}`, `{"a":{"Key":"s3cret"}}`, `schema: at '/a': the name of the key 'Key' is wrong: does not match pattern '^x$'`},
		"anyOf":            {`{"properties":{"a":{"anyOf":[{"type":"integer"},{"type":"null"}]}}}`, `{"a":"s3cret"}`, `schema: at '/a': one of these rules must match: (got string, want integer) or (got string, want null)`},
		"oneOf, none":      {`{"properties":{"a":{"oneOf":[{"type":"integer"},{"pattern":"^x$"}]}}}`, `{"a":"s3cret"}`, `schema: at '/a': one of these rules must match: (got string, want integer) or (does not match pattern '^x$')`},
		"oneOf, 2":         {`{"properties":{"a":{"oneOf":[{"type":"string"},{"minLength":1}]}}}`, `{"a":"s3cret"}`, `at '/a': only one of the rules of 'oneOf' may match, and more than one does`},
		"anyOf, deeper":    {`{"properties":{"a":{"anyOf":[{"properties":{"b":{"type":"integer"}},"required":["c"]},{"type":"null"}]}}}`, `{"a":{"b":"s3cret"}}`, `schema: at '/a': one of these rules must match: (at '/a/b': got string, want integer and missing property 'c') or (got object, want null)`},
		"contains":         {`{"properties":{"a":{"contains":{"type":"integer"}}}}`, `{"a":["s3cret","s3cret"]}`, `schema: at '/a': 'contains' failed`},
		"template":         {`{}`, `{"a":{"b":"s3cret {{ printf 7331 }}"}}`, `instance values: a: b: `},
		"broken template":  {`{}`, `{"a":["s3cret {{ 7331"]}`, `instance values: a: [0]: `},
		"control flow":     {`{}`, `{"a":"s3cret {{ if .Instance }}7331{{ end }}"}`, `instance values: a: `},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := CompileSchema(json.RawMessage(tc.schema))
			if err != nil {
				t.Fatal(err)
			}
			_, err = Build(BuildInput{Instance: m(tc.values), Vars: vars, Schema: s})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %s", err, tc.want)
			}
			for _, bad := range []string{"s3cret", "7331", "file:"} {
				if strings.Contains(err.Error(), bad) {
					t.Errorf("err = %v has %s", err, bad)
				}
			}
		})
	}
}
