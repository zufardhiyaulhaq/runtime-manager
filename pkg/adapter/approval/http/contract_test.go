package http_test

import (
	"encoding/json"
	"maps"
	nethttp "net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	apispec "github.com/zufardhiyaulhaq/runtime-manager/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract/contracttest"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	apphttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/http"
)

func gate(t *testing.T, s *contracttest.Server, token string) *apphttp.Gate {
	t.Helper()
	return apphttp.New(apphttp.Options{Name: "board", URL: s.Start(t), Token: token})
}

// What the adapter sends is what api/adapters/approval.yaml says.
func TestContractRequests(t *testing.T) {
	keys := []string{"actor", "approval_ref", "callback_url", "cluster", "instance", "kind", "operation_id", "summary"}
	full := adapter.ApprovalRequest{OperationID: "op-1", Kind: "update", Cluster: "c1", Instance: "web", Actor: "alice", ApprovalRef: "CHG-1",
		Summary: "update web on cluster c1", CallbackURL: "https://rm.example.com/v1/operations/op-1:approval-callback"}
	reqs := []adapter.ApprovalRequest{full}
	// A change of a cluster has no instance, and a config with no
	// callback_base_url gives no callback_url.
	for _, kind := range approval.Kinds {
		reqs = append(reqs, adapter.ApprovalRequest{OperationID: "op-1", Kind: kind, Cluster: "c1", Actor: "alice", Summary: kind + " on cluster c1"})
	}
	for _, token := range []string{"", "tok-1"} {
		s := &contracttest.Server{Status: 200, Body: contracttest.Examples(t, "approval", "POST", "/")[0]}
		g := gate(t, s, token)
		for _, r := range reqs {
			if _, err := g.Request(t.Context(), r); err != nil {
				t.Fatal(err)
			}
		}
		s.Body = contracttest.Examples(t, "approval", "GET", "/{ref}")[0]
		if _, err := g.Status(t.Context(), "a/b c"); err != nil {
			t.Fatal(err)
		}

		if len(s.Reqs) != len(reqs)+1 {
			t.Fatalf("%d calls, want %d", len(s.Reqs), len(reqs)+1)
		}
		want := ""
		if token != "" {
			want = "Bearer " + token
		}
		for i, r := range s.Reqs {
			if err := adaptercontract.ValidateRequest("approval", r, s.Bodies[i]); err != nil {
				t.Errorf("%s %s is not in the contract: %s", r.Method, r.URL.EscapedPath(), adaptercontract.Clean(err))
			}
			if got := r.Header.Get("Authorization"); got != want {
				t.Errorf("%s %s: Authorization = %q, want %q", r.Method, r.URL.EscapedPath(), got, want)
			}
		}
		for i := range reqs {
			var body map[string]string
			if err := json.Unmarshal(s.Bodies[i], &body); err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(body)); !slices.Equal(got, keys) {
				t.Errorf("body keys = %v, want %v", got, keys)
			}
		}
		last := s.Reqs[len(reqs)]
		if last.Method != "GET" || last.URL.EscapedPath() != "/a%2Fb%20c" {
			t.Errorf("Status sent %s %s", last.Method, last.URL.EscapedPath())
		}
	}

	doc, err := adaptercontract.Load("approval")
	if err != nil {
		t.Fatal(err)
	}
	schema := doc.Paths.Value("/").Post.RequestBody.Value.Content["application/json"].Schema.Value
	if got := slices.Sorted(maps.Keys(schema.Properties)); !slices.Equal(got, keys) {
		t.Errorf("the contract names %v, want %v", got, keys)
	}
	if got := slices.Sorted(slices.Values(schema.Required)); !slices.Equal(got, keys) {
		t.Errorf("the contract requires %v, want all of %v", got, keys)
	}
	// anyOf the list of today and any string.
	if got := len(schema.Properties["kind"].Value.AnyOf[0].Value.Enum); got != len(approval.Kinds) {
		t.Errorf("the contract has %d kinds, want %d", got, len(approval.Kinds))
	}
}

// The adapter accepts every answer that the contract shows.
func TestContractExamples(t *testing.T) {
	for _, body := range contracttest.Examples(t, "approval", "POST", "/") {
		var want struct{ Ref string }
		if err := json.Unmarshal(body, &want); err != nil {
			t.Fatal(err)
		}
		got, err := gate(t, &contracttest.Server{Status: 200, Body: body}, "").Request(t.Context(), adapter.ApprovalRequest{OperationID: "op-1", Kind: "install"})
		if err != nil || got == "" || got != want.Ref {
			t.Errorf("Request = %q, %v; want the ref %q", got, err, want.Ref)
		}
	}
	seen := map[adapter.ApprovalState]bool{}
	for _, body := range contracttest.Examples(t, "approval", "GET", "/{ref}") {
		var want struct{ State, Message string }
		if err := json.Unmarshal(body, &want); err != nil {
			t.Fatal(err)
		}
		got, err := gate(t, &contracttest.Server{Status: 200, Body: body}, "").Status(t.Context(), "T-1")
		if err != nil || string(got.State) != want.State || got.Message != want.Message {
			t.Errorf("Status = %+v, %v; want %+v", got, err, want)
		}
		seen[got.State] = true
	}
	if len(seen) != 3 {
		t.Errorf("the examples show the states %v, want all 3", seen)
	}
}

