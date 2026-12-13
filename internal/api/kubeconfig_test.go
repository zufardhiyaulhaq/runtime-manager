package api_test

import (
	"encoding/base64"
	"encoding/json"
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
	acchttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/http"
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
	kms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"kubeconfig": b64})
	}))
	t.Cleanup(kms.Close)
	p, err := acchttp.New(acchttp.Options{Name: "kms", URL: kms.URL})
	if err != nil {
		t.Fatal(err)
	}
	for name, access := range map[string]map[string]any{
		"request":         {"kubeconfig": b64},
		"credential ref":  {"kubeconfig_ref": "db://kubeconfigs/c1"},
		"access provider": {"provider": "kms"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.access["kms"] = p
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

			body["name"], body["argocd_endpoint"] = "c2", map[string]any{"server": "https://10.0.0.12:6443"}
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
