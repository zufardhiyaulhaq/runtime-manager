package http_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
	invhttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/inventory/http"
)

type wireEndpoint struct {
	Server     string `json:"server"`
	CAData     string `json:"ca_data,omitempty"`
	ServerName string `json:"server_name,omitempty"`
	ProxyURL   string `json:"proxy_url,omitempty"`
}

type wireCluster struct {
	Name          string            `json:"name"`
	Labels        map[string]string `json:"labels"`
	Endpoint      wireEndpoint      `json:"endpoint"`
	HasKubeconfig bool              `json:"has_kubeconfig,omitempty"`
}

func wire(c adapter.InventoryCluster) wireCluster {
	return wireCluster{c.Name, c.Labels, wireEndpoint{Server: c.Endpoint.Server, CAData: c.Endpoint.CAData,
		ServerName: c.Endpoint.ServerName, ProxyURL: c.Endpoint.ProxyURL}, c.HasKubeconfig}
}

// server implements the inventory protocol for the tests.
type server struct {
	mu          sync.Mutex
	token       string
	clusters    []adapter.InventoryCluster
	kubeconfigs map[string][]byte
	auth        []string
	paths       []string
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	s.paths = append(s.paths, r.Method+" "+r.URL.EscapedPath())
	s.mu.Unlock()
	if s.token != "" && r.Header.Get("Authorization") != "Bearer "+s.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == "/clusters" {
		out := []wireCluster{}
		for _, c := range s.clusters {
			out = append(out, wire(c))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"clusters": out})
		return
	}
	if n, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/clusters/"), "/kubeconfig"); ok {
		if kc, ok := s.kubeconfigs[n]; ok {
			_ = json.NewEncoder(w).Encode(map[string][]byte{"kubeconfig": kc})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if n, ok := strings.CutPrefix(r.URL.Path, "/clusters/"); ok {
		for _, c := range s.clusters {
			if c.Name == n {
				_ = json.NewEncoder(w).Encode(wire(c))
				return
			}
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

func newInv(t *testing.T, s *server, token string) *invhttp.Inventory {
	t.Helper()
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	inv, err := invhttp.New(invhttp.Options{Name: "inv", URL: ts.URL + "/", Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func TestHTTPInventoryConformance(t *testing.T) {
	conformance.ClusterInventory(t, func(t *testing.T, seed []adapter.InventoryCluster) adapter.ClusterInventory {
		return newInv(t, &server{clusters: seed}, "")
	})
}

func TestHTTPInventoryKubeconfigConformance(t *testing.T) {
	conformance.KubeconfigSource(t, func(t *testing.T, kubeconfigs map[string][]byte) adapter.KubeconfigSource {
		return newInv(t, &server{kubeconfigs: kubeconfigs}, "")
	})
}

// The call of a kubeconfig has the token and the escaped name. An error names the
// path, and never holds the name, the token or the body.
func TestHTTPInventoryKubeconfig(t *testing.T) {
	s := &server{token: "tok-1", kubeconfigs: map[string][]byte{"a/b": []byte("kc")}}
	kc, err := newInv(t, s, "tok-1").Kubeconfig(t.Context(), "a/b")
	if err != nil || string(kc) != "kc" || s.paths[0] != "GET /clusters/a%2Fb/kubeconfig" || s.auth[0] != "Bearer tok-1" {
		t.Errorf("kubeconfig = %q, %v; paths = %v", kc, err, s.paths)
	}
	for name, c := range map[string]struct {
		status   int
		body     string
		want     string
		notFound bool
	}{
		"none":           {404, "CANARY", "404", true},
		"empty":          {200, `{"kubeconfig":""}`, "no kubeconfig", true},
		"no field":       {200, `{"CANARY":"CANARY"}`, "no kubeconfig", true},
		"not base64":     {200, `{"kubeconfig":"CANARY: x"}`, "not base64", false},
		"not JSON":       {200, "CANARY", "JSON", false},
		"a server error": {500, "CANARY", "500", false},
	} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		inv, err := invhttp.New(invhttp.Options{Name: "inv", URL: ts.URL, Token: "SECRET"})
		if err != nil {
			t.Fatal(err)
		}
		kc, err := inv.Kubeconfig(t.Context(), "c1")
		ts.Close()
		if err == nil || len(kc) != 0 || errors.Is(err, adapter.ErrNotFound) != c.notFound {
			t.Errorf("%s: kubeconfig = %q, err = %v, want not found = %v", name, kc, err, c.notFound)
			continue
		}
		if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "/clusters/<name>/kubeconfig") ||
			strings.Contains(err.Error(), "CANARY") || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: err = %v, want %q in it", name, err, c.want)
		}
	}
}

func TestHTTPInventorySendsToken(t *testing.T) {
	s := &server{token: "tok-1", clusters: []adapter.InventoryCluster{{Name: "a", Endpoint: adapter.Endpoint{Server: "https://x"}}}}
	inv := newInv(t, s, "tok-1")
	if _, err := inv.Get(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := inv.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, a := range s.auth {
		if a != "Bearer tok-1" {
			t.Errorf("Authorization = %q", a)
		}
	}
	// With no token configured, no header is sent.
	s2 := &server{}
	if _, err := newInv(t, s2, "").List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s2.auth[0] != "" {
		t.Errorf("Authorization without a token = %q", s2.auth[0])
	}
	// A wrong token is an error that names the status but not the token.
	_, err := newInv(t, s, "bad-token").List(t.Context())
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "bad-token") {
		t.Errorf("err = %v", err)
	}
}

func TestHTTPInventoryBadJSONIsError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>not json")) }))
	t.Cleanup(ts.Close)
	inv, err := invhttp.New(invhttp.Options{Name: "inv", URL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inv.Get(t.Context(), "a"); err == nil {
		t.Error("Get accepted bad JSON")
	}
	if _, err := inv.List(t.Context()); err == nil {
		t.Error("List accepted bad JSON")
	}
}

func TestHTTPInventoryErrorHasNoBody(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("secret-body-text"))
	}))
	t.Cleanup(ts.Close)
	inv, err := invhttp.New(invhttp.Options{Name: "inv", URL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []func() error{
		func() error { _, e := inv.Get(t.Context(), "a"); return e },
		func() error { _, e := inv.List(t.Context()); return e },
	} {
		err := call()
		if err == nil || !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "GET") ||
			!strings.Contains(err.Error(), "inv") || strings.Contains(err.Error(), "secret-body-text") {
			t.Errorf("err = %v", err)
		}
	}
}

func TestHTTPInventoryDoesNotFollowRedirects(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect followed") }))
	t.Cleanup(other.Close)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) }))
	t.Cleanup(ts.Close)
	inv, _ := invhttp.New(invhttp.Options{Name: "inv", URL: ts.URL, Token: "t"})
	if _, err := inv.List(t.Context()); err == nil {
		t.Error("a redirect was not an error")
	}
}

