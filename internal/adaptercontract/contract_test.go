package adaptercontract_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"gopkg.in/yaml.v3"

	adapterspec "github.com/zufardhiyaulhaq/runtime-manager/api/adapters"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
)

var jsonHeader = http.Header{"Content-Type": {"application/json"}}

func TestFilesValid(t *testing.T) {
	for _, name := range []string{"inventory", "approval", "events", "catalog"} {
		if len(adapterspec.Files[name]) == 0 {
			t.Errorf("no contract file %q", name)
		}
	}
	for name := range adapterspec.Files {
		doc, err := adaptercontract.Load(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if doc.OpenAPI != "3.1.0" {
			t.Errorf("%s: openapi = %q, want 3.1.0", name, doc.OpenAPI)
		}
		want := map[string]string{"inventory": "2.0.0", "events": "2.0.0", "approval": "1.0.0", "catalog": "2.0.0"}[name]
		if doc.Info.Version != want {
			t.Errorf("%s: info.version = %q, want %q", name, doc.Info.Version, want)
		}
		if len(doc.Servers) != 0 {
			t.Errorf("%s: has servers; the paths are relative to the url in the config", name)
		}
	}
	if _, err := adaptercontract.Load("nope"); err == nil {
		t.Error("Load of an unknown name gave no error")
	}
}

// A code generator takes one file, so no file points to another one.
func TestFilesStandAlone(t *testing.T) {
	for name, b := range adapterspec.Files {
		var root yaml.Node
		if err := yaml.Unmarshal(b, &root); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var walk func(n *yaml.Node)
		walk = func(n *yaml.Node) {
			if n.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(n.Content); i += 2 {
					if n.Content[i].Value == "$ref" && !strings.HasPrefix(n.Content[i+1].Value, "#") {
						t.Errorf("%s:%d: $ref %q points out of the file", name, n.Content[i].Line, n.Content[i+1].Value)
					}
				}
			}
			for _, c := range n.Content {
				walk(c)
			}
		}
		walk(&root)
	}
}

// A code generator reads "type: object" alone as an object with no fields, so
// an object with free content says additionalProperties.
func TestFreeObjectsSaySo(t *testing.T) {
	for name, b := range adapterspec.Files {
		var root yaml.Node
		if err := yaml.Unmarshal(b, &root); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var walk func(n *yaml.Node, example bool)
		walk = func(n *yaml.Node, example bool) {
			object, says := false, false
			for i := 0; n.Kind == yaml.MappingNode && i+1 < len(n.Content); i += 2 {
				switch k, v := n.Content[i].Value, n.Content[i+1]; k {
				case "type":
					object = v.Value == "object" || slices.ContainsFunc(v.Content, func(t *yaml.Node) bool { return t.Value == "object" })
				case "properties", "additionalProperties":
					says = true
				}
			}
			if object && !says && !example {
				t.Errorf("%s:%d: an object with no properties and no additionalProperties", name, n.Line)
			}
			for i, c := range n.Content {
				walk(c, example || n.Kind == yaml.MappingNode && i%2 == 1 && strings.HasPrefix(n.Content[i-1].Value, "example"))
			}
		}
		walk(&root, false)
	}
}