// The contract accepts an answer exactly when the adapter accepts it.
func TestContractAnswers(t *testing.T) {
	header := nethttp.Header{"Content-Type": {"application/json"}}
	for _, c := range []struct {
		method, body string
		ok           bool
	}{
		{"POST", `{"ref":"T-1"}`, true},
		{"POST", `{"ref":"T-1","url":"https://approvals.example.com/T-1"}`, true},
		{"POST", `{"ref":""}`, false},
		{"POST", `{"ref":null}`, false},
		{"POST", `{"ref":7}`, false},
		{"POST", `{}`, false},
		{"POST", `null`, false},
		{"GET", `{"state":"pending"}`, true},
		{"GET", `{"state":"approved","message":null}`, true},
		{"GET", `{"state":"rejected","message":""}`, true},
		{"GET", `{"state":"approved","message":"ok","by":{"name":"bob"}}`, true},
		{"GET", `{"state":"approved","message":7}`, false},
		{"GET", `{"state":"Approved"}`, false},
		{"GET", `{"state":"denied"}`, false},
		{"GET", `{"state":""}`, false},
		{"GET", `{"state":null}`, false},
		{"GET", `{"message":"ok"}`, false},
	} {
		g := gate(t, &contracttest.Server{Status: 200, Body: []byte(c.body)}, "")
		path, err := "/", error(nil)
		if c.method == "POST" {
			_, err = g.Request(t.Context(), adapter.ApprovalRequest{OperationID: "op-1", Kind: "install"})
		} else {
			path = "/T-1"
			_, err = g.Status(t.Context(), "T-1")
		}
		if (err == nil) != c.ok {
			t.Errorf("%s %s: the adapter gives err %v, want accepted = %v", c.method, c.body, err, c.ok)
		}
		err = adaptercontract.ValidateResponse("approval", httptest.NewRequest(c.method, path, nil), 200, header, []byte(c.body))
		if (err == nil) != c.ok {
			t.Errorf("%s %s: the contract gives %q, want accepted = %v", c.method, c.body, adaptercontract.Clean(err), c.ok)
		}
	}
}

// The callback that the contract shows is one that the gate takes.
func TestCallbackExample(t *testing.T) {
	doc, err := adaptercontract.Load("approval")
	if err != nil {
		t.Fatal(err)
	}
	callback := doc.Components.Schemas["Callback"]
	if callback == nil || callback.Value.Example == nil {
		t.Fatal("the contract has no schema Callback with an example")
	}
	body, err := json.Marshal(callback.Value.Example)
	if err != nil {
		t.Fatal(err)
	}
	var want struct{ Ref, State, Message string }
	if err := json.Unmarshal(body, &want); err != nil {
		t.Fatal(err)
	}
	secret, now := []byte("callback-secret"), time.Now()
	ts, sig := apphttp.Sign(secret, now, body)
	h := nethttp.Header{}
	h.Set(apphttp.TimestampHeader, ts)
	h.Set(apphttp.SignatureHeader, sig)
	g := apphttp.New(apphttp.Options{Name: "board", URL: "https://approvals.example.com", Secret: secret})
	ref, d, err := g.VerifyCallback(h, body, now)
	if err != nil || ref == "" || ref != want.Ref || string(d.State) != want.State || d.Message != want.Message {
		t.Errorf("VerifyCallback = %q, %+v, %v; want %+v", ref, d, err, want)
	}
	for _, name := range []string{apphttp.TimestampHeader, apphttp.SignatureHeader} {
		if !strings.Contains(doc.Info.Description, name) {
			t.Errorf("the description does not name the header %s", name)
		}
	}
}

// Both files that describe the callback accept it exactly when the gate does.
func TestCallbackBodies(t *testing.T) {
	gateDoc, err := adaptercontract.Load("approval")
	if err != nil {
		t.Fatal(err)
	}
	apiDoc, err := openapi3.NewLoader().LoadFromData(apispec.OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	schemas := map[string]*openapi3.Schema{
		"api/adapters/approval.yaml": gateDoc.Components.Schemas["Callback"].Value,
		"api/openapi.yaml":           apiDoc.Paths.Value("/v1/operations/{id}:approval-callback").Post.RequestBody.Value.Content["application/json"].Schema.Value,
	}
	secret, now := []byte("callback-secret"), time.Now()
	g := apphttp.New(apphttp.Options{Name: "board", URL: "https://approvals.example.com", Secret: secret})
	for body, ok := range map[string]bool{
		`{"ref":"T-1","state":"approved"}`:                         true,
		`{"ref":"T-1","state":"rejected","message":""}`:            true,
		`{"ref":"T-1","state":"approved","message":null}`:          true,
		`{"ref":"T-1","state":"pending","message":"x","by":"bob"}`: true,
		`{"ref":"T-1","state":"approved","message":7}`:             false,
		`{"ref":"T-1","state":"denied"}`:                           false,
		`{"ref":null,"state":"approved"}`:                          false,
		`{"state":"approved"}`:                                     false,
		`{"ref":"T-1"}`:                                            false,
	} {
		ts, sig := apphttp.Sign(secret, now, []byte(body))
		h := nethttp.Header{}
		h.Set(apphttp.TimestampHeader, ts)
		h.Set(apphttp.SignatureHeader, sig)
		if _, _, err := g.VerifyCallback(h, []byte(body), now); (err == nil) != ok {
			t.Errorf("%s: the gate gives err %v, want accepted = %v", body, err, ok)
		}
		var v any
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		for name, schema := range schemas {
			if err := schema.VisitJSON(v, openapi3.EnableJSONSchema2020()); (err == nil) != ok {
				t.Errorf("%s: %s accepts it = %v, want %v", body, name, err == nil, ok)
			}
		}
	}
}
