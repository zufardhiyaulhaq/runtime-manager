package api_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func TestCatalogCRUDAndETag(t *testing.T) {
	h := newHarness(t)
	r := h.do("POST", "/v1/addons", map[string]any{"name": "cert-manager", "category": "certificates", "target_namespace": "cert-manager"})
	if r.Code != 201 || etag(r) != `"1"` {
		t.Fatalf("create: %d etag %q %s", r.Code, etag(r), r.Body)
	}
	r = h.do("PATCH", "/v1/addons/cert-manager", map[string]any{"category": "tls"}, "If-Match", `"1"`)
	if r.Code != 200 || etag(r) != `"2"` || r.json(t)["category"] != "tls" {
		t.Fatalf("patch: %d etag %q %s", r.Code, etag(r), r.Body)
	}
	r = h.do("GET", "/v1/addons/cert-manager", nil)
	if r.Code != 200 || etag(r) != `"2"` {
		t.Fatalf("get: %d %q", r.Code, etag(r))
	}
	r = h.do("POST", "/v1/addons/cert-manager/versions", map[string]any{
		"version":  "1.0.0",
		"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "cert-manager", "target_revision": "v1.0.0"},
		"status":   "default",
	})
	if r.Code != 201 {
		t.Fatalf("create version: %d %s", r.Code, r.Body)
	}
	r = h.do("POST", "/v1/addons/cert-manager/overlays", map[string]any{"name": "prod", "selector": "env=prod", "values": map[string]any{"replicas": 2}})
	if r.Code != 201 {
		t.Fatalf("create overlay: %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/addons/cert-manager/versions", nil); r.Code != 200 || len(r.json(t)["items"].([]any)) != 1 {
		t.Fatalf("list versions: %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/addons?limit=1", nil); r.Code != 200 {
		t.Fatalf("list addons: %d", r.Code)
	}
	if r := h.do("PATCH", "/v1/addons/cert-manager", map[string]any{"name": "other"}, "If-Match", `"2"`); r.Code != 422 {
		t.Errorf("rename: %d, want 422", r.Code)
	}
	if r := h.do("PATCH", "/v1/addons/cert-manager", map[string]any{"nope": 1}, "If-Match", `"2"`); r.Code != 400 {
		t.Errorf("unknown field: %d, want 400", r.Code)
	}
	if r := h.do("DELETE", "/v1/addons/cert-manager/overlays/prod", nil, "If-Match", `"1"`); r.Code != 204 {
		t.Errorf("delete overlay: %d %s", r.Code, r.Body)
	}
}

func TestPatchWithoutIfMatch428(t *testing.T) {
	h := newHarness(t)
	h.do("POST", "/v1/addons", map[string]any{"name": "a", "target_namespace": "a"})
	if r := h.do("PATCH", "/v1/addons/a", map[string]any{"category": "x"}); r.Code != 428 {
		t.Fatalf("code = %d", r.Code)
	}
}

func TestPatchStaleIfMatch412(t *testing.T) {
	h := newHarness(t)
	h.do("POST", "/v1/addons", map[string]any{"name": "a", "target_namespace": "a"})
	h.do("PATCH", "/v1/addons/a", map[string]any{"category": "x"}, "If-Match", `"1"`)
	if r := h.do("PATCH", "/v1/addons/a", map[string]any{"category": "y"}, "If-Match", `"1"`); r.Code != 412 {
		t.Fatalf("code = %d", r.Code)
	}
}

func TestCreateVersionBadDefaults422(t *testing.T) {
	h := newHarness(t)
	h.do("POST", "/v1/addons", map[string]any{"name": "a", "target_namespace": "a"})
	r := h.do("POST", "/v1/addons/a/versions", map[string]any{
		"version":        "1",
		"artifact":       map[string]any{"repo_url": "https://charts.example.com", "chart": "a", "target_revision": "1"},
		"values_schema":  map[string]any{"type": "object", "properties": map[string]any{"replicas": map[string]any{"type": "integer"}}},
		"default_values": map[string]any{"replicas": "two"},
	})
	if r.Code != 422 || !strings.Contains(r.Body.String(), "/replicas") {
		t.Fatalf("code %d body %s", r.Code, r.Body)
	}
	r = h.do("POST", "/v1/addons/a/versions", map[string]any{
		"version": "2", "artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "a", "target_revision": "2"},
		"values_schema": map[string]any{"type": "nope"},
	})
	if r.Code != 422 {
		t.Fatalf("bad schema: %d", r.Code)
	}
}

// The schema wants a key that has no default, so every user must give it. Such a
// version can still be blocked or deprecated. An install without the key is
// refused as before.
func TestVersionWithRequiredKeyCanBeBlocked(t *testing.T) {
	h := newHarness(t)
	h.ready()
	schema := map[string]any{"type": "object", "required": []string{"zone"}, "properties": map[string]any{"zone": map[string]any{"type": "string"}}}
	version := func(v string, defaults any) map[string]any {
		b := map[string]any{"version": v, "values_schema": schema,
			"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "a", "target_revision": v}}
		if defaults != nil {
			b["default_values"] = defaults
		}
		return b
	}
	for v, defaults := range map[string]any{"3.0.0": nil, "3.0.1": map[string]any{}} {
		if r := h.do("POST", "/v1/addons/a/versions", version(v, defaults)); r.Code != 201 {
			t.Errorf("create %s: %d %s", v, r.Code, r.Body)
		}
	}
	if r := h.do("POST", "/v1/addons/a/versions", version("3.0.2", map[string]any{"replicas": 2})); r.Code != 422 {
		t.Errorf("defaults without the required key: %d, want 422", r.Code)
	}

	if r := put(h, "x", map[string]any{"addon": "a", "version": "3.0.0"}); r.Code != 422 || !strings.Contains(r.Body.String(), "zone") {
		t.Errorf("install without the key: %d %s, want 422", r.Code, r.Body)
	}
	if r := put(h, "x", map[string]any{"addon": "a", "version": "3.0.0", "values": map[string]any{"zone": "z1"}}); r.Code != 201 {
		t.Errorf("install with the key: %d %s", r.Code, r.Body)
	}

	for i, status := range []string{"deprecated", "blocked"} {
		r := h.do("PATCH", "/v1/addons/a/versions/3.0.0", map[string]any{"status": status}, "If-Match", fmt.Sprintf("%q", fmt.Sprint(i+1)))
		if r.Code != 200 || r.json(t)["status"] != status {
			t.Errorf("status %s: %d %s", status, r.Code, r.Body)
		}
	}
	if r := put(h, "y", map[string]any{"addon": "a", "version": "3.0.0", "values": map[string]any{"zone": "z1"}}); r.Code < 400 {
		t.Errorf("install of a blocked version: %d", r.Code)
	}
}

func TestDeleteAddonInUse409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.do("POST", "/v1/addons", map[string]any{"name": "a", "target_namespace": "a"})
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	if _, err := h.store.Pool().Exec(t.Context(), `INSERT INTO instances (cluster, instance, addon, namespace, version) VALUES ('c1','a','a','a','1')`); err != nil {
		t.Fatal(err)
	}
	if r := h.do("DELETE", "/v1/addons/a", nil, "If-Match", `"1"`); r.Code != 409 {
		t.Fatalf("code = %d", r.Code)
	}
}

func TestAuditListed(t *testing.T) {
	h := newHarness(t)
	h.do("POST", "/v1/addons", map[string]any{"name": "a", "target_namespace": "a"})
	r := h.do("GET", "/v1/audit?object=addon/a", nil)
	items := r.json(t)["items"].([]any)
	if r.Code != 200 || len(items) != 1 || items[0].(map[string]any)["actor"] != "token:admin" {
		t.Fatalf("audit: %d %s", r.Code, r.Body)
	}
}

// The overlay dialogs of the UI and docs/concepts/addon-catalog.md say this: a change
// of an overlay reaches running addons with no new Operation, and a delete is refused
// while the overlay matches a cluster with an instance of its addon.
func TestOverlayOfARunningAddon(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.startReconciler(config.Reconcile{})
	h.install("free", true)
	ops := opsCount(h)
	replicas := func(want any) func() bool {
		return func() bool { return h.argo.Apps()["c1-free"].Spec.Source.Helm.ValuesObject["replicas"] == want }
	}
	before := h.argo.Apps()["c1-free"].Spec.Source.Helm.ValuesObject["replicas"]
	// An empty selector matches every cluster.
	o := h.do("POST", "/v1/addons/free/overlays", map[string]any{"name": "o", "selector": "", "values": map[string]any{"replicas": 7}})
	if o.Code != 201 {
		t.Fatalf("create overlay: %d %s", o.Code, o.Body)
	}
	eventually(t, 5*time.Second, "the values of the overlay", replicas(float64(7)))

	if r := h.do("DELETE", "/v1/addons/free/overlays/o", nil, "If-Match", etag(o)); r.Code != 409 || !strings.Contains(r.Body.String(), "overlay free/o matches cluster c1") {
		t.Fatalf("delete of an overlay in use: %d %s", r.Code, r.Body)
	}
	o = h.do("PATCH", "/v1/addons/free/overlays/o", map[string]any{"selector": "env=none"}, "If-Match", etag(o))
	if o.Code != 200 {
		t.Fatalf("change the selector: %d %s", o.Code, o.Body)
	}
	eventually(t, 5*time.Second, "the values without the overlay", replicas(before))
	if r := h.do("DELETE", "/v1/addons/free/overlays/o", nil, "If-Match", etag(o)); r.Code != 204 {
		t.Fatalf("delete of an overlay that matches nothing: %d %s", r.Code, r.Body)
	}
	if n := opsCount(h); n != ops {
		t.Errorf("%d Operations, want %d: an overlay makes none", n, ops)
	}
}

// The server builds the namespaces Application from its own chart, so the
// addon name of that chart is reserved.
func TestCreateAddonReservedName(t *testing.T) {
	h := newHarness(t)
	r := h.do("POST", "/v1/addons", map[string]any{"name": "system-namespaces", "target_namespace": "default"})
	if r.Code != 422 || !strings.Contains(r.Body.String(), "system-namespaces is built in; set namespaces.chart in the config to change its chart") {
		t.Errorf("reserved name: %d %s", r.Code, r.Body)
	}
	if g := h.do("GET", "/v1/addons/system-namespaces", nil); g.Code != 404 {
		t.Errorf("a refused POST left an addon: %d", g.Code)
	}
	// An old addon of this name, from before the upgrade, can still be
	// deleted, as the upgrade note says.
	storetest.Exec(t, h.store, `INSERT INTO addons (name, target_namespace) VALUES ('system-namespaces', 'default')`)
	if d := h.do("DELETE", "/v1/addons/system-namespaces", nil, "If-Match", `"1"`); d.Code != 204 {
		t.Errorf("delete the old addon: %d %s", d.Code, d.Body)
	}
}
