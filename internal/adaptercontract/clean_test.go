package adaptercontract

import (
	"errors"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

// A broken contract file is our mistake, so Clean does not blame the service.
func TestCleanBrokenFile(t *testing.T) {
	contracts["broken"] = sync.OnceValues(func() (contract, error) { return parse([]byte("openapi: 3.1.0\n")) })
	t.Cleanup(func() { delete(contracts, "broken") })
	err := ValidateResponse("broken", httptest.NewRequest("GET", "/", nil), 200, nil, nil)
	if got, want := Clean(err), `contract file "broken": is not valid`; got != want {
		t.Errorf("Clean = %q, want %q", got, want)
	}
	if err == nil || errors.Unwrap(err) == nil {
		t.Errorf("err = %v, want one that says what is wrong in the file", err)
	}
}

// pointer shows a key only when the schema names it.
func TestPointer(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData([]byte(`
openapi: 3.1.0
info: {title: t, version: 1.0.0}
paths: {}
components:
  schemas:
    Node:
      type: object
      required: [kind]
      properties:
        a/b~c: {type: string}
        child: {$ref: '#/components/schemas/Node'}
        list: {type: array, items: {$ref: '#/components/schemas/Node'}}
        pair: {type: array, prefixItems: [{type: string}, {type: object, properties: {x: {type: string}}}]}
        map: {type: object, additionalProperties: {$ref: '#/components/schemas/Node'}}
        free: {type: object}
      allOf: [{properties: {all: {type: string}}}]
      anyOf: [{properties: {any: {type: string}}}, {properties: {map: {type: object}}}]
      oneOf: [{$ref: '#/components/schemas/Other'}]
      if: {properties: {kind: {const: x}}}
      then: {properties: {then: {type: string}}}
      else: {properties: {else: {type: string}}}
    Other:
      properties: {one: {type: object, properties: {deep: {type: string}}}}
      allOf: [{$ref: '#/components/schemas/Node'}]
`))
	if err != nil {
		t.Fatal(err)
	}
	node := doc.Components.Schemas["Node"].Value
	for _, c := range []struct {
		schema *openapi3.Schema
		path   []string
		want   string
	}{
		{node, nil, "/"},
		{node, []string{"a/b~c"}, "/a~1b~0c"},
		{node, []string{"kind"}, "/kind"},
		{node, []string{"child", "child", "list", "3", "kind"}, "/child/child/list/3/kind"},
		{node, []string{"pair", "1", "x"}, "/pair/1/x"},
		{node, []string{"map", "s3cr3t", "child"}, "/map/*/child"},
		{node, []string{"map", "7"}, "/map/*"},
		{node, []string{"list", "s3cr3t"}, "/list/*"},
		{node, []string{"free", "s3cr3t", "child"}, "/free/*/*"},
		{node, []string{"s3cr3t"}, "/*"},
		{node, []string{"all"}, "/all"},
		{node, []string{"any"}, "/any"},
		{node, []string{"one", "deep"}, "/one/deep"},
		{node, []string{"then"}, "/then"},
		{node, []string{"else"}, "/else"},
		{nil, []string{"s3cr3t", "0"}, "/*/*"},
	} {
		if got := pointer(c.schema, c.path); got != c.want {
			t.Errorf("pointer(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}
