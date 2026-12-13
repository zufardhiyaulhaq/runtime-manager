package api_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

const (
	badProxy  = "http://svc:CANARY@proxy.example.com:3128"
	goodProxy = "http://proxy.example.com:3128"
	badServer = "https://svc:CANARY@10.0.0.10:6443"
)

// refused checks for a 422 that names field and does not show the value, and
// that the value is in no table and no log.
func (h *harness) refused(what string, r resp, field string) {
	h.t.Helper()
	if r.Code != 422 || !strings.Contains(r.Body.String(), field+" must ") {
		h.t.Errorf("%s: %d %s, want 422 that names %s", what, r.Code, r.Body, field)
	}
	for _, tbl := range []string{"clusters", "argocd_instances", "operations", "audit_log"} {
		if strings.Contains(h.tableText(h.t, tbl), "CANARY") {
			h.t.Errorf("%s: table %s holds the password", what, tbl)
		}
	}
	if strings.Contains(r.Body.String()+h.logs.String(), "CANARY") {
		h.t.Errorf("%s: the answer or a log holds the password", what)
	}
}

func TestOnboardRefusesBadURLs(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	for _, c := range []struct {
		ep    map[string]any
		field string
	}{
		{map[string]any{"server": badServer}, "argocd_endpoint.server"},
		{map[string]any{"server": "10.0.0.10:6443"}, "argocd_endpoint.server"},
		{map[string]any{"server": "https://10.0.0.10:6443?x=CANARY"}, "argocd_endpoint.server"},
		{map[string]any{"server": argoServer, "proxy_url": badProxy}, "argocd_endpoint.proxy_url"},
		{map[string]any{"server": argoServer, "proxy_url": "proxy.example.com:3128"}, "argocd_endpoint.proxy_url"},
	} {
		b := onboardBody("c1", "a1")
		b["argocd_endpoint"] = c.ep
		h.refused("onboard", h.do("POST", "/v1/clusters", b), c.field)
		h.nothingStored("c1")
	}

	// The same from an inventory.
	ic := invCluster("c1")
	ic.Endpoint.ProxyURL = badProxy
	h.inv.set(ic)
	h.refused("inventory", h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1")), "inventory inv1: argocd_endpoint.proxy_url")
	h.nothingStored("c1")

	b := onboardBody("c1", "a1")
	b["argocd_endpoint"] = map[string]any{"server": store.InClusterServer, "proxy_url": "socks5://10.0.0.1:1080"}
	if r := h.do("POST", "/v1/clusters", b); r.Code != 201 {
		t.Errorf("in-cluster server: %d %s", r.Code, r.Body)
	}
}

// storeEndpoint writes ep to cluster c1 as an older build could.
func (h *harness) storeEndpoint(ep string) {
	h.t.Helper()
	storetest.Exec(h.t, h.store, `UPDATE clusters SET argocd_endpoint = $1 WHERE name = 'c1'`, ep)
}

func TestMoveRefusesBadURLs(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	ops := opsCount(h)
	for field, v := range map[string]string{"server": badServer, "proxy_url": badProxy} {
		h.refused("move", h.patchEndpoint("c1", map[string]any{field: v}, cur), "argocd_endpoint."+field)
	}
	if n := opsCount(h); n != ops {
		t.Errorf("a refused move made an Operation")
	}
}

// A cluster that has a proxy password from an older build: a change that keeps
// it is refused, and the same call can remove it. An empty change goes on.
func TestMoveRemovesStoredPassword(t *testing.T) {
	h := newHarness(t)
	endpointCluster(t, h, "c1")
	h.storeEndpoint(`{"server": "` + argoServer + `", "ca_data": "` + caOne + `", "proxy_url": "` + badProxy + `"}`)
	get := func() resp { return h.do("GET", "/v1/clusters/c1", nil) }
	if r := h.patchEndpoint("c1", map[string]any{}, get()); r.Code != 200 {
		t.Fatalf("empty change: %d %s", r.Code, r.Body)
	}
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, get())
	if r.Code != 422 || !strings.Contains(r.Body.String(), "argocd_endpoint.proxy_url must not") || strings.Contains(r.Body.String(), "CANARY") {
		t.Fatalf("change that keeps the password: %d %s", r.Code, r.Body)
	}
	r = h.patchEndpoint("c1", map[string]any{"server": newServer, "proxy_url": goodProxy}, get())
	if r.Code != 200 {
		t.Fatalf("change that removes the password: %d %s", r.Code, r.Body)
	}
	if ep := h.cluster("c1").Endpoint; ep.ProxyURL != goodProxy || ep.Server != newServer {
		t.Errorf("endpoint = %+v", ep)
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.ProxyURL != goodProxy {
		t.Errorf("records = %+v", got)
	}
}

// A server with a password is removed by a move as well.
func TestMoveRemovesStoredServerPassword(t *testing.T) {
	h := newHarness(t)
	endpointCluster(t, h, "c1")
	h.storeEndpoint(`{"server": "` + badServer + `"}`)
	if r := h.patchEndpoint("c1", map[string]any{"server": argoServer}, h.do("GET", "/v1/clusters/c1", nil)); r.Code != 200 {
		t.Fatalf("move: %d %s", r.Code, r.Body)
	}
	if ep := h.cluster("c1").Endpoint; ep.Server != argoServer {
		t.Errorf("endpoint = %+v", ep)
	}
}

func TestGatedMoveRefusesBadURLs(t *testing.T) {
	h := gatedCluster(t)
	h.refused("gated move", h.gatedPatch(map[string]any{"argocd_endpoint": map[string]any{"proxy_url": badProxy}}), "argocd_endpoint.proxy_url")
	if n := len(h.gate.seen()); n != 0 {
		t.Errorf("the gate got %d requests", n)
	}
	// One that waits from before this check ends when it is approved.
	op := h.requestEndpoint()
	storetest.Exec(t, h.store, `UPDATE operations SET params = jsonb_set(params::jsonb, '{request,to,proxy_url}', to_jsonb($1::text)) WHERE id::text = $2`, badProxy, op.ID)
	h.decide(adapter.ApprovalApproved, "")
	if got := h.op(op.ID); got.State != store.OpFailed || !strings.Contains(got.Message, "argocd_endpoint.proxy_url must not") || strings.Contains(got.Message, "CANARY") {
		t.Errorf("operation = %+v", got)
	}
}

// Everything but a change of the endpoint goes on for a cluster that has a
// password in a URL already.
func TestStoredBadURLsKeepWorking(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	if err := h.creds.Put(t.Context(), "db://kubeconfigs/c1", []byte("kubeconfig of the fake")); err != nil {
		t.Fatal(err)
	}
	body := onboardBody("c1", "a1")
	body["access"] = map[string]any{"kubeconfig_ref": "db://kubeconfigs/c1"}
	if r := h.do("POST", "/v1/clusters", body); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.storeEndpoint(`{"server": "` + argoServer + `", "proxy_url": "` + badProxy + `"}`)

	cur := h.do("GET", "/v1/clusters/c1", nil)
	if cur.Code != 200 {
		t.Fatalf("read: %d %s", cur.Code, cur.Body)
	}
	if r := h.do("POST", "/v1/clusters/c1:rotate-token", map[string]any{}, "If-Match", etag(cur)); r.Code != 200 {
		t.Errorf("rotate: %d %s", r.Code, r.Body)
	}
	// The onboard call again, with the same spec, changes nothing.
	body["argocd_endpoint"] = map[string]any{"server": argoServer, "proxy_url": badProxy}
	if r := h.do("POST", "/v1/clusters", body); r.Code != 200 {
		t.Errorf("onboard again: %d %s", r.Code, r.Body)
	}
	// So does the move to an inventory that reports the same endpoint.
	h.inv.set(adapter.InventoryCluster{Name: "c1", Env: "prod", Provider: "test", Endpoint: adapter.Endpoint{Server: argoServer, ProxyURL: badProxy}})
	moved := inventoryBody("c1", "a1", "inv1")
	moved["access"] = body["access"]
	if r := h.do("POST", "/v1/clusters", moved); r.Code != 200 || r.json(t)["inventory"] != "inv1" {
		t.Errorf("move to the inventory: %d %s", r.Code, r.Body)
	}
	h.startReconciler(config.Reconcile{})
	h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	if left := h.tokenSecrets(t); len(left) != 0 {
		t.Errorf("token Secrets left: %v", left)
	}
}

func TestArgoCDInstanceRefusesBadURLs(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	for _, url := range []string{"https://svc:CANARY@argocd.example.com", "argocd.example.com", "ftp://argocd.example.com", "https://argocd.example.com?x=CANARY", "https://argocd.example.com#x"} {
		h.refused("create", h.do("POST", "/v1/argocd-instances", map[string]any{"name": "a2", "url": url}), "url")
		cur := h.do("GET", "/v1/argocd-instances/a1", nil)
		h.refused("update", h.do("PATCH", "/v1/argocd-instances/a1", map[string]any{"url": url}, "If-Match", etag(cur)), "url")
	}
	// One that is stored already can still be changed in other fields, and the
	// user can be removed.
	storetest.Exec(t, h.store, `UPDATE argocd_instances SET url = 'https://svc:CANARY@argocd.example.com'`)
	for _, change := range []map[string]any{{"status": "draining"}, {"url": "https://argocd.example.com/argo"}} {
		cur := h.do("GET", "/v1/argocd-instances/a1", nil)
		r := h.do("PATCH", "/v1/argocd-instances/a1", maps.Clone(change), "If-Match", etag(cur))
		if r.Code != 200 {
			t.Errorf("%v: %d %s", change, r.Code, r.Body)
		}
	}
}
