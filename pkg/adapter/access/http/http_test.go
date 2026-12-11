package http_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	acchttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/http"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

type request struct {
	method, path, auth, contentType string
	body                            []byte
}

// server implements the access protocol for the tests.
type server struct {
	mu          sync.Mutex
	token       string
	kubeconfigs map[string][]byte
	reqs        []request
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.reqs = append(s.reqs, request{r.Method, r.URL.EscapedPath(), r.Header.Get("Authorization"), r.Header.Get("Content-Type"), body})
	s.mu.Unlock()
	if s.token != "" && r.Header.Get("Authorization") != "Bearer "+s.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/kubeconfig" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var in struct {
		Cluster struct {
			Name string `json:"name"`
		} `json:"cluster"`
	}
	if json.Unmarshal(body, &in) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	kc, ok := s.kubeconfigs[in.Cluster.Name]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"kubeconfig": base64.StdEncoding.EncodeToString(kc)})
}

func newProvider(t *testing.T, s *server, token string) *acchttp.Provider {
	t.Helper()
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	p, err := acchttp.New(acchttp.Options{Name: "kms", URL: ts.URL + "/", Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAccessHTTPConformance(t *testing.T) {
	conformance.ClusterAccessProvider(t, func(t *testing.T, kubeconfigs map[string][]byte) adapter.ClusterAccessProvider {
		return newProvider(t, &server{kubeconfigs: kubeconfigs}, "")
	})
}

func TestAccessHTTPBodyHasNoSecrets(t *testing.T) {
	s := &server{token: "tok-1", kubeconfigs: map[string][]byte{"c1": []byte("kc")}}
	p := newProvider(t, s, "tok-1")
	info := adapter.ClusterInfo{
		Name: "c1", Env: "prod", Provider: "cloud-a", Labels: map[string]string{"team": "x"},
		Endpoint:            adapter.Endpoint{Server: "https://10.0.0.1:6443", CAData: "Y2E="},
		AuthConfig:          json.RawMessage(`{"secret_ref":"AUTH-SENTINEL"}`),
		AccessConfig:        json.RawMessage(`{"vault_path":"k/c1"}`),
		BootstrapKubeconfig: []byte("BOOTSTRAP-SENTINEL"),
	}
	got, err := p.AdminKubeconfig(t.Context(), info)
	if err != nil || string(got) != "kc" {
		t.Fatalf("got %q, %v", got, err)
	}
	r := s.reqs[0]
	if r.method != "POST" || r.path != "/kubeconfig" || r.auth != "Bearer tok-1" || r.contentType != "application/json" {
		t.Errorf("request = %+v", r)
	}
	b := string(r.body)
	for _, bad := range []string{"BOOTSTRAP-SENTINEL", "Qk9PVFNUUkFQ", "AUTH-SENTINEL", "auth_config", "bootstrap", "tok-1"} {
		if strings.Contains(b, bad) {
			t.Errorf("body holds %q: %s", bad, b)
		}
	}
	var in struct {
		Cluster struct {
			Name         string            `json:"name"`
			Env          string            `json:"env"`
			Provider     string            `json:"provider"`
			Labels       map[string]string `json:"labels"`
			Endpoint     adapter.Endpoint  `json:"endpoint"`
			AccessConfig json.RawMessage   `json:"access_config"`
		} `json:"cluster"`
	}
	dec := json.NewDecoder(strings.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		t.Fatalf("body = %s, err = %v", b, err)
	}
	c := in.Cluster
	if c.Name != "c1" || c.Env != "prod" || c.Provider != "cloud-a" || c.Labels["team"] != "x" ||
		c.Endpoint.Server != "https://10.0.0.1:6443" || c.Endpoint.CAData != "Y2E=" || string(c.AccessConfig) != `{"vault_path":"k/c1"}` {
		t.Errorf("cluster = %+v", c)
	}
	// With no token configured, no header is sent.
	s2 := &server{kubeconfigs: map[string][]byte{"c1": []byte("kc")}}
	if _, err := newProvider(t, s2, "").AdminKubeconfig(t.Context(), info); err != nil || s2.reqs[0].auth != "" {
		t.Errorf("auth without token = %q, %v", s2.reqs[0].auth, err)
	}
}

func TestAccessHTTPNotFound(t *testing.T) {
	p := newProvider(t, &server{}, "")
	got, err := p.AdminKubeconfig(t.Context(), adapter.ClusterInfo{Name: "nope"})
	if !errors.Is(err, acchttp.ErrNoKubeconfig) || len(got) != 0 {
		t.Errorf("got %q, err = %v", got, err)
	}
}

func TestAccessHTTPWrongTokenNamesStatusNotToken(t *testing.T) {
	_, err := newProvider(t, &server{token: "tok-1"}, "bad-token").AdminKubeconfig(t.Context(), adapter.ClusterInfo{Name: "c1"})
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "bad-token") {
		t.Errorf("err = %v", err)
	}
}

func answer(t *testing.T, body string) *acchttp.Provider {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
	t.Cleanup(ts.Close)
	p, err := acchttp.New(acchttp.Options{Name: "kms", URL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAccessHTTPBadBase64IsError(t *testing.T) {
	for name, body := range map[string]string{
		"bad base64": `{"kubeconfig": "!!SECRET-TEXT!!"}`,
		"not json":   `<html>SECRET-TEXT`,
		"empty":      `{"kubeconfig": ""}`,
		"missing":    `{}`,
	} {
		got, err := answer(t, body).AdminKubeconfig(t.Context(), adapter.ClusterInfo{Name: "c1"})
		if err == nil || len(got) != 0 {
			t.Errorf("%s: got %q, err = %v", name, got, err)
		} else if strings.Contains(err.Error(), "SECRET-TEXT") {
			t.Errorf("%s: error holds the answer: %v", name, err)
		}
	}
}

func TestAccessHTTPErrorHasNoBody(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("secret-body-text"))
	}))
	t.Cleanup(ts.Close)
	p, _ := acchttp.New(acchttp.Options{Name: "kms", URL: ts.URL})
	_, err := p.AdminKubeconfig(t.Context(), adapter.ClusterInfo{Name: "c1"})
	if err == nil || !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "POST") ||
		!strings.Contains(err.Error(), "kms") || strings.Contains(err.Error(), "secret-body-text") {
		t.Errorf("err = %v", err)
	}
}

