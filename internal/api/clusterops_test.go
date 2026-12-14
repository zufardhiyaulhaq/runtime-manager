package api_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const argoServer = "https://10.0.0.10:6443"

func providedTokenBody(name string, auth map[string]any) map[string]any {
	b := onboardBody(name, "a1")
	delete(b, "access")
	b["auth"] = auth
	return b
}

func (h *harness) tokenSecrets(t *testing.T) []string {
	t.Helper()
	list, err := h.kube.CoreV1().Secrets("kube-system").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range list.Items {
		names = append(names, s.Name)
	}
	return names
}

func (h *harness) tableText(t *testing.T, tbl string) string {
	t.Helper()
	var dump string
	if err := h.store.Pool().QueryRow(context.Background(), `SELECT coalesce(string_agg(t::text, ' '), '') FROM `+tbl+` t`).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	return dump
}

func (h *harness) put(path string, body any, rv resp) resp {
	h.t.Helper()
	return h.do("PUT", path, body, "If-Match", etag(rv))
}

func TestSetAuthProvidedTokenRef(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	ctx := context.Background()
	_ = h.creds.Put(ctx, "db://t1", []byte("tok-old"))
	_ = h.creds.Put(ctx, "db://t2", []byte("tok-new"))
	r := h.do("POST", "/v1/clusters", providedTokenBody("c1", map[string]any{"strategy": "provided-token", "config": map[string]any{"token_ref": "db://t1"}}))
	if r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "tok-old" {
		t.Fatalf("argocd = %+v", got)
	}
	cur := h.do("GET", "/v1/clusters/c1", nil)
	r = h.put("/v1/clusters/c1/argocd-auth", map[string]any{"config": map[string]any{"token_ref": "db://t2"}}, cur)
	if r.Code != 200 || etag(r) == "" || etag(r) == etag(cur) {
		t.Fatalf("set auth: %d %s etag %q", r.Code, r.Body, etag(r))
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "tok-new" {
		t.Errorf("argocd = %+v", got)
	}
	if cl := h.tableText(t, "clusters"); !strings.Contains(cl, "db://t2") || strings.Contains(cl, "db://t1") {
		t.Errorf("auth_config not replaced: %s", cl)
	}
	audit := h.tableText(t, "audit_log")
	if !strings.Contains(audit, "argocd-auth") || strings.Contains(audit, "tok-new") || strings.Contains(audit, "tok-old") {
		t.Errorf("audit = %s", audit)
	}
	// The old ETag is stale now.
	if r := h.put("/v1/clusters/c1/argocd-auth", map[string]any{}, cur); r.Code != 412 {
		t.Errorf("stale If-Match: %d", r.Code)
	}
}

func TestSetAuthRotatorStrategy409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	r := h.put("/v1/clusters/c1/argocd-auth", map[string]any{}, cur)
	if r.Code != 409 || !strings.Contains(r.Body.String(), ":rotate-token") {
		t.Fatalf("got %d %s", r.Code, r.Body)
	}
}

