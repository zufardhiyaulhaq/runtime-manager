package api_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func putNS(h *harness, name string, body map[string]any, hdr ...string) resp {
	h.t.Helper()
	return h.as("ops-token", "PUT", "/v1/clusters/c1/namespaces/"+name, body, hdr...)
}

func TestNamespacePutCreateUpdate(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := putNS(h, "team-a", map[string]any{"labels": map[string]any{"team": "a"}})
	if r.Code != 201 {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	b := r.json(t)
	if b["name"] != "team-a" || b["cluster"] != "c1" || b["desired"] != true || b["labels"].(map[string]any)["team"] != "a" {
		t.Errorf("namespace = %v", b)
	}
	tag := etag(r)
	if tag == "" {
		t.Fatal("no ETag")
	}
	if r := putNS(h, "team-a", map[string]any{"labels": map[string]any{"team": "b"}}); r.Code != 428 {
		t.Errorf("update without If-Match: %d %s", r.Code, r.Body)
	}
	if r := putNS(h, "team-a", map[string]any{"labels": map[string]any{"team": "b"}}, "If-Match", `"99"`); r.Code != 412 {
		t.Errorf("update with a stale ETag: %d %s", r.Code, r.Body)
	}
	r = putNS(h, "team-a", map[string]any{"labels": map[string]any{"team": "b"}, "annotations": map[string]any{"note": "x"}}, "If-Match", tag)
	if r.Code != 200 {
		t.Fatalf("update: %d %s", r.Code, r.Body)
	}
	if etag(r) == tag || r.json(t)["labels"].(map[string]any)["team"] != "b" {
		t.Errorf("update body %s etag %s", r.Body, etag(r))
	}
	if r := putNS(h, "team-a", map[string]any{}, "If-Match", etag(r)); r.Code != 200 {
		t.Errorf("clear labels: %d %s", r.Code, r.Body)
	}
	if r := h.as("ops-token", "PUT", "/v1/clusters/c1/namespaces/team-new", map[string]any{}, "If-Match", `"1"`); r.Code != 412 {
		t.Errorf("create with If-Match: %d %s", r.Code, r.Body)
	}
	if r := h.as("viewer-token", "PUT", "/v1/clusters/c1/namespaces/team-v", map[string]any{}); r.Code != 403 {
		t.Errorf("viewer write: %d", r.Code)
	}
	if r := h.as("viewer-token", "GET", "/v1/clusters/c1/namespaces", nil); r.Code != 200 || len(r.json(t)["items"].([]any)) != 1 {
		t.Errorf("viewer list: %d %s", r.Code, r.Body)
	}
	if n := h.do("GET", "/v1/audit?object=namespace/c1/team-a", nil); len(n.json(t)["items"].([]any)) != 3 {
		t.Errorf("audit rows: %s", n.Body)
	}
}

func TestNamespaceNameMustBeDNSLabel(t *testing.T) {
	h := newHarness(t)
	h.ready()
	for _, name := range []string{"Team", "a_b", "-a", "a-", "dot.ted", "x1234567890123456789012345678901234567890123456789012345678901234"} {
		if r := putNS(h, name, map[string]any{}); r.Code != 422 {
			t.Errorf("name %q: %d %s", name, r.Code, r.Body)
		}
	}
}

func TestNamespaceDeleteKeepsRow(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := putNS(h, "team-a", map[string]any{})
	if d := h.as("ops-token", "DELETE", "/v1/clusters/c1/namespaces/team-a", nil); d.Code != 428 {
		t.Errorf("delete without If-Match: %d", d.Code)
	}
	d := h.as("ops-token", "DELETE", "/v1/clusters/c1/namespaces/team-a", nil, "If-Match", etag(r))
	if d.Code != 204 {
		t.Fatalf("delete: %d %s", d.Code, d.Body)
	}
	g := h.do("GET", "/v1/clusters/c1/namespaces/team-a", nil)
	if g.Code != 200 || g.json(t)["desired"] != false {
		t.Fatalf("get after delete: %d %s", g.Code, g.Body)
	}
	if h.do("GET", "/v1/clusters/c1/namespaces/nope", nil).Code != 404 {
		t.Error("missing namespace is not 404")
	}
	// A PUT with the new ETag brings it back.
	if r := putNS(h, "team-a", map[string]any{}, "If-Match", etag(g)); r.Code != 200 || r.json(t)["desired"] != true {
		t.Errorf("re-put: %d %s", r.Code, r.Body)
	}
}

// The server builds the namespaces Application from its built-in chart, so
// no catalog addon is needed.
func TestNamespacePutNoCatalogAddon(t *testing.T) {
	h := newHarness(t)
	h.ready()
	if r := putNS(h, "team-a", map[string]any{}); r.Code != 201 {
		t.Errorf("put with no catalog addon: %d %s", r.Code, r.Body)
	}
}

// A new namespace may not take a name that the cluster or its ArgoCD uses.
func TestNamespacePutProtectedNames(t *testing.T) {
	h := newHarness(t)
	h.ready()
	// The ArgoCD namespace comes from the cluster's ArgoCD instance, not
	// from a fixed list.
	storetest.Exec(t, h.store, `UPDATE argocd_instances SET namespace = 'gitops' WHERE name = 'a1'`)
	for _, name := range []string{"kube-system", "kube-public", "kube-node-lease", "default", "gitops"} {
		r := putNS(h, name, map[string]any{})
		if r.Code != 422 || !strings.Contains(r.Body.String(), name) {
			t.Errorf("%s: %d %s, want 422 that names it", name, r.Code, r.Body)
		}
		if g := h.do("GET", "/v1/clusters/c1/namespaces/"+name, nil); g.Code != 404 {
			t.Errorf("%s: a refused PUT left a row: %d", name, g.Code)
		}
	}
	if r := putNS(h, "argocd", map[string]any{}); r.Code != 201 {
		t.Errorf("argocd is not this cluster's ArgoCD namespace: %d %s", r.Code, r.Body)
	}
	if r := h.as("ops-token", "PUT", "/v1/clusters/zz/namespaces/default", map[string]any{}); r.Code != 404 || !strings.Contains(r.Body.String(), "cluster zz does not exist") {
		t.Errorf("protected name on a missing cluster: %d %s", r.Code, r.Body)
	}
}

// A protected name that is already managed stays editable; only a new one is
// refused.
func TestNamespacePutProtectedExistingRowEditable(t *testing.T) {
	h := newHarness(t)
	h.ready()
	storetest.Exec(t, h.store, `INSERT INTO namespaces (cluster, name, desired) VALUES ('c1', 'default', true)`)
	cur := h.do("GET", "/v1/clusters/c1/namespaces/default", nil)
	if cur.Code != 200 {
		t.Fatalf("get: %d %s", cur.Code, cur.Body)
	}
	r := putNS(h, "default", map[string]any{"labels": map[string]any{"team": "a"}}, "If-Match", etag(cur))
	if r.Code != 200 || r.json(t)["labels"].(map[string]any)["team"] != "a" {
		t.Errorf("edit an existing protected row: %d %s", r.Code, r.Body)
	}
}

func TestNamespaceWriteNeedsReadyCluster(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := putNS(h, "team-a", map[string]any{})
	if _, err := h.store.Pool().Exec(context.Background(), `UPDATE clusters SET state = 'OFFBOARDING' WHERE name = 'c1'`); err != nil {
		t.Fatal(err)
	}
	if p := putNS(h, "team-b", map[string]any{}); p.Code != 409 {
		t.Errorf("put on OFFBOARDING: %d %s", p.Code, p.Body)
	}
	if d := h.as("ops-token", "DELETE", "/v1/clusters/c1/namespaces/team-a", nil, "If-Match", etag(r)); d.Code != 409 {
		t.Errorf("delete on OFFBOARDING: %d %s", d.Code, d.Body)
	}
	if p := h.as("ops-token", "PUT", "/v1/clusters/zz/namespaces/team-b", map[string]any{}); p.Code != 404 {
		t.Errorf("put on a missing cluster: %d %s", p.Code, p.Body)
	}
}

func TestNamespacesApplication(t *testing.T) {
	h := newHarness(t)
	h.ready()
	putNS(h, "team-b", map[string]any{"labels": map[string]any{"x": "1"}})
	ra := putNS(h, "team-a", map[string]any{"annotations": map[string]any{"note": "n"}})
	h.startReconciler(config.Reconcile{})
	names := func() []string {
		app, ok := h.argo.Apps()["c1-namespaces"]
		if !ok || app.Spec.Source.Helm == nil {
			return nil
		}
		var out []string
		list, _ := app.Spec.Source.Helm.ValuesObject["namespaces"].([]any)
		for _, e := range list {
			out = append(out, e.(map[string]any)["name"].(string))
		}
		return out
	}
	eventually(h.t, 5*time.Second, "app c1-namespaces with 2 entries", func() bool { return len(names()) == 2 })
	if got := names(); got[0] != "team-a" || got[1] != "team-b" {
		t.Errorf("order = %v", got)
	}
	app := h.argo.Apps()["c1-namespaces"]
	if app.Spec.Project != "addons-c1" || app.Spec.Destination.Name != "c1" || app.Spec.Destination.Namespace != "default" || app.Spec.Source.Chart != "system-namespaces" {
		t.Errorf("app spec = %+v", app.Spec)
	}
	first := app.Spec.Source.Helm.ValuesObject["namespaces"].([]any)[0].(map[string]any)
	if first["annotations"].(map[string]any)["note"] != "n" {
		t.Errorf("entry = %v", first)
	}
	if d := h.as("ops-token", "DELETE", "/v1/clusters/c1/namespaces/team-b", nil, "If-Match", etag(h.do("GET", "/v1/clusters/c1/namespaces/team-b", nil))); d.Code != 204 {
		t.Fatalf("delete: %d %s", d.Code, d.Body)
	}
	eventually(h.t, 5*time.Second, "team-b gone from values", func() bool { n := names(); return len(n) == 1 && n[0] == "team-a" })
	_ = ra
	// The Application is never deleted by the service.
	if len(h.argo.Deletes()) != 0 {
		t.Errorf("deletes = %v", h.argo.Deletes())
	}
}

func TestReservedInstanceName422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := put(h, "namespaces", map[string]any{"addon": "a"})
	if r.Code != 422 || !strings.Contains(r.Body.String(), "instance name namespaces is reserved") {
		t.Errorf("reserved: %d %s", r.Code, r.Body)
	}
	if r := h.as("ops-token", "POST", "/v1/clusters/c1/instances/namespaces:preview", map[string]any{"addon": "a"}); r.Code != 422 {
		t.Errorf("preview reserved: %d %s", r.Code, r.Body)
	}
}