func TestAccessHTTPDoesNotFollowRedirects(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect followed") }))
	t.Cleanup(other.Close)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(ts.Close)
	p, _ := acchttp.New(acchttp.Options{Name: "kms", URL: ts.URL, Token: "t"})
	if _, err := p.AdminKubeconfig(t.Context(), adapter.ClusterInfo{Name: "c1"}); err == nil {
		t.Error("a redirect was not an error")
	}
}

func TestAccessHTTPNew(t *testing.T) {
	for name, o := range map[string]acchttp.Options{
		"no name":   {URL: "https://x"},
		"ftp":       {Name: "i", URL: "ftp://x"},
		"no host":   {Name: "i", URL: "https://"},
		"no url":    {Name: "i"},
		"not a url": {Name: "i", URL: "::"},
	} {
		if _, err := acchttp.New(o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	p, err := acchttp.New(acchttp.Options{Name: "i", URL: "https://x.example.com/api/"})
	if err != nil || p.Name() != "i" {
		t.Errorf("p = %v, err = %v", p, err)
	}
}

func TestAccessHTTPErrorHasNoQuery(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	t.Cleanup(ts.Close)
	p, err := acchttp.New(acchttp.Options{Name: "kms", URL: ts.URL + "/v1?token=SECRET"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.AdminKubeconfig(t.Context(), adapter.ClusterInfo{Name: "c1"})
	if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), ts.URL+"/v1/kubeconfig") {
		t.Errorf("err = %v, want scheme://host/path and no query", err)
	}
}