func TestSetAuthNeedsMaterial422(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", providedTokenBody("c1", map[string]any{"strategy": "provided-token", "material": map[string]any{"token": "inline-tok"}}))
	if cur.Code != 201 {
		t.Fatalf("onboard: %d %s", cur.Code, cur.Body)
	}
	r := h.put("/v1/clusters/c1/argocd-auth", map[string]any{}, h.do("GET", "/v1/clusters/c1", nil))
	if r.Code != 422 {
		t.Fatalf("got %d %s", r.Code, r.Body)
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "inline-tok" {
		t.Errorf("argocd record changed: %+v", got)
	}
}

func TestSetAuthMaterialNeverStored(t *testing.T) {
	const sentinel = "SENTINEL-NEW-TOKEN"
	h := newHarness(t)
	h.seedArgoCD("a1")
	body := map[string]any{
		"name": "c1", "argocd_instance": "a1",
		"argocd_endpoint": map[string]any{"server": argoServer},
		"auth":            map[string]any{"strategy": testMaterialStrategy, "material": map[string]any{"token": "first"}},
	}
	if r := h.do("POST", "/v1/clusters", body); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	r := h.put("/v1/clusters/c1/argocd-auth", map[string]any{"material": map[string]any{"token": sentinel}}, h.do("GET", "/v1/clusters/c1", nil))
	if r.Code != 200 {
		t.Fatalf("set auth: %d %s", r.Code, r.Body)
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != sentinel {
		t.Fatalf("material did not reach ArgoCD: %+v", got)
	}
	bodies := []string{r.Body.String(), h.logs.String()}
	for _, path := range []string{"/v1/clusters/c1", "/v1/operations", "/v1/audit"} {
		bodies = append(bodies, h.do("GET", path, nil).Body.String())
	}
	for _, tbl := range []string{"clusters", "operations", "audit_log"} {
		bodies = append(bodies, h.tableText(t, tbl))
	}
	for i, b := range bodies {
		if strings.Contains(b, sentinel) {
			t.Errorf("place %d holds the material", i)
		}
	}
}

func TestSetAuthNeedsAdminAndIfMatch(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r := h.as("ops-token", "PUT", "/v1/clusters/c1/argocd-auth", map[string]any{}, "If-Match", etag(cur)); r.Code != 403 {
		t.Errorf("operator set auth: %d", r.Code)
	}
	if r := h.as("ops-token", "POST", "/v1/clusters/c1:rotate-token", nil, "If-Match", etag(cur)); r.Code != 403 {
		t.Errorf("operator rotate: %d", r.Code)
	}
	if r := h.do("PUT", "/v1/clusters/c1/argocd-auth", map[string]any{}); r.Code != 428 {
		t.Errorf("set auth without If-Match: %d", r.Code)
	}
	if r := h.do("POST", "/v1/clusters/c1:rotate-token", nil); r.Code != 428 {
		t.Errorf("rotate without If-Match: %d", r.Code)
	}
}

var rotateKubeconfig = map[string]any{"access": map[string]any{"kubeconfig": "U0VOVElORUwtS1VCRUNPTkZJRw=="}}

func TestRotateReplacesToken(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "jwt-1" {
		t.Fatalf("onboard: %+v", got)
	}
	r := h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(cur))
	if r.Code != 200 || etag(r) == etag(cur) {
		t.Fatalf("rotate: %d %s", r.Code, r.Body)
	}
	secs := h.tokenSecrets(t)
	if len(secs) != 1 || !strings.HasPrefix(secs[0], "argocd-manager-token-") {
		t.Fatalf("secrets = %v", secs)
	}
	got := h.argo.ClustersNamed("c1")
	if len(got) != 1 || got[0].Config.BearerToken != "jwt-1-"+secs[0] {
		t.Errorf("argocd token = %+v, want the one of %s", got, secs[0])
	}
	if a := h.tableText(t, "audit_log"); !strings.Contains(a, "rotate-token") || strings.Contains(a, "jwt-1") || strings.Contains(a, "SENTINEL-KUBECONFIG") {
		t.Errorf("audit = %s", a)
	}
	for i, b := range []string{r.Body.String(), h.logs.String(), h.tableText(t, "clusters")} {
		if strings.Contains(b, "jwt-1") || strings.Contains(b, "SENTINEL-KUBECONFIG") || strings.Contains(b, "U0VOVElORUwtS1VCRUNPTkZJRw") {
			t.Errorf("place %d holds a token or the kubeconfig", i)
		}
	}
}

func TestRotateFailsKeepsOldToken(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	old := h.tokenSecrets(t)
	h.argo.RejectServer(argoServer)
	r := h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(cur))
	if r.Code != 502 {
		t.Fatalf("rotate: %d %s", r.Code, r.Body)
	}
	// The old Secret is still there, and the old token is still in ArgoCD.
	if len(old) != 1 || !slices.Contains(h.tokenSecrets(t), old[0]) {
		t.Errorf("old Secret %v was deleted: %v", old, h.tokenSecrets(t))
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "jwt-1" {
		t.Errorf("argocd = %+v", got)
	}
	// The row did not change, so the same ETag still works for the retry.
	if now := h.do("GET", "/v1/clusters/c1", nil); etag(now) != etag(cur) {
		t.Errorf("cluster row changed after a failed rotation")
	}
	h.argo.AcceptServer(argoServer)
	r = h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(cur))
	if r.Code != 200 {
		t.Fatalf("retry: %d %s", r.Code, r.Body)
	}
	secs := h.tokenSecrets(t)
	if len(secs) != 1 {
		t.Fatalf("secrets after retry = %v", secs)
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "jwt-1-"+secs[0] {
		t.Errorf("argocd = %+v, secrets %v", got, secs)
	}
}

func TestRotateNotRotator409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", providedTokenBody("c1", map[string]any{"strategy": "provided-token", "material": map[string]any{"token": "t"}}))
	r := h.do("POST", "/v1/clusters/c1:rotate-token", nil, "If-Match", etag(cur))
	if r.Code != 409 {
		t.Fatalf("got %d %s", r.Code, r.Body)
	}
}

