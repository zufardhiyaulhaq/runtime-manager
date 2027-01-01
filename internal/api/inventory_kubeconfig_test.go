package api_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	invhttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/inventory/http"
)

// A cluster of an inventory that has its kubeconfig needs none in the request: not
// at the onboarding, not at a new token or address, and not at the offboarding,
// which then removes the ServiceAccount. No table and no log holds it.
func TestInventoryGivesTheKubeconfig(t *testing.T) {
	const fromServer = "SENTINEL-HTTP-KUBECONFIG"
	var mu sync.Mutex
	asked := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer inv-token" {
			t.Errorf("request = %s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/clusters/c1":
			_, _ = w.Write([]byte(`{"name":"c1","labels":{"team":"x"},"has_kubeconfig":true,"endpoint":{"server":"https://10.0.0.20:6443"}}`))
		case "/clusters/c1/kubeconfig":
			mu.Lock()
			asked++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string][]byte{"kubeconfig": []byte(fromServer)})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return asked
	}

	h := newHarness(t)
	p, err := invhttp.New(invhttp.Options{Name: "cmdb", URL: ts.URL, Token: "inv-token"})
	if err != nil {
		t.Fatal(err)
	}
	h.invSvc.Inventories["cmdb"] = p
	h.seedArgoCD("a1")

	b := inventoryBody("c1", "a1", "cmdb")
	delete(b, "access")
	cur := h.do("POST", "/v1/clusters", b)
	if cur.Code != 201 || cur.json(t)["state"] != "READY" {
		t.Fatalf("onboard: %d %s", cur.Code, cur.Body)
	}
	if n := count(); n != 1 {
		t.Errorf("the inventory was asked %d times at the onboarding, want 1", n)
	}
	cur = h.do("POST", "/v1/clusters/c1:rotate-token", map[string]any{}, "If-Match", etag(cur))
	if cur.Code != 200 || count() != 2 {
		t.Fatalf("rotate: %d %s, asked %d times", cur.Code, cur.Body, count())
	}
	cur = h.do("GET", "/v1/clusters/c1", nil)
	cur = h.do("PATCH", "/v1/clusters/c1/argocd-endpoint",
		map[string]any{"argocd_endpoint": map[string]any{"server": "https://10.0.0.21:6443"}}, "If-Match", etag(cur))
	if cur.Code != 200 || count() != 3 {
		t.Fatalf("move: %d %s, asked %d times", cur.Code, cur.Body, count())
	}

	h.startReconciler(config.Reconcile{})
	op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	if op.Message != "offboarded" || len(h.tokenSecrets(t)) != 0 || count() != 4 {
		t.Errorf("offboard: %q, %d token Secrets, asked %d times", op.Message, len(h.tokenSecrets(t)), count())
	}

	rows, err := h.store.Pool().Query(t.Context(), `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema()`)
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
	dumps := map[string]string{"log": h.logs.String(), "reconciler log": h.rlogs.String()}
	for _, tbl := range tables {
		dumps["table "+tbl] = h.tableText(t, tbl)
	}
	for what, dump := range dumps {
		for _, bad := range []string{fromServer, base64.StdEncoding.EncodeToString([]byte(fromServer)), "inv-token"} {
			if strings.Contains(dump, bad) {
				t.Errorf("the %s holds %q", what, bad)
			}
		}
	}
}

// The kubeconfig of the request wins, and the inventory is not asked.
func TestRequestKubeconfigWinsOverInventory(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.inv.set(invCluster("c1"))
	h.inv.kcErr = errors.New("it is down")
	if r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1")); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	if n := h.inv.asks(); n != 0 {
		t.Errorf("the inventory was asked %d times, want none", n)
	}
}

// With no kubeconfig anywhere the answer says what to do, and the cluster does not
// become READY.
func TestOnboardWithoutKubeconfig(t *testing.T) {
	for name, c := range map[string]struct {
		inventory bool
		err       error
		code      int
		want      []string
	}{
		"builtin":            {false, nil, 422, []string{"nothing gives one for the cluster", "send access.kubeconfig"}},
		"inventory has none": {true, nil, 422, []string{"inventory inv1 has none for the cluster", "send access.kubeconfig"}},
		"inventory is down":  {true, errors.New("it is down"), 502, []string{"inventory inv1: it is down", "send access.kubeconfig"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			h.inv.set(invCluster("c1"))
			h.inv.kcErr = c.err
			b := onboardBody("c1", "a1")
			if c.inventory {
				b = inventoryBody("c1", "a1", "inv1")
			}
			delete(b, "access")
			wantError(t, h.do("POST", "/v1/clusters", b), c.code, c.want...)
			if r := h.do("GET", "/v1/clusters/c1", nil); r.Code == 200 && r.json(t)["state"] == "READY" {
				t.Errorf("the cluster is READY: %s", r.Body)
			}
		})
	}
}

// An inventory without the kubeconfig leaves the ServiceAccount, and the message of
// the offboard says why.
func TestOffboardInventoryWithoutKubeconfig(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.inv.set(adapter.InventoryCluster{Name: "c1", Endpoint: adapter.Endpoint{Server: "https://10.0.0.20:6443"}})
	if r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1")); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.startReconciler(config.Reconcile{})
	op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	if want := "offboarded; ServiceAccount kept: no admin kubeconfig: inventory inv1 has none for the cluster"; op.Message != want {
		t.Errorf("message = %q, want %q", op.Message, want)
	}
}

// access.provider is not a field any more.
func TestOnboardAccessProviderIsGone(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	b := onboardBody("c1", "a1")
	b["access"] = map[string]any{"provider": "inline"}
	wantError(t, h.do("POST", "/v1/clusters", b), 400, "provider")
}

// An offboard takes no kubeconfig, so its message does not ask for one.
func TestOffboardInventoryThatFails(t *testing.T) {
	for name, c := range map[string]struct {
		breakIt func(*harness)
		want    string
	}{
		"down": {func(h *harness) { h.inv.kcErr = errors.New("it is down") }, "admin kubeconfig: inventory inv1: it is down"},
		"gone": {func(h *harness) { delete(h.invSvc.Inventories, "inv1") }, `admin kubeconfig: inventory "inv1": no such inventory`},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			h.inv.set(invCluster("c1"))
			r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1"))
			if r.Code != 201 {
				t.Fatalf("onboard: %d %s", r.Code, r.Body)
			}
			c.breakIt(h)
			if name == "gone" {
				wantError(t, h.do("POST", "/v1/clusters/c1:rotate-token", map[string]any{}, "If-Match", etag(r)), 422, "no such inventory", "send access.kubeconfig")
			}
			h.startReconciler(config.Reconcile{})
			op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
			if want := "offboarded; ServiceAccount kept: " + c.want; op.Message != want {
				t.Errorf("message = %q, want %q", op.Message, want)
			}
		})
	}
}
