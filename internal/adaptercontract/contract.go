// Package adaptercontract checks calls and answers against the contract files
// of the services that runtime-manager calls (api/adapters).
//
// The errors of ValidateRequest and ValidateResponse can quote the body. Show
// them only through Clean.
package adaptercontract

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	adapterspec "github.com/zufardhiyaulhaq/runtime-manager/api/adapters"
)

// plainError is an error whose text holds no value of a request or an answer,
// so Clean can show it.
type plainError string

func (e plainError) Error() string { return string(e) }

const (
	errPath        plainError = "path: not in the contract"
	errMethod      plainError = "method: not in the contract"
	errStatus      plainError = "status: not in the contract"
	errContentType plainError = "header Content-Type: not in the contract"
)

type contract struct {
	doc    *openapi3.T
	router routers.Router
}

// contracts parses each file at its first use, and only once.
var contracts = func() map[string]func() (contract, error) {
	m := map[string]func() (contract, error){}
	for name, b := range adapterspec.Files {
		m[name] = sync.OnceValues(func() (contract, error) { return parse(b) })
	}
	return m
}()

func parse(b []byte) (contract, error) {
	doc, err := openapi3.NewLoader().LoadFromData(b)
	if err != nil {
		return contract{}, err
	}
	// Validate checks the examples against their schemas too.
	if err := doc.Validate(context.Background()); err != nil {
		return contract{}, err
	}
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		return contract{}, err
	}
	return contract{doc: doc, router: router}, nil
}

func load(name string) (contract, error) {
	f, ok := contracts[name]
	if !ok {
		return contract{}, fmt.Errorf("there is no adapter contract %q", name)
	}
	c, err := f()
	if err != nil {
		return contract{}, fmt.Errorf("adapter contract %q: %w", name, err)
	}
	return c, nil
}

// Load gives the contract file name, parsed and validated. Every caller gets
// the same document, so do not change it.
func Load(name string) (*openapi3.T, error) {
	c, err := load(name)
	return c.doc, err
}

// input finds the call of r in the contract. The path of r is relative to the
// url in the config.
func input(name string, r *http.Request) (*openapi3filter.RequestValidationInput, error) {
	c, err := load(name)
	if err != nil {
		return nil, err
	}
	route, params, err := c.router.FindRoute(r)
	switch {
	case errors.Is(err, routers.ErrMethodNotAllowed):
		return nil, errMethod
	case err != nil:
		return nil, errPath
	}
	return &openapi3filter.RequestValidationInput{
		Request: r, PathParams: params, Route: route,
		Options: &openapi3filter.Options{
			MultiError:          true,
			SkipSettingDefaults: true,
			AuthenticationFunc:  openapi3filter.NoopAuthenticationFunc,
		},
	}, nil
}

// ValidateRequest checks the method, path, headers and query of r, and body,
// against the contract name. The path of r is relative to the url in the
// config. It does not read r.Body, and it does not check the bearer token.
func ValidateRequest(name string, r *http.Request, body []byte) error {
	r = r.Clone(r.Context())
	r.Body, r.GetBody, r.ContentLength = io.NopCloser(bytes.NewReader(body)), nil, int64(len(body))
	in, err := input(name, r)
	if err != nil {
		return err
	}
	if rb := in.Route.Operation.RequestBody; rb != nil && len(body) > 0 && rb.Value.Content.Get(r.Header.Get("Content-Type")) == nil {
		return errContentType
	}
	return openapi3filter.ValidateRequest(r.Context(), in)
}

// ValidateResponse checks the answer to r against the contract name. A status
// that the contract does not document is an error.
func ValidateResponse(name string, r *http.Request, status int, h http.Header, body []byte) error {
	in, err := input(name, r)
	if err != nil {
		return err
	}
	resp := in.Route.Operation.Responses.Status(status)
	if resp == nil {
		resp = in.Route.Operation.Responses.Default()
	}
	if resp == nil {
		return errStatus
	}
	if len(resp.Value.Content) > 0 && resp.Value.Content.Get(h.Get("Content-Type")) == nil {
		return errContentType
	}
	out := &openapi3filter.ResponseValidationInput{RequestValidationInput: in, Status: status, Header: h, Options: in.Options}
	out.SetBodyBytes(body)
	return openapi3filter.ValidateResponse(r.Context(), out)
}

