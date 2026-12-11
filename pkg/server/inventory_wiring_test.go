package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// invServer serves the http inventory protocol for one cluster, c1.
type invServer struct {
	mu   sync.Mutex
	team string
	auth []string
}

func (s *invServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	c := map[string]any{"name": "c1", "env": "prod", "provider": "cloud-a", "labels": map[string]string{"team": s.team},
		"endpoint": map[string]any{"server": "https://10.0.0.10:6443", "server_name": "api.c1.example.com"}}
	switch r.URL.Path {
	case "/clusters":
		_ = json.NewEncoder(w).Encode(map[string]any{"clusters": []any{c}})
	case "/clusters/c1":
		_ = json.NewEncoder(w).Encode(c)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *invServer) setTeam(team string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.team = team
}

func TestServerWiresInventories(t *testing.T) {
	argo := argocdfake.New("argo-token")
	defer argo.Close()
	inv := &invServer{team: "x"}
	invSrv := httptest.NewServer(inv)
	defer invSrv.Close()
	t.Setenv("TEST_INV_TOKEN", "inv-token")
	r := startWith(t, "inventories:\n  - {name: inv1, type: http, url: "+invSrv.URL+", token_env: TEST_INV_TOKEN, interval: 100ms}\n",
		server.WithAuthStrategy(testStrategy{"test-strategy"}))
	read := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		resp := r.call(t, method, path, body)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d %s", method, path, resp.StatusCode, b)
		}
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return m
	}
	read("POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": argo.URL()}, 201)
	read("PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": "argo-token"}, 204)
	c := read("POST", "/v1/clusters", map[string]any{"name": "c1", "inventory": "inv1", "argocd_instance": "a1",
		"auth": map[string]any{"strategy": "test-strategy"}}, 201)
	ep, _ := c["argocd_endpoint"].(map[string]any)
	if c["inventory"] != "inv1" || c["provider"] != "cloud-a" || ep["server_name"] != "api.c1.example.com" {
		t.Fatalf("cluster = %v", c)
	}

	// The leader re-reads the inventory on its interval.
	inv.setTeam("y")
	deadline := time.Now().Add(10 * time.Second)
	for {
		labels, _ := read("GET", "/v1/clusters/c1", nil, 200)["labels"].(map[string]any)
		if labels["team"] == "y" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("labels = %v, want team y from the re-read", labels)
		}
		time.Sleep(50 * time.Millisecond)
	}
	items, _ := read("GET", "/v1/inventories", nil, 200)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("inventories = %v", items)
	}
	it := items[0].(map[string]any)
	if it["name"] != "inv1" || it["type"] != "http" || it["last_success_at"] == nil || it["error"] != "" {
		t.Errorf("inventory = %v", it)
	}
	inv.mu.Lock()
	defer inv.mu.Unlock()
	for _, a := range inv.auth {
		if a != "Bearer inv-token" {
			t.Errorf("Authorization = %q", a)
		}
	}
	if strings.Contains(strings.Join(inv.auth, ""), "admin-token") {
		t.Error("the API token went to the inventory")
	}
}