func TestEveryAnswerHasExample(t *testing.T) {
	for name := range adapterspec.Files {
		doc, err := adaptercontract.Load(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for path, item := range doc.Paths.Map() {
			for method, op := range item.Operations() {
				at := name + ": " + method + " " + path
				if op.RequestBody != nil {
					for ct, mt := range op.RequestBody.Value.Content {
						if mt.Example == nil && len(mt.Examples) == 0 {
							t.Errorf("%s: the %s request body has no example", at, ct)
						}
					}
				}
				for code, resp := range op.Responses.Map() {
					if len(resp.Value.Content) == 0 {
						continue
					}
					status, err := strconv.Atoi(code)
					if err != nil {
						t.Errorf("%s: answer %s has a body but no exact status", at, code)
						continue
					}
					ex, err := adaptercontract.Examples(name, method, path, status)
					if err != nil || len(ex) == 0 {
						t.Errorf("%s: answer %s: %d examples, err %v", at, code, len(ex), err)
					}
				}
			}
		}
	}
}

func TestExamples(t *testing.T) {
	// A 404 has no documented body, so it has no example.
	if ex, err := adaptercontract.Examples("inventory", "GET", "/clusters/{name}", 404); err != nil || len(ex) != 0 {
		t.Errorf("404: %d examples, err %v", len(ex), err)
	}
	for _, c := range []struct {
		name, method, path string
		status             int
	}{
		{"nope", "GET", "/clusters", 200},
		{"inventory", "GET", "/nope", 200},
		{"inventory", "POST", "/clusters", 200},
		{"inventory", "GET", "/clusters", 418},
	} {
		if _, err := adaptercontract.Examples(c.name, c.method, c.path, c.status); err == nil {
			t.Errorf("Examples(%v) gave no error", c)
		}
	}
}

func validateInventory(path string, status int, h http.Header, body string) error {
	return adaptercontract.ValidateResponse("inventory", httptest.NewRequest("GET", path, nil), status, h, []byte(body))
}

func TestCleanHidesValue(t *testing.T) {
	err := validateInventory("/clusters", 200, jsonHeader, `{"clusters":[{"name":"s3cr3t-value","endpoint":5}]}`)
	if err == nil {
		t.Fatal("a bad answer was accepted")
	}
	got := adaptercontract.Clean(err)
	if !strings.Contains(got, "/clusters/0/endpoint") {
		t.Errorf("Clean = %q, want the pointer /clusters/0/endpoint", got)
	}
	if strings.Contains(got, "s3cr3t-value") || strings.Contains(got, "5") {
		t.Errorf("Clean shows a value: %q", got)
	}
}

func TestCleanLines(t *testing.T) {
	const ok = `{"name":"c1","endpoint":{"server":"https://10.0.0.10:6443"}}`
	for _, c := range []struct {
		name, path string
		status     int
		header     http.Header
		body, want string
	}{
		{"valid", "/clusters/c1", 200, jsonHeader, ok, ""},
		{"unknown field", "/clusters/c1", 200, jsonHeader, `{"name":"c1","owner":"x","endpoint":{"server":"https://10.0.0.10:6443","zone":1}}`, ""},
		{"content type with a charset", "/clusters/c1", 200, http.Header{"Content-Type": {"application/json; charset=utf-8"}}, ok, ""},
		{"404", "/clusters/c1", 404, nil, "s3cr3t", ""},
		{"wrong type", "/clusters/c1", 200, jsonHeader, `{"name":"s3cr3t","endpoint":"s3cr3t"}`, "/endpoint: type"},
		{"missing in an object", "/clusters/c1", 200, jsonHeader, `{"name":"s3cr3t","endpoint":{"host":"s3cr3t"}}`, "/endpoint/server: required"},
		{"missing at the top", "/clusters", 200, jsonHeader, `{"s3cr3t":"s3cr3t"}`, "/clusters: required"},
		{"2 problems", "/clusters/c1", 200, jsonHeader, `{"name":["s3cr3t"],"endpoint":"s3cr3t"}`, "/endpoint: type\n/name: type"},
		{"a map key", "/clusters/c1", 200, jsonHeader, `{"name":"s3cr3t","labels":{"s3cr3t":["s3cr3t"]},"endpoint":{"server":"s3cr3t"}}`, "/labels/*: type"},
		{"a map key that is a number", "/clusters/c1", 200, jsonHeader, `{"name":"s3cr3t","labels":{"12345":["s3cr3t"]},"endpoint":{"server":"s3cr3t"}}`, "/labels/*: type"},
		{"null", "/clusters/c1", 200, jsonHeader, `{"name":null,"endpoint":{"server":null}}`, "/endpoint/server: type\n/name: type"},
		{"not JSON", "/clusters/c1", 200, jsonHeader, `s3cr3t`, "body: not valid JSON"},
		{"empty", "/clusters/c1", 200, jsonHeader, ``, "body: not valid JSON"},
		{"content type", "/clusters/c1", 200, http.Header{"Content-Type": {"text/s3cr3t"}}, ok, "header Content-Type: not in the contract"},
		{"status", "/clusters/c1", 500, jsonHeader, `s3cr3t`, "status: not in the contract"},
		{"redirect", "/clusters/c1", 301, jsonHeader, `s3cr3t`, "status: not in the contract"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := validateInventory(c.path, c.status, c.header, c.body)
			if (err == nil) != (c.want == "") {
				t.Errorf("accepted = %v, want lines %q", err == nil, c.want)
			}
			if got := adaptercontract.Clean(err); got != c.want {
				t.Errorf("Clean = %q, want %q", got, c.want)
			}
		})
	}
}