func TestRotateNeedsKubeconfig422(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	r := h.do("POST", "/v1/clusters/c1:rotate-token", nil, "If-Match", etag(cur))
	if r.Code != 422 {
		t.Fatalf("got %d %s", r.Code, r.Body)
	}
	if n := h.tokenSecrets(t); len(n) != 1 {
		t.Errorf("secrets = %v", n)
	}
}

// TestRotateConcurrentKeepsOneToken: two rotations that overlap cannot both
// run. One gets 409; the Secret that is left holds the token ArgoCD has.
func TestRotateConcurrentKeepsOneToken(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h.kube.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		once.Do(func() { close(entered); <-release })
		return false, nil, nil
	})
	first := make(chan resp)
	go func() { first <- h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(cur)) }()
	<-entered // the first rotation holds the cluster and is inside its first side effect
	second := h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(cur))
	close(release)
	r1 := <-first
	if ct := second.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("409 Content-Type = %q", ct)
	}
	if r1.Code != 200 || second.Code != 409 {
		t.Fatalf("first %d %s, second %d %s", r1.Code, r1.Body, second.Code, second.Body)
	}
	secs := h.tokenSecrets(t)
	got := h.argo.ClustersNamed("c1")
	if len(secs) != 1 || len(got) != 1 || got[0].Config.BearerToken != "jwt-1-"+secs[0] {
		t.Errorf("secrets %v, argocd %+v", secs, got)
	}
}

func TestRotateLeftoverSetsLastError(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	const other = "https://10.0.0.99:6443"
	h.argo.PutCluster(argoapi.Cluster{Name: "c1", Server: other})
	storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, other}) // from a move
	h.argo.FailClusterDelete(other)
	r := h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(cur))
	if r.Code != 200 {
		t.Fatalf("rotate: %d %s", r.Code, r.Body)
	}
	secs := h.tokenSecrets(t)
	if len(secs) != 1 {
		t.Fatalf("secrets = %v", secs)
	}
	var at string
	for _, c := range h.argo.ClustersNamed("c1") {
		if c.Server == argoServer {
			at = c.Config.BearerToken
		}
	}
	if at != "jwt-1-"+secs[0] {
		t.Errorf("token at ArgoCD = %q, secrets %v", at, secs)
	}
	row := h.do("GET", "/v1/clusters/c1", nil).json(t)
	msg, _ := row["last_error"].(string)
	if !strings.Contains(msg, "old record at "+other+" was not deleted") || !strings.Contains(msg, "duplicate name") {
		t.Errorf("last_error = %q", msg)
	}
}