func TestHTTPInventoryNameInPathIsEscaped(t *testing.T) {
	s := &server{}
	inv := newInv(t, s, "")
	_, _ = inv.Get(t.Context(), "a/../b?x")
	if len(s.paths) != 1 || s.paths[0] != "GET /clusters/a%2F..%2Fb%3Fx" {
		t.Errorf("paths = %v", s.paths)
	}
}

func TestHTTPInventoryNew(t *testing.T) {
	for name, o := range map[string]invhttp.Options{
		"no name":   {URL: "https://x"},
		"ftp":       {Name: "i", URL: "ftp://x"},
		"no host":   {Name: "i", URL: "https://"},
		"no url":    {Name: "i"},
		"not a url": {Name: "i", URL: "::"},
	} {
		if _, err := invhttp.New(o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	inv, err := invhttp.New(invhttp.Options{Name: "i", URL: "https://x.example.com/api/"})
	if err != nil || inv.Name() != "i" {
		t.Errorf("inv = %v, err = %v", inv, err)
	}
}

// The endpoint on the wire has the fields of adapter.Endpoint an inventory
// may give: server, ca_data, server_name and proxy_url. Refs and any other
// field (an "insecure" flag too) are not read.
func TestHTTPInventoryEndpointFields(t *testing.T) {
	const body = `{"name": "a", "endpoint": {"server": "https://198.51.100.10:6443", "ca_data": "Y2E=",
		"server_name": "api.example.com", "proxy_url": "http://proxy.example.com:3128", "insecure": true,
		"ca_ref": "db://x", "client_cert_ref": "db://y"}}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/clusters" {
			_, _ = w.Write([]byte(`{"clusters": [` + body + `]}`))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	inv, err := invhttp.New(invhttp.Options{Name: "inv", URL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	want := adapter.Endpoint{Server: "https://198.51.100.10:6443", CAData: "Y2E=", ServerName: "api.example.com", ProxyURL: "http://proxy.example.com:3128"}
	got, err := inv.Get(t.Context(), "a")
	if err != nil || got.Endpoint != want {
		t.Errorf("Get endpoint = %+v, %v; want %+v", got.Endpoint, err, want)
	}
	list, err := inv.List(t.Context())
	if err != nil || len(list) != 1 || list[0].Endpoint != want {
		t.Errorf("List = %+v, %v", list, err)
	}
}

func TestHTTPInventoryErrorHasNoQuery(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	t.Cleanup(ts.Close)
	inv, err := invhttp.New(invhttp.Options{Name: "inv", URL: ts.URL + "/v1?token=SECRET"})
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []func() error{
		func() error { _, e := inv.Get(t.Context(), "a"); return e },
		func() error { _, e := inv.List(t.Context()); return e },
	} {
		err := call()
		if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), ts.URL+"/v1/clusters") {
			t.Errorf("err = %v, want scheme://host/path and no query", err)
		}
	}
}

// A 200 answer without a "clusters" key (for example a wrong URL that
// answers {}) is an error, not an empty list: an empty list would flag every
// cluster missing.
func TestHTTPInventoryListWithoutClustersKeyIsError(t *testing.T) {
	for _, body := range []string{`{}`, `{"items": []}`, `{"clusters": null}`} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
		inv, err := invhttp.New(invhttp.Options{Name: "inv", URL: ts.URL})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := inv.List(t.Context()); err == nil || !strings.Contains(err.Error(), "clusters") {
			t.Errorf("%s: List = %v, %v; want an error", body, got, err)
		}
		ts.Close()
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"clusters": []}`)) }))
	t.Cleanup(ts.Close)
	inv, _ := invhttp.New(invhttp.Options{Name: "inv", URL: ts.URL})
	if got, err := inv.List(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("an empty list: %v, %v; want no error", got, err)
	}
}
