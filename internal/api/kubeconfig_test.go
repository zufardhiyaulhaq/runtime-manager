package api_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/satoken"
)

// tokenFileKubeconfig logs in to target with the token in a file of this
// process. hits counts the requests that target gets.
func tokenFileKubeconfig(t *testing.T) (kubeconfig []byte, file string, hits *atomic.Int32) {
	t.Helper()
	hits = &atomic.Int32{}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(target.Close)
	file = filepath.Join(t.TempDir(), "pod-token")
	if err := os.WriteFile(file, []byte("POD-TOKEN"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []byte(`apiVersion: v1
kind: Config
current-context: c
contexts: [{name: c, context: {cluster: c, user: u}}]
clusters: [{name: c, cluster: {server: "` + target.URL + `"}}]
users: [{name: u, user: {tokenFile: "` + file + `"}}]
`), file, hits
}

const tokenFileRefused = "user.tokenFile is not allowed"

// A kubeconfig that names a file of the runtime-manager pod is refused, from
// each place a kubeconfig can come from, and nothing is sent to its server.
func TestUnsafeKubeconfigIs422(t *testing.T) {
	kc, file, hits := tokenFileKubeconfig(t)
	b64 := base64.StdEncoding.EncodeToString(kc)
	for name, access := range map[string]map[string]any{
		"request":        {"kubeconfig": b64},
		"credential ref": {"kubeconfig_ref": "db://kubeconfigs/c1"},
		"inventory":      {},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			fromInventory := name == "inventory"
			h.inv.kubeconfigs = map[string]string{"c1": string(kc), "c2": string(kc)}
			h.inv.set(adapter.InventoryCluster{Name: "c1", Endpoint: adapter.Endpoint{Server: "https://10.0.0.10:6443"}})
			h.inv.set(adapter.InventoryCluster{Name: "c2", Endpoint: adapter.Endpoint{Server: "https://10.0.0.12:6443"}})
			h.seedArgoCD("a1")
			if err := h.creds.Put(t.Context(), "db://kubeconfigs/c1", []byte("kubeconfig of the fake")); err != nil {
				t.Fatal(err)
			}
			refused := func(what string, r resp) {
				t.Helper()
				if r.Code != 422 || !strings.Contains(r.Body.String(), tokenFileRefused) || strings.Contains(r.Body.String(), file) {
					t.Errorf("%s: %d %s", what, r.Code, r.Body)
				}
			}
			onReal := func() {
				h.rdeps.Login.Strategies["serviceaccount-token"] = satoken.New(satoken.Options{TokenWait: time.Second})
				if err := h.creds.Put(t.Context(), "db://kubeconfigs/c1", kc); err != nil {
					t.Fatal(err)
				}
			}
			body := onboardBody("c1", "a1")
			if fromInventory {
				body = inventoryBody("c1", "a1", "inv1")
			}
			body["access"] = access

			// A cluster that is READY from before this check.
			cur := h.do("POST", "/v1/clusters", body)
			if cur.Code != 201 {
				t.Fatalf("onboard: %d %s", cur.Code, cur.Body)
			}
			onReal()
			rotate := map[string]any{}
			if access["kubeconfig"] != nil {
				rotate["access"] = access
			}
			refused("rotate", h.do("POST", "/v1/clusters/c1:rotate-token", rotate, "If-Match", etag(cur)))
			refused("move", h.do("PATCH", "/v1/clusters/c1/argocd-endpoint",
				map[string]any{"argocd_endpoint": map[string]any{"server": "https://10.0.0.11:6443"}, "access": rotate["access"]}, "If-Match", etag(cur)))

			body["name"] = "c2"
			if !fromInventory {
				body["argocd_endpoint"] = map[string]any{"server": "https://10.0.0.12:6443"}
			}
			refused("onboard", h.do("POST", "/v1/clusters", body))

			// An offboard does not stop on it: it keeps the login and says why.
			if access["kubeconfig"] == nil {
				h.startReconciler(config.Reconcile{})
				op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
				if !strings.Contains(op.Message, tokenFileRefused) || strings.Contains(op.Message, file) {
					t.Errorf("offboard message = %q", op.Message)
				}
			}
			if strings.Contains(h.logs.String()+h.rlogs.String()+h.tableText(t, "operations"), file) {
				t.Error("a log or an Operation holds a value of the kubeconfig")
			}
		})
	}
	if _, err := onboard.KubeVersionFromKubeconfig(t.Context(), kc); err == nil || !strings.Contains(err.Error(), tokenFileRefused) {
		t.Errorf("version read: %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the server of the kubeconfig got %d requests, want none", n)
	}
}