// Examples gives each example body of one documented answer, as JSON. path is
// the path as the contract writes it, such as /clusters/{name}. An answer
// with no documented body has no examples.
func Examples(name, method, path string, status int) ([][]byte, error) {
	doc, err := Load(name)
	if err != nil {
		return nil, err
	}
	item := doc.Paths.Value(path)
	if item == nil || item.GetOperation(method) == nil {
		return nil, fmt.Errorf("adapter contract %q has no %s %s", name, method, path)
	}
	resp := item.GetOperation(method).Responses.Status(status)
	if resp == nil {
		return nil, fmt.Errorf("adapter contract %q: %s %s has no answer %d", name, method, path, status)
	}
	var out [][]byte
	for _, ct := range slices.Sorted(maps.Keys(resp.Value.Content)) {
		mt := resp.Value.Content[ct]
		var values []any
		if mt.Example != nil {
			values = append(values, mt.Example)
		}
		for _, k := range slices.Sorted(maps.Keys(mt.Examples)) {
			values = append(values, mt.Examples[k].Value.Value)
		}
		for _, v := range values {
			b, err := json.Marshal(v)
			if err != nil {
				return nil, fmt.Errorf("adapter contract %q: an example of %s %s is not JSON: %w", name, method, path, err)
			}
			out = append(out, b)
		}
	}
	return out, nil
}

// Clean gives an error of this package as text that is safe to show: one line
// "<JSON pointer>: <schema keyword>" for each problem in a body, with "/" for
// the body itself. The pointer of a missing field is the place where it must
// be. A problem in a header, the query or the path names the
// parameter in place of the pointer. The text never holds a value. A pointer
// can hold a map key of the body, such as a label key.
func Clean(err error) string {
	lines := problems(err, "")
	slices.Sort(lines)
	return strings.Join(slices.Compact(lines), "\n")
}

// problems gives the lines of err. param names the parameter that err is
// about, and is empty for a body. It never uses the text of an error of
// kin-openapi, because that text can quote a value.
func problems(err error, param string) []string {
	if err == nil {
		return nil
	}
	if p, ok := err.(plainError); ok {
		return []string{string(p)}
	}
	if list, ok := err.(openapi3.MultiError); ok {
		var out []string
		for _, e := range list {
			out = append(out, problems(e, param)...)
		}
		return out
	}
	if re, ok := err.(*openapi3filter.RequestError); ok && re.Parameter != nil {
		param = re.Parameter.In + " " + re.Parameter.Name
	}
	if se, ok := err.(*openapi3.SchemaError); ok {
		return schemaProblems(se, param)
	}
	where := param
	if where == "" {
		where = "body"
	}
	if errors.Is(err, openapi3filter.ErrInvalidRequired) {
		return []string{where + ": required"}
	}
	if _, ok := err.(*openapi3filter.ParseError); ok {
		if param == "" {
			return []string{"body: not valid JSON"}
		}
		return []string{param + ": not valid"}
	}
	if next := errors.Unwrap(err); next != nil {
		return problems(next, param)
	}
	return []string{where + ": not valid"}
}

// schemaProblems gives the lines of the innermost schema errors of se. The
// outer ones only say that a part of them failed.
func schemaProblems(se *openapi3.SchemaError, param string) []string {
	if inner := schemaErrors(se.Origin); len(inner) > 0 {
		var out []string
		for _, e := range inner {
			out = append(out, schemaProblems(e, param)...)
		}
		return out
	}
	keyword := se.SchemaField
	if keyword == "" {
		keyword = "schema"
	}
	if param != "" {
		return []string{param + ": " + keyword}
	}
	path := se.JSONPointer()
	// kin-openapi has 2 validators. One gives the pointer of the missing field,
	// the other the pointer of the object that misses it.
	var ve *jsonschema.ValidationError
	if errors.As(se, &ve) {
		if req, ok := ve.ErrorKind.(*kind.Required); ok {
			var out []string
			for _, field := range req.Missing {
				out = append(out, pointer(append(slices.Clone(path), field))+": "+keyword)
			}
			return out
		}
	}
	return []string{pointer(path) + ": " + keyword}
}

var escape = strings.NewReplacer("~", "~0", "/", "~1")

// pointer gives the JSON pointer of path, or "/" for the body itself.
func pointer(path []string) string {
	if len(path) == 0 {
		return "/"
	}
	var b strings.Builder
	for _, key := range path {
		b.WriteString("/" + escape.Replace(key))
	}
	return b.String()
}

// schemaErrors gives the outermost schema errors in err.
func schemaErrors(err error) []*openapi3.SchemaError {
	switch e := err.(type) {
	case nil:
		return nil
	case *openapi3.SchemaError:
		return []*openapi3.SchemaError{e}
	case openapi3.MultiError:
		var out []*openapi3.SchemaError
		for _, one := range e {
			out = append(out, schemaErrors(one)...)
		}
		return out
	}
	return schemaErrors(errors.Unwrap(err))
}
