package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// At the stop of a replica, a login change is in ArgoCD already and waits for the
// cluster row, which a create of the reconciler holds. The reconciler stops first
// and gives the row back, so the call ends and the row has the new login.
func TestShutdownLetsARunningCallEnd(t *testing.T) {
	argo := argocdfake.New("argo-token")
	defer argo.Close()
	r := start(t)
	step := func(method, path string, body any, want int) (etag string) {
		t.Helper()
		resp := r.call(t, method, path, body)
		defer resp.Body.Close()
		if b, _ := io.ReadAll(resp.Body); resp.StatusCode != want {
			t.Fatalf("%s %s = %d %s", method, path, resp.StatusCode, b)
		}
		return resp.Header.Get("ETag")
	}
	step("POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": argo.URL()}, 201)
	step("PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": "argo-token"}, 204)
	step("POST", "/v1/clusters", map[string]any{"name": "c1", "argocd_instance": "a1", "argocd_endpoint": map[string]any{"server": "https://10.0.0.10:6443"},
		"auth": map[string]any{"strategy": "provided-token", "material": map[string]any{"token": "t-1"}}}, 201)
	step("POST", "/v1/addons", map[string]any{"name": "a", "target_namespace": "a"}, 201)
	step("POST", "/v1/addons/a/versions", map[string]any{"version": "1.0.0", "status": "default",
		"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "a", "target_revision": "1.0.0"}}, 201)
	argo.Hang("POST", "c1-a")
	step("PUT", "/v1/clusters/c1/instances/a", map[string]any{"addon": "a"}, 201)
	waitUntil(t, "the create hangs", func() bool { return argo.Hung() > 0 })

	etag := step("GET", "/v1/clusters/c1", nil, 200)
	got := make(chan string, 1)
	go func() {
		b, _ := json.Marshal(map[string]any{"material": map[string]any{"token": "t-2"}})
		req, _ := http.NewRequest("PUT", r.url+"/v1/clusters/c1/argocd-auth", strings.NewReader(string(b)))
		req.Header.Set("Authorization", "Bearer admin-token")
		req.Header.Set("If-Match", etag)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			got <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ = io.ReadAll(resp.Body)
		got <- strconv.Itoa(resp.StatusCode) + " " + string(b)
	}()
	waitUntil(t, "ArgoCD has the new login", func() bool { return argo.ClustersNamed("c1")[0].Config.BearerToken == "t-2" })
	r.cancel()
	select {
	case s := <-got:
		if !strings.HasPrefix(s, "200 ") {
			t.Errorf("the call ended with %s", s)
		}
	case <-time.After(10 * time.Second):
		t.Error("the call still waits 10 s after the stop")
	}
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

// Kubernetes kills the pod after its grace period, so that must be longer than
// the time that a running call gets, and that longer than a wait for the row.
func TestShutdownTimes(t *testing.T) {
	if server.ShutdownDrain < clusterlogin.RowTimeout+10*time.Second {
		t.Errorf("a running call has %s at the stop, and it can wait %s for the cluster row", server.ShutdownDrain, clusterlogin.RowTimeout)
	}
	b, err := os.ReadFile("../../charts/runtime-manager/templates/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^      terminationGracePeriodSeconds: (\d+)$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("the chart sets no terminationGracePeriodSeconds")
	}
	sec, _ := strconv.Atoi(string(m[1]))
	if grace := time.Duration(sec) * time.Second; grace < server.ShutdownDrain+10*time.Second {
		t.Errorf("the pod has %s to stop, and running calls alone can take %s", grace, server.ShutdownDrain)
	}
}
