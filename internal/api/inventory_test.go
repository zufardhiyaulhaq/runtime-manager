package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// testInventory is the harness inventory "inv1", in memory.
type testInventory struct {
	mu       sync.Mutex
	clusters map[string]adapter.InventoryCluster
	err      error
	getName  string
	gets     int
	// kubeconfigs has the kubeconfig of a cluster by its name, and kcErr makes
	// the call for one fail. kcAsks counts these calls.
	kubeconfigs map[string]string
	kcErr       error
	kcAsks      int
}

func (f *testInventory) Name() string { return "inv1" }

func (f *testInventory) Get(_ context.Context, name string) (adapter.InventoryCluster, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	if f.err != nil {
		return adapter.InventoryCluster{}, f.err
	}
	c, ok := f.clusters[name]
	if !ok {
		return adapter.InventoryCluster{}, fmt.Errorf("test inventory: %w", adapter.ErrNotFound)
	}
	if f.getName != "" {
		c.Name = f.getName
	}
	return c, nil
}

func (f *testInventory) Kubeconfig(_ context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kcAsks++
	if f.kcErr != nil {
		return nil, f.kcErr
	}
	kc, ok := f.kubeconfigs[name]
	if !ok {
		return nil, fmt.Errorf("test inventory: %w", adapter.ErrNotFound)
	}
	return []byte(kc), nil
}

// asks is how many times the inventory was asked for a kubeconfig.
func (f *testInventory) asks() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kcAsks
}

func (f *testInventory) List(context.Context) ([]adapter.InventoryCluster, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := []adapter.InventoryCluster{}
	for _, c := range f.clusters {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *testInventory) set(c adapter.InventoryCluster) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clusters[c.Name] = c
}

func (f *testInventory) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets
}

// invCluster is what inv1 knows about a cluster.
func invCluster(name string) adapter.InventoryCluster {
	return adapter.InventoryCluster{Name: name, Labels: map[string]string{"team": "x"},
		Endpoint: adapter.Endpoint{Server: "https://10.0.0.20:6443/", CAData: "Y2E="}}
}

// inventoryBody onboards name from inventory inv; it has no labels
// or endpoint.
func inventoryBody(name, argo, inv string) map[string]any {
	b := onboardBody(name, argo)
	for _, k := range []string{"labels", "argocd_endpoint"} {
		delete(b, k)
	}
	b["inventory"] = inv
	return b
}

func TestOnboardFromInventory(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.inv.set(invCluster("c1"))
	r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1"))
	if r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	got := r.json(t)
	ep, _ := got["argocd_endpoint"].(map[string]any)
	labels, _ := got["labels"].(map[string]any)
	if got["inventory"] != "inv1" || labels["team"] != "x" || len(labels) != 1 ||
		ep["server"] != "https://10.0.0.20:6443" || ep["ca_data"] != "Y2E=" || got["state"] != "READY" {
		t.Fatalf("cluster = %s", r.Body)
	}
	recs := h.argo.ClustersNamed("c1")
	if len(recs) != 1 || recs[0].Server != "https://10.0.0.20:6443" {
		t.Fatalf("argocd records = %+v", recs)
	}
	if r := h.do("GET", "/v1/clusters/c1", nil); r.json(t)["inventory"] != "inv1" {
		t.Errorf("get: %s", r.Body)
	}
	// The same request again is the same cluster.
	if r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1")); r.Code != 200 {
		t.Errorf("second onboard: %d %s", r.Code, r.Body)
	}

	// A request without inventory, or with builtin, works as before.
	h.seedArgoCD("a2")
	if r := h.do("POST", "/v1/clusters", onboardBody("c2", "a2")); r.Code != 201 || r.json(t)["inventory"] != "builtin" {
		t.Errorf("builtin onboard: %d %s", r.Code, r.Body)
	}
	b := onboardBody("c3", "a2")
	b["inventory"] = "builtin"
	b["argocd_endpoint"] = map[string]any{"server": "https://10.0.0.30:6443"}
	if r := h.do("POST", "/v1/clusters", b); r.Code != 201 || r.json(t)["inventory"] != "builtin" {
		t.Errorf("onboard with inventory builtin: %d %s", r.Code, r.Body)
	}
}

