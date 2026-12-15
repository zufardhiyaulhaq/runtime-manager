package http_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	acchttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/http"
)

// basePath is the path of the configured url. The paths of the contract are
// relative to it.
const basePath = "/rm"

// contractServer gives one answer to every call and records the calls, with
// basePath removed.
type contractServer struct {
	status int
	body   []byte
	reqs   []*http.Request
	bodies [][]byte
}

func (s *contractServer) provider(t *testing.T, token string) *acchttp.Provider {
	t.Helper()
	ts := httptest.NewServer(http.StripPrefix(basePath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.reqs, s.bodies = append(s.reqs, r), append(s.bodies, b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = w.Write(s.body)
	})))
	t.Cleanup(ts.Close)
	p, err := acchttp.New(acchttp.Options{Name: "acc", URL: ts.URL + basePath, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func examples(t *testing.T) [][]byte {
	t.Helper()
	ex, err := adaptercontract.Examples("access", "POST", "/kubeconfig", 200)
	if err != nil || len(ex) == 0 {
		t.Fatalf("%d examples, err %v", len(ex), err)
	}
	return ex
}

// What the adapter sends is what api/adapters/access.yaml says.
func TestContractRequests(t *testing.T) {
	infos := map[string]adapter.ClusterInfo{
		"only the required fields": {Name: "c1", Endpoint: adapter.Endpoint{Server: "https://10.0.0.10:6443"}},
		"every field": {
			Name: "c1", Env: "prod", Provider: "cloud-a", Labels: map[string]string{"team": "payments"},
			Endpoint: adapter.Endpoint{Server: "https://10.0.0.10:6443", CAData: "Y2E=", ServerName: "api.c1.example.com",
				ProxyURL: "http://proxy.example.com:3128", ClientCertRef: "db://certs/c1", CARef: "db://cas/c1"},
			AccessConfig: json.RawMessage(`{"kubeconfig_ref":"db://kubeconfigs/c1"}`),
		},
		"an empty access config": {Name: "c1", Labels: map[string]string{}, AccessConfig: json.RawMessage(`{}`)},
	}
	for name, info := range infos {
		for _, token := range []string{"", "tok-1"} {
			s := &contractServer{status: 200, body: examples(t)[0]}
			if _, err := s.provider(t, token).AdminKubeconfig(t.Context(), info); err != nil {
				t.Fatal(err)
			}
			if len(s.reqs) != 1 {
				t.Fatalf("%s: %d requests, want 1", name, len(s.reqs))
			}
			if err := adaptercontract.ValidateRequest("access", s.reqs[0], s.bodies[0]); err != nil {
				t.Errorf("%s: the request is not in the contract: %s", name, adaptercontract.Clean(err))
			}
			documented(t, s.bodies[0])
			want := ""
			if token != "" {
				want = "Bearer " + token
			}
			if got := s.reqs[0].Header.Get("Authorization"); got != want {
				t.Errorf("%s: Authorization = %q, want %q", name, got, want)
			}
		}
	}
}

// documented checks that the contract names every field that the adapter sends.
// A field that it does not name passes ValidateRequest, because the objects
// allow more fields.
func documented(t *testing.T, body []byte) {
	t.Helper()
	doc, err := adaptercontract.Load("access")
	if err != nil {
		t.Fatal(err)
	}
	var sent any
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	var walk func(path string, v any, s *openapi3.Schema)
	walk = func(path string, v any, s *openapi3.Schema) {
		fields, ok := v.(map[string]any)
		if !ok || len(s.Properties) == 0 {
			return
		}
		for k, v := range fields {
			if s.Properties[k] == nil {
				t.Errorf("the contract does not name the field %s/%s", path, k)
				continue
			}
			walk(path+"/"+k, v, s.Properties[k].Value)
		}
	}
	walk("", sent, doc.Paths.Value("/kubeconfig").Post.RequestBody.Value.Content["application/json"].Schema.Value)
}

// The adapter accepts every answer that the contract shows.
func TestContractExamples(t *testing.T) {
	info := adapter.ClusterInfo{Name: "c1", Endpoint: adapter.Endpoint{Server: "https://10.0.0.10:6443"}}
	for _, body := range examples(t) {
		var want struct{ Kubeconfig string }
		if err := json.Unmarshal(body, &want); err != nil {
			t.Fatal(err)
		}
		got, err := (&contractServer{status: 200, body: body}).provider(t, "").AdminKubeconfig(t.Context(), info)
		if err != nil {
			t.Fatal(err)
		}
		if base64.StdEncoding.EncodeToString(got) != want.Kubeconfig {
			t.Error("the kubeconfig is not the one of the example")
		}
	}

	if ex, err := adaptercontract.Examples("access", "POST", "/kubeconfig", 404); err != nil || len(ex) != 0 {
		t.Errorf("the contract must have a 404 with no body: %d examples, %v", len(ex), err)
	}
	if _, err := (&contractServer{status: 404}).provider(t, "").AdminKubeconfig(t.Context(), info); !errors.Is(err, acchttp.ErrNoKubeconfig) {
		t.Errorf("a 404: err = %v, want ErrNoKubeconfig", err)
	}
}