func TestNamespaceReservedAnnotations422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	for _, key := range []string{"argocd.argoproj.io/hook", "argocd.argoproj.io/hook-delete-policy", "helm.sh/hook", "helm.sh/resource-policy"} {
		r := putNS(h, "team-a", map[string]any{"annotations": map[string]any{"ok": "1", key: "x"}})
		if r.Code != 422 || !strings.Contains(r.Body.String(), key) || !strings.Contains(r.Body.String(), "reserved") {
			t.Errorf("key %s: %d %s", key, r.Code, r.Body)
		}
	}
	if r := h.do("GET", "/v1/clusters/c1/namespaces/team-a", nil); r.Code != 404 {
		t.Errorf("a refused PUT left a row: %d", r.Code)
	}
	if r := putNS(h, "team-a", map[string]any{"annotations": map[string]any{"example.com/argocd": "1"}}); r.Code != 201 {
		t.Errorf("a harmless annotation: %d %s", r.Code, r.Body)
	}
}

// One bad label or annotation would break the sync of every namespace on
// the cluster, so its syntax is checked at PUT.
func TestNamespaceLabelSyntax422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	bad := []map[string]any{
		{"labels": map[string]any{"bad key!": "x"}},
		{"labels": map[string]any{"team": "has space"}},
		{"labels": map[string]any{"team": strings.Repeat("a", 64)}},
		{"labels": map[string]any{"-team": "x"}},
		{"annotations": map[string]any{"bad key!": "x"}},
		{"annotations": map[string]any{"example.com/": "x"}},
	}
	for _, body := range bad {
		if r := putNS(h, "team-a", body); r.Code != 422 {
			t.Errorf("%v: %d %s, want 422", body, r.Code, r.Body)
		}
	}
	if r := h.do("GET", "/v1/clusters/c1/namespaces/team-a", nil); r.Code != 404 {
		t.Errorf("a refused PUT left a row: %d", r.Code)
	}
	good := map[string]any{
		"labels":      map[string]any{"example.com/team": "a-b.c_d", "empty": ""},
		"annotations": map[string]any{"example.com/note": "any text, with spaces: ok"},
	}
	if r := putNS(h, "team-a", good); r.Code != 201 {
		t.Errorf("good body: %d %s", r.Code, r.Body)
	}
}