func TestOnboardInventoryWithFieldsIs400(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.inv.set(invCluster("c1"))
	for field, v := range map[string]any{
		"labels":          map[string]string{},
		"argocd_endpoint": map[string]any{"server": "https://10.0.0.20:6443"},
	} {
		b := inventoryBody("c1", "a1", "inv1")
		b[field] = v
		r := h.do("POST", "/v1/clusters", b)
		if r.Code != 400 || !strings.Contains(r.Body.String(), field) {
			t.Errorf("%s: %d %s, want 400 naming the field", field, r.Code, r.Body)
		}
	}
	if r := h.do("GET", "/v1/clusters/c1", nil); r.Code != 404 {
		t.Errorf("cluster row after 400s: %d", r.Code)
	}
	if n := h.inv.calls(); n != 0 {
		t.Errorf("inventory asked %d times for a bad request", n)
	}
}

func TestOnboardUnknownInventoryIs422(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "nope"))
	if r.Code != 422 || !strings.Contains(r.Body.String(), "nope") {
		t.Fatalf("code = %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/clusters/c1", nil); r.Code != 404 {
		t.Errorf("cluster row: %d", r.Code)
	}
}

func TestOnboardClusterNotInInventoryIs422(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.inv.set(invCluster("other"))
	r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1"))
	if r.Code != 422 || !strings.Contains(r.Body.String(), "inv1") {
		t.Fatalf("code = %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/clusters/c1", nil); r.Code != 404 {
		t.Errorf("cluster row: %d", r.Code)
	}
}

func TestOnboardInventoryDownIs502(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.inv.set(invCluster("c1"))
	h.inv.err = errors.New(`GET https://inv.example.com/clusters/<name> answered 503`)
	r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1"))
	if r.Code != 502 || !strings.Contains(r.Body.String(), "inv1") {
		t.Fatalf("code = %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/clusters/c1", nil); r.Code != 404 {
		t.Errorf("cluster row after a down inventory: %d", r.Code)
	}
	var n int
	if err := h.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM clusters`).Scan(&n); err != nil || n != 0 {
		t.Errorf("clusters rows = %d (%v), want 0", n, err)
	}
	if len(h.argo.Clusters()) != 0 {
		t.Errorf("argocd records = %+v", h.argo.Clusters())
	}
}

func TestOnboardInventoryBadAnswerIs502(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	for name, c := range map[string]adapter.InventoryCluster{
		"other name": invCluster("c1"),
		"bad label": func() adapter.InventoryCluster {
			c := invCluster("c1")
			c.Labels = map[string]string{"bad key!": "x"}
			return c
		}(),
		"no server": func() adapter.InventoryCluster { c := invCluster("c1"); c.Endpoint.Server = ""; return c }(),
	} {
		h.inv.set(c)
		h.inv.getName = ""
		if name == "other name" {
			h.inv.getName = "c2"
		}
		r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1"))
		if r.Code != 502 || !strings.Contains(r.Body.String(), "inv1") {
			t.Errorf("%s: %d %s, want 502 naming the inventory", name, r.Code, r.Body)
		}
		if r := h.do("GET", "/v1/clusters/c1", nil); r.Code != 404 {
			t.Errorf("%s: cluster row: %d", name, r.Code)
		}
	}
}

func TestOnboardInvalidLabelsIs422(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	b := onboardBody("c1", "a1")
	b["labels"] = map[string]string{"bad key!": "x"}
	if r := h.do("POST", "/v1/clusters", b); r.Code != 422 || !strings.Contains(r.Body.String(), "bad key!") {
		t.Fatalf("code = %d %s", r.Code, r.Body)
	}
}

// A later POST may move a READY cluster to an inventory (D3). The inventory
// then owns the labels; the endpoint must be the same.
func TestOnboardMovesClusterToInventory(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	before := etag(h.do("GET", "/v1/clusters/c1", nil))

	// Another endpoint is not taken over by onboarding.
	c := invCluster("c1")
	h.inv.set(c)
	if r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1")); r.Code != 409 {
		t.Errorf("other endpoint: %d %s, want 409", r.Code, r.Body)
	}

	c.Endpoint = adapter.Endpoint{Server: "https://10.0.0.10:6443"}
	h.inv.set(c)
	r := h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1"))
	got := r.json(t)
	labels, _ := got["labels"].(map[string]any)
	if r.Code != 200 || got["inventory"] != "inv1" || labels["team"] != "x" || got["state"] != "READY" {
		t.Fatalf("move: %d %s", r.Code, r.Body)
	}
	if etag(r) == before {
		t.Error("ETag did not change")
	}
	rows, _, err := h.store.ListAudit(context.Background(), store.AuditFilter{Object: "cluster/c1"}, store.Page{})
	if err != nil || len(rows) == 0 {
		t.Fatalf("audit rows = %d, %v", len(rows), err)
	}
	if rows[0].Action != "set-inventory" || rows[0].Actor != "token:admin" {
		t.Fatalf("newest audit row = %s by %s, want set-inventory by token:admin", rows[0].Action, rows[0].Actor)
	}
	// And back: builtin with the same fields as now.
	b := onboardBody("c1", "a1")
	b["labels"] = map[string]string{"team": "x"}
	if r := h.do("POST", "/v1/clusters", b); r.Code != 200 || r.json(t)["inventory"] != "builtin" {
		t.Errorf("back to builtin: %d %s", r.Code, r.Body)
	}
}

func TestListInventories(t *testing.T) {
	h := newHarness(t)
	r := h.as("viewer-token", "GET", "/v1/inventories", nil)
	if r.Code != 200 {
		t.Fatalf("list: %d %s", r.Code, r.Body)
	}
	items, _ := r.json(t)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %s", r.Body)
	}
	it := items[0].(map[string]any)
	if it["name"] != "inv1" || it["type"] != "test" || it["last_attempt_at"] != nil || it["error"] != "" {
		t.Errorf("item = %v", it)
	}

	h.inv.set(invCluster("c1"))
	if err := h.invSvc.Resync(context.Background(), "inv1"); err != nil {
		t.Fatal(err)
	}
	h.inv.err = errors.New(`GET https://inv.example.com/clusters answered 503`)
	_ = h.invSvc.Resync(context.Background(), "inv1")
	it = h.do("GET", "/v1/inventories", nil).json(t)["items"].([]any)[0].(map[string]any)
	if it["last_success_at"] == nil || it["last_attempt_at"] == nil || !strings.Contains(fmt.Sprint(it["error"]), "503") {
		t.Errorf("item = %v", it)
	}
}

// TestOnboardRequestSchemaTakesInventoryBody checks the published contract:
// a client that validates its request against OnboardRequest must be able to
// send an inventory onboard (no argocd_endpoint) and a builtin one.
func TestOnboardRequestSchemaTakesInventoryBody(t *testing.T) {
	schema := specDoc.Components.Schemas["OnboardRequest"].Value
	for name, body := range map[string]map[string]any{
		"inventory": {"name": "c1", "argocd_instance": "a1", "inventory": "inv1", "auth": map[string]any{"strategy": "serviceaccount-token"}},
		"builtin":   onboardBody("c1", "a1"),
	} {
		b, _ := json.Marshal(body)
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		if err := schema.VisitJSON(v); err != nil {
			t.Errorf("%s body does not match OnboardRequest: %v", name, err)
		}
	}
}
