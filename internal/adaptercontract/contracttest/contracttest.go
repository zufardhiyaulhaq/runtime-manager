// Package contracttest helps the tests that compare an adapter with its
// contract file (api/adapters).
package contracttest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// basePath is the path of the configured url. The paths of a contract are
// relative to it.
const basePath = "/rm"

// Server is the service of an adapter under test. It gives one answer to
// every call and records the calls, with basePath removed, so that
// adaptercontract.ValidateRequest can check them.
type Server struct {
	Status int
	Body   []byte

	Reqs   []*http.Request
	Bodies [][]byte
}

// Start runs the server until the test ends, and gives the url to configure.
func (s *Server) Start(t testing.TB) string {
	t.Helper()
	ts := httptest.NewServer(http.StripPrefix(basePath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" { // a call to the url itself
			r.URL.Path = "/"
		}
		b, _ := io.ReadAll(r.Body)
		s.Reqs, s.Bodies = append(s.Reqs, r), append(s.Bodies, b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.Status)
		_, _ = w.Write(s.Body)
	})))
	t.Cleanup(ts.Close)
	return ts.URL + basePath
}

// Examples gives the example bodies of one documented 200 answer. It fails the
// test when there is none.
func Examples(t testing.TB, name, method, path string) [][]byte {
	t.Helper()
	ex, err := adaptercontract.Examples(name, method, path, 200)
	if err != nil || len(ex) == 0 {
		t.Fatalf("%s %s: %d examples, err %v", method, path, len(ex), err)
	}
	return ex
}

// CheckEvent checks an event that runtime-manager sends against the contract
// "events". The contract must also name each field of its data: ValidateEvent
// lets a field pass that the contract does not name.
func CheckEvent(t testing.TB, e adapter.Event) {
	t.Helper()
	if err := adaptercontract.ValidateEvent(e); err != nil {
		t.Errorf("the event %s is not in the contract: %s", e.Type, adaptercontract.Clean(err))
		return
	}
	schema, err := adaptercontract.EventDataSchema(e.Type)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatal(err)
	}
	for k := range data {
		if schema.Properties[k] == nil {
			t.Errorf("the contract does not name the field %q of the event %s", k, e.Type)
		}
	}
}
