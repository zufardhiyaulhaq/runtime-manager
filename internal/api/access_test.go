package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	acchttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/http"
)

// A cluster that names an http access provider gets its bootstrap kubeconfig
// from the provider's server. The request's own kubeconfig is not sent to
// the server, and nothing of either kubeconfig is stored.
func TestOnboardWithHTTPAccessProvider(t *testing.T) {
	const fromServer = "SENTINEL-HTTP-KUBECONFIG"
	var mu sync.Mutex
	var bodies []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"kubeconfig": base64.StdEncoding.EncodeToString([]byte(fromServer))})
	}))
	t.Cleanup(ts.Close)

	h := newHarness(t)
	p, err := acchttp.New(acchttp.Options{Name: "kms", URL: ts.URL, Token: "acc-token"})
	if err != nil {
		t.Fatal(err)
	}
	h.access["kms"] = p
	h.seedArgoCD("a1")

	b := onboardBody("c1", "a1")
	b["access"] = map[string]any{"provider": "kms", "kubeconfig": "U0VOVElORUwtS1VCRUNPTkZJRw=="} // "SENTINEL-KUBECONFIG"
	b["labels"] = map[string]string{"env": "prod", "team": "x"}
	if r := h.do("POST", "/v1/clusters", b); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/clusters/c1", nil); r.json(t)["state"] != "READY" {
		t.Fatalf("cluster = %s", r.Body)
	}
	if len(bodies) == 0 {
		t.Fatal("the access provider was not asked")
	}
	for _, got := range bodies {
		if !strings.HasPrefix(got, "POST /kubeconfig Bearer acc-token {") || !strings.Contains(got, `"name":"c1"`) {
			t.Errorf("request = %s", got)
		}
		for _, bad := range []string{"SENTINEL-KUBECONFIG", "U0VOVElORUwtS1VCRUNPTkZJRw", "bootstrap"} {
			if strings.Contains(got, bad) {
				t.Errorf("the request to the server holds %q: %s", bad, got)
			}
		}
	}

	// The login stores its own service account token (as always) but no
	// table or log holds a kubeconfig, and the audit log holds no value.
	rows, err := h.store.Pool().Query(context.Background(), `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema()`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	for _, tbl := range tables {
		dump := h.tableText(t, tbl)
		for _, bad := range []string{fromServer, base64.StdEncoding.EncodeToString([]byte(fromServer)), "SENTINEL-KUBECONFIG", "U0VOVElORUwtS1VCRUNPTkZJRw", "acc-token"} {
			if strings.Contains(dump, bad) {
				t.Errorf("table %s holds %q", tbl, bad)
			}
		}
	}
	if logs := h.logs.String(); strings.Contains(logs, fromServer) || strings.Contains(logs, "acc-token") {
		t.Errorf("logs hold a secret: %s", logs)
	}
}

// A provider with no kubeconfig for the cluster fails the onboarding with 422
// and the cluster does not become READY.
func TestOnboardAccessProviderWithoutKubeconfigIs422(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	t.Cleanup(ts.Close)
	h := newHarness(t)
	p, _ := acchttp.New(acchttp.Options{Name: "kms", URL: ts.URL})
	h.access["kms"] = p
	h.seedArgoCD("a1")
	b := onboardBody("c1", "a1")
	b["access"] = map[string]any{"provider": "kms"}
	r := h.do("POST", "/v1/clusters", b)
	if r.Code != 422 || !strings.Contains(r.Body.String(), "no kubeconfig") {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/clusters/c1", nil); r.Code == 200 && r.json(t)["state"] == "READY" {
		t.Errorf("the cluster is READY: %s", r.Body)
	}
}

func TestOnboardUnknownAccessProviderIs422(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	b := onboardBody("c1", "a1")
	b["access"] = map[string]any{"provider": "nope"}
	if r := h.do("POST", "/v1/clusters", b); r.Code != 422 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
}