// readyThenReal onboards c1 with the fake ServiceAccount strategy, then puts the
// real one in its place, which reads the kubeconfig.
func readyThenReal(t *testing.T) (*harness, resp) {
	t.Helper()
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if cur.Code != 201 {
		t.Fatalf("onboard: %d %s", cur.Code, cur.Body)
	}
	h.rdeps.Login.Strategies["serviceaccount-token"] = satoken.New(satoken.Options{TokenWait: time.Second})
	return h, cur
}

func kubeconfigFor(server string) map[string]any {
	return map[string]any{"kubeconfig": base64.StdEncoding.EncodeToString([]byte(`apiVersion: v1
kind: Config
current-context: c
contexts: [{name: c, context: {cluster: c, user: u}}]
clusters: [{name: c, cluster: {server: "` + server + `"}}]
users: [{name: u, user: {token: t}}]
`))}
}

// A user in the server of a kubeconfig is in every connection error of the
// client. It must not reach the answer, the Operation or a log.
func TestKubeconfigServerWithPasswordIsNotShown(t *testing.T) {
	h, cur := readyThenReal(t)
	access := kubeconfigFor("https://CANARY:CANARY@127.0.0.1:1")
	const want = "cluster.server must not hold a user or a password"
	body := onboardBody("c2", "a1")
	body["access"], body["argocd_endpoint"] = access, map[string]any{"server": "https://10.0.0.12:6443"}
	for what, r := range map[string]resp{
		"rotate": h.do("POST", "/v1/clusters/c1:rotate-token", map[string]any{"access": access}, "If-Match", etag(cur)),
		"move": h.do("PATCH", "/v1/clusters/c1/argocd-endpoint",
			map[string]any{"argocd_endpoint": map[string]any{"server": "https://10.0.0.13:6443"}, "access": access}, "If-Match", etag(cur)),
		"onboard": h.do("POST", "/v1/clusters", body),
	} {
		if r.Code != 422 || !strings.Contains(r.Body.String(), want) || strings.Contains(r.Body.String(), "CANARY") {
			t.Errorf("%s: %d %s", what, r.Code, r.Body)
		}
	}
	if n := h.count(`SELECT count(*) FROM operations WHERE state = 'FAILED' AND message LIKE '%' || $1 || '%'`, want); n != 1 {
		t.Errorf("%d failed Operations with the reason, want the move", n)
	}
	for _, tbl := range []string{"operations", "audit_log", "clusters"} {
		if strings.Contains(h.tableText(t, tbl), "CANARY") {
			t.Errorf("table %s holds the user", tbl)
		}
	}
	if strings.Contains(h.logs.String(), "CANARY") {
		t.Error("a log holds the user")
	}
}

// A redirect of the kubeconfig's server is not followed, also by the read of the
// version.
func TestKubeconfigRedirectIsNotFollowed(t *testing.T) {
	var hits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(second.Close)
	first := httptest.NewServer(http.RedirectHandler(second.URL, http.StatusTemporaryRedirect))
	t.Cleanup(first.Close)
	h, cur := readyThenReal(t)
	access := kubeconfigFor(first.URL)
	if r := h.do("POST", "/v1/clusters/c1:rotate-token", map[string]any{"access": access}, "If-Match", etag(cur)); r.Code != 502 {
		t.Errorf("rotate: %d %s", r.Code, r.Body)
	}
	raw, _ := base64.StdEncoding.DecodeString(access["kubeconfig"].(string))
	if v, err := onboard.KubeVersionFromKubeconfig(t.Context(), raw); err == nil {
		t.Errorf("version = %q, want an error", v)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the second server got %d requests, want none", n)
	}
}