// A key of a map comes from the service. It can hold a secret, or a newline
// that makes a false line.
func TestCleanHidesMapKey(t *testing.T) {
	err := validateInventory("/clusters", 200, jsonHeader, `{"clusters":[
		{"name":"c1","labels":{"a\nPASS fake":1},"endpoint":{"server":"https://10.0.0.10:6443"}},
		{"name":"c2","labels":{"s3cr3t-key":1},"endpoint":{"server":"https://10.0.0.11:6443"}}]}`)
	want := "/clusters/0/labels/*: type\n/clusters/1/labels/*: type"
	if got := adaptercontract.Clean(err); got != want {
		t.Errorf("Clean = %q, want %q", got, want)
	}
}

// A wrong name is a mistake of the caller, not of the service.
func TestCleanUnknownContract(t *testing.T) {
	r := httptest.NewRequest("GET", "/clusters", nil)
	_, loadErr := adaptercontract.Load("nope")
	_, examplesErr := adaptercontract.Examples("nope", "GET", "/clusters", 200)
	for name, err := range map[string]error{
		"Load":             loadErr,
		"Examples":         examplesErr,
		"ValidateRequest":  adaptercontract.ValidateRequest("nope", r, nil),
		"ValidateResponse": adaptercontract.ValidateResponse("nope", r, 200, jsonHeader, []byte(`{}`)),
	} {
		if got, want := adaptercontract.Clean(err), `contract file "nope": does not exist`; got != want {
			t.Errorf("%s: Clean = %q, want %q", name, got, want)
		}
	}
	_, err := adaptercontract.Examples("inventory", "GET", "/nope", 200)
	if got, want := adaptercontract.Clean(err), `contract file "inventory": has no GET /nope`; got != want {
		t.Errorf("Clean = %q, want %q", got, want)
	}
}

func TestValidateRequest(t *testing.T) {
	const approval = `{"operation_id":"1","kind":"update","cluster":"c1","instance":"","actor":"","approval_ref":"","summary":"","callback_url":""}`
	const evt = `{"id":"1","type":"breaker.reset","time":"2026-12-11T08:00:00Z","subject":{"kind":"k","key":"a"},"data":{}}`
	event := func(typ string) http.Header {
		return http.Header{"Content-Type": {"application/json"}, "X-Event-Id": {"1"}, "X-Event-Type": {typ},
			"X-Event-Timestamp": {"1"}, "X-Event-Signature": {"sha256=" + strings.Repeat("0", 64)}}
	}
	for _, c := range []struct {
		name, contract, method, path string
		header                       http.Header
		body, want                   string
	}{
		{"list", "inventory", "GET", "/clusters", nil, "", ""},
		{"one, escaped", "inventory", "GET", "/clusters/a%2Fb", nil, "", ""},
		{"path", "inventory", "GET", "/s3cr3t", nil, "", "path: not in the contract"},
		{"method", "inventory", "DELETE", "/clusters", nil, "", "method: not in the contract"},
		{"kubeconfig", "inventory", "GET", "/clusters/a%2Fb/kubeconfig", nil, "", ""},
		{"ticket", "approval", "POST", "/", jsonHeader, approval, ""},
		{"no body", "approval", "POST", "/", jsonHeader, "", "body: required"},
		{"not JSON", "approval", "POST", "/", jsonHeader, "s3cr3t", "body: not valid JSON"},
		{"content type", "approval", "POST", "/", http.Header{"Content-Type": {"text/s3cr3t"}}, approval, "header Content-Type: not in the contract"},
		{"no operation", "approval", "POST", "/", jsonHeader, strings.Replace(approval, `"operation_id":"1",`, "", 1), "/operation_id: required"},
		// A later minor version can add a kind. A server made from the file
		// must not refuse it.
		{"a kind of a later version", "approval", "POST", "/", jsonHeader, strings.Replace(approval, "update", "s3cr3t", 1), ""},
		{"a kind that is not a string", "approval", "POST", "/", jsonHeader, strings.Replace(approval, `"update"`, "5", 1), "/kind: enum\n/kind: type"},
		{"a type of a later version", "events", "POST", "/", event("cluster.s3cr3t"), strings.Replace(evt, "breaker.reset", "cluster.s3cr3t", 1), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			// The body of r was read already, as in a server that records its calls.
			r := httptest.NewRequest(c.method, c.path, http.NoBody)
			r.Header = c.header
			err := adaptercontract.ValidateRequest(c.contract, r, []byte(c.body))
			if (err == nil) != (c.want == "") {
				t.Errorf("accepted = %v, want lines %q", err == nil, c.want)
			}
			if got := adaptercontract.Clean(err); got != c.want {
				t.Errorf("Clean = %q, want %q", got, c.want)
			}
		})
	}
}

// An answer with a schema of one level goes through the other validator of
// kin-openapi. Its lines must have the same form.
func TestCleanKubeconfigAnswer(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{`{"kubeconfig":"a3Vi"}`, ""},
		{`{"s3cr3t":"s3cr3t"}`, "/kubeconfig: required"},
		{`{"kubeconfig":["s3cr3t"]}`, "/kubeconfig: type"},
		{`{"kubeconfig":""}`, "/kubeconfig: minLength"},
		{`"s3cr3t"`, "/: type"},
		{`null`, "/: type"},
	} {
		r := httptest.NewRequest("GET", "/clusters/c1/kubeconfig", nil)
		err := adaptercontract.ValidateResponse("inventory", r, 200, jsonHeader, []byte(c.body))
		if (err == nil) != (c.want == "") {
			t.Errorf("%s: accepted = %v, want lines %q", c.body, err == nil, c.want)
		}
		if got := adaptercontract.Clean(err); got != c.want {
			t.Errorf("%s: Clean = %q, want %q", c.body, got, c.want)
		}
	}
}

// Clean uses its own words for an error that is not a schema error.
func TestCleanOtherErrors(t *testing.T) {
	header := &openapi3.Parameter{In: "header", Name: "X-Id"}
	for _, c := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{errors.New("s3cr3t"), "body: not valid"},
		{&openapi3filter.RequestError{Parameter: header, Err: openapi3filter.ErrInvalidRequired}, "header X-Id: required"},
		{&openapi3filter.RequestError{Parameter: header, Err: &openapi3filter.ParseError{Value: "s3cr3t"}}, "header X-Id: not valid"},
		{&openapi3filter.RequestError{Parameter: header, Reason: "s3cr3t", Err: &openapi3.SchemaError{Value: "s3cr3t", SchemaField: "pattern", Reason: "s3cr3t"}}, "header X-Id: pattern"},
		{openapi3.MultiError{
			&openapi3filter.RequestError{Parameter: header, Err: openapi3filter.ErrInvalidRequired},
			&openapi3filter.RequestError{RequestBody: &openapi3.RequestBody{}, Err: openapi3filter.ErrInvalidRequired},
		}, "body: required\nheader X-Id: required"},
	} {
		if got := adaptercontract.Clean(c.err); got != c.want {
			t.Errorf("Clean(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestBearerTokenIsOptional(t *testing.T) {
	for _, name := range []string{"inventory", "approval", "catalog"} {
		doc, err := adaptercontract.Load(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var none, bearer bool
		for _, s := range doc.Security {
			none = none || len(s) == 0
			_, ok := s["bearerAuth"]
			bearer = bearer || ok
		}
		if !none || !bearer {
			t.Errorf("%s: security = %v, want an optional bearerAuth", name, doc.Security)
		}
	}
}
