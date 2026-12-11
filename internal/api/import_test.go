package api_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
)

func importInst(h *harness, token, name string, body map[string]any, hdr ...string) resp {
	h.t.Helper()
	return h.as(token, "POST", "/v1/clusters/c1/instances/"+name+":import", body, hdr...)
}

func importBody() map[string]any {
	return map[string]any{"addon": "a", "version": "0.1.0-legacy", "namespace": "legacy", "values": map[string]any{"replicas": 1}}
}

func auditActions(h *harness, object string) []string {
	h.t.Helper()
	var out []string
	for _, it := range h.do("GET", "/v1/audit?object="+object, nil).json(h.t)["items"].([]any) {
		out = append(out, it.(map[string]any)["action"].(string))
	}
	return out
}

func TestImportCreates(t *testing.T) {
	h := newHarness(t)
	h.ready()
	ops := opsCount(h)
	r := importInst(h, "admin-token", "legacy", importBody())
	if r.Code != 201 || etag(r) == "" {
		t.Fatalf("import: %d %s", r.Code, r.Body)
	}
	b := r.json(t)
	if b["management_mode"] != "IMPORTED" || b["desired"] != true || b["release_name"] != "legacy" ||
		b["addon"] != "a" || b["version"] != "0.1.0-legacy" || b["namespace"] != "legacy" || b["freeform"] != false {
		t.Errorf("instance = %v", b)
	}
	if v := b["values"].(map[string]any); v["replicas"] != float64(1) {
		t.Errorf("values = %v", v)
	}
	if n := opsCount(h); n != ops {
		t.Errorf("operations = %d, want %d (no Operation)", n, ops)
	}
	if a := auditActions(h, "instance/c1/legacy"); len(a) != 1 || a[0] != "import" {
		t.Errorf("audit = %v", a)
	}
	// The GET gives the same row and ETag.
	if g := h.do("GET", "/v1/clusters/c1/instances/legacy", nil); g.Code != 200 || etag(g) != etag(r) {
		t.Errorf("get: %d etag %s vs %s", g.Code, etag(g), etag(r))
	}
	// A given release name is kept.
	body := importBody()
	body["release_name"] = "old-release"
	if r := importInst(h, "admin-token", "other", body); r.Code != 201 || r.json(t)["release_name"] != "old-release" {
		t.Fatalf("with release_name: %d %s", r.Code, r.Body)
	}
	// The reconciler skips IMPORTED rows: after passes that install another
	// instance, there is still no Application for the imported ones.
	h.startReconciler(config.Reconcile{})
	put(h, "a", map[string]any{"addon": "a"})
	eventually(t, 5*time.Second, "c1-a Application", func() bool { _, ok := h.argo.Apps()["c1-a"]; return ok })
	for _, n := range []string{"c1-legacy", "c1-other"} {
		if _, ok := h.argo.Apps()[n]; ok {
			t.Errorf("Application %s exists for an IMPORTED row", n)
		}
	}
	if n := opsCount(h); n != ops+1 {
		t.Errorf("operations = %d, want %d", n, ops+1)
	}
}

func TestImportOverImportedNeedsIfMatch(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := importInst(h, "admin-token", "legacy", importBody())
	body := importBody()
	body["values"] = map[string]any{"name": "x"}
	if r2 := importInst(h, "admin-token", "legacy", body); r2.Code != 428 {
		t.Fatalf("no If-Match: %d %s", r2.Code, r2.Body)
	}
	if r2 := importInst(h, "admin-token", "legacy", body, "If-Match", `"99"`); r2.Code != 412 {
		t.Fatalf("stale If-Match: %d %s", r2.Code, r2.Body)
	}
	r2 := importInst(h, "admin-token", "legacy", body, "If-Match", etag(r))
	if r2.Code != 200 || etag(r2) == etag(r) {
		t.Fatalf("with If-Match: %d %s", r2.Code, r2.Body)
	}
	b := r2.json(t)
	v := b["values"].(map[string]any)
	if len(v) != 1 || v["name"] != "x" || b["management_mode"] != "IMPORTED" {
		t.Errorf("instance = %v", b)
	}
	if a := auditActions(h, "instance/c1/legacy"); len(a) != 2 || a[0] != "import" || a[1] != "import" {
		t.Errorf("audit = %v", a)
	}
	// A create with If-Match is refused, as for PUT.
	if r := importInst(h, "admin-token", "fresh", importBody(), "If-Match", `"1"`); r.Code != 412 {
		t.Errorf("create with If-Match: %d %s", r.Code, r.Body)
	}
}

// uninstalled installs instance name, deletes it, and marks the uninstall
// finished as the reconciler would.
func uninstalled(h *harness, name string) {
	h.t.Helper()
	r := put(h, name, map[string]any{"addon": "a"})
	if d := h.as("ops-token", "DELETE", "/v1/clusters/c1/instances/"+name, nil, "If-Match", etag(r)); d.Code != 202 {
		h.t.Fatalf("delete: %d %s", d.Code, d.Body)
	}
	ctx := context.Background()
	if _, err := h.store.Pool().Exec(ctx, `UPDATE instances SET observed_generation = generation, state = 'DISABLED' WHERE instance = $1`, name); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.store.Pool().Exec(ctx, `UPDATE operations SET state = 'SUCCEEDED', finished_at = now() WHERE instance = $1 AND state = 'RUNNING'`, name); err != nil {
		h.t.Fatal(err)
	}
}

func TestImportOverDisabledManaged(t *testing.T) {
	h := newHarness(t)
	h.ready()
	uninstalled(h, "legacy")
	g := h.do("GET", "/v1/clusters/c1/instances/legacy", nil)
	before := g.json(t)
	ops := opsCount(h)
	if r := importInst(h, "admin-token", "legacy", importBody()); r.Code != 428 {
		t.Fatalf("no If-Match: %d %s", r.Code, r.Body)
	}
	r := importInst(h, "admin-token", "legacy", importBody(), "If-Match", etag(g))
	if r.Code != 200 {
		t.Fatalf("import: %d %s", r.Code, r.Body)
	}
	b := r.json(t)
	if b["management_mode"] != "IMPORTED" || b["desired"] != true || b["release_name"] != "legacy" || b["namespace"] != "legacy" || b["version"] != "0.1.0-legacy" {
		t.Errorf("instance = %v", b)
	}
	// The same row: created_at stays; the generation moves on as for a
	// re-install by PUT.
	if b["created_at"] != before["created_at"] || b["generation"] != before["generation"].(float64)+1 {
		t.Errorf("before %v after %v", before, b)
	}
	if g2 := h.do("GET", "/v1/clusters/c1/instances/legacy", nil); etag(g2) != etag(r) || etag(r) == etag(g) {
		t.Errorf("etag: get %s import %s before %s", etag(g2), etag(r), etag(g))
	}
	if n := opsCount(h); n != ops {
		t.Errorf("operations = %d, want %d", n, ops)
	}
}

func TestImportOverLiveManaged409(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := put(h, "live", map[string]any{"addon": "a"})
	if r2 := importInst(h, "admin-token", "live", importBody(), "If-Match", etag(r)); r2.Code != 409 || !strings.Contains(r2.Body.String(), "instance is managed; uninstall it first") {
		t.Fatalf("enabled: %d %s", r2.Code, r2.Body)
	}
	// Disabled, but the uninstall has not finished yet.
	d := h.as("ops-token", "DELETE", "/v1/clusters/c1/instances/live", nil, "If-Match", etag(r))
	if d.Code != 202 {
		t.Fatalf("delete: %d %s", d.Code, d.Body)
	}
	g := h.do("GET", "/v1/clusters/c1/instances/live", nil)
	if r2 := importInst(h, "admin-token", "live", importBody(), "If-Match", etag(g)); r2.Code != 409 || !strings.Contains(r2.Body.String(), "instance is managed; uninstall it first") {
		t.Fatalf("uninstalling: %d %s", r2.Code, r2.Body)
	}
	if g2 := h.do("GET", "/v1/clusters/c1/instances/live", nil); etag(g2) != etag(g) || g2.json(t)["management_mode"] != "MANAGED" {
		t.Errorf("row changed: %s", g2.Body)
	}
}

func TestImportUnknownAddon422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	body := importBody()
	body["addon"] = "nope"
	if r := importInst(h, "admin-token", "legacy", body); r.Code != 422 || !strings.Contains(r.Body.String(), "nope") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
	for name, change := range map[string]map[string]any{
		"empty version":     {"version": ""},
		"bad namespace":     {"namespace": "Bad_NS"},
		"empty namespace":   {"namespace": ""},
		"bad release name":  {"release_name": "Bad.Name"},
		"long release name": {"release_name": strings.Repeat("r", 54)},
		"reserved instance": nil,
		"bad instance name": nil,
	} {
		b, inst := importBody(), "legacy"
		for k, v := range change {
			b[k] = v
		}
		switch name {
		case "reserved instance":
			inst = "namespaces"
		case "bad instance name":
			inst = "Bad_Name"
		}
		if r := importInst(h, "admin-token", inst, b); r.Code != 422 {
			t.Errorf("%s: code %d %s", name, r.Code, r.Body)
		}
	}
	// 53 characters is the longest Helm release name.
	b := importBody()
	b["release_name"] = strings.Repeat("r", 53)
	if r := importInst(h, "admin-token", "legacy", b); r.Code != 201 {
		t.Errorf("53-char release name: %d %s", r.Code, r.Body)
	}
	if n := len(auditActions(h, "instance/c1/legacy")); n != 1 {
		t.Errorf("audit rows = %d, want 1", n)
	}
}

func TestImportClusterRules(t *testing.T) {
	h := newHarness(t)
	h.ready()
	if r := h.do("POST", "/v1/clusters/nope/instances/legacy:import", importBody()); r.Code != 404 {
		t.Errorf("missing cluster: %d %s", r.Code, r.Body)
	}
	_, _ = h.store.Pool().Exec(context.Background(), `UPDATE clusters SET state = 'ONBOARDING'`)
	if r := importInst(h, "admin-token", "legacy", importBody()); r.Code != 409 {
		t.Errorf("cluster not READY: %d %s", r.Code, r.Body)
	}
}

func TestImportNeedsAdmin(t *testing.T) {
	h := newHarness(t)
	h.ready()
	if r := importInst(h, "ops-token", "legacy", importBody()); r.Code != 403 {
		t.Fatalf("operator: %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/clusters/c1/instances/legacy", nil); r.Code != 404 {
		t.Errorf("row written: %d", r.Code)
	}
}

func TestPutOnImported409(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := importInst(h, "admin-token", "legacy", importBody())
	if r2 := put(h, "legacy", map[string]any{"addon": "a"}, "If-Match", etag(r)); r2.Code != 409 || !strings.Contains(r2.Body.String(), "IMPORTED; adopt first") {
		t.Fatalf("put: %d %s", r2.Code, r2.Body)
	}
	if d := h.as("ops-token", "DELETE", "/v1/clusters/c1/instances/legacy", nil, "If-Match", etag(r)); d.Code != 409 || !strings.Contains(d.Body.String(), "IMPORTED; adopt first") {
		t.Fatalf("delete: %d %s", d.Code, d.Body)
	}
}

// An instance with a release name keeps it through a PUT, and its
// Application uses it.
func TestPutKeepsReleaseName(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := put(h, "a", map[string]any{"addon": "a"})
	if _, err := h.store.Pool().Exec(context.Background(), `UPDATE instances SET release_name = 'legacy', rv = rv + 1 WHERE instance = 'a'`); err != nil {
		t.Fatal(err)
	}
	g := h.do("GET", "/v1/clusters/c1/instances/a", nil)
	r = put(h, "a", map[string]any{"addon": "a", "values": map[string]any{"replicas": 2}}, "If-Match", etag(g))
	if r.Code != 200 || r.json(t)["instance"].(map[string]any)["release_name"] != "legacy" {
		t.Fatalf("put: %d %s", r.Code, r.Body)
	}
	pv := h.as("ops-token", "POST", "/v1/clusters/c1/instances/a:preview", map[string]any{"addon": "a"})
	helm := pv.json(t)["application"].(map[string]any)["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)
	if helm["releaseName"] != "legacy" {
		t.Errorf("preview releaseName = %v", helm["releaseName"])
	}
	h.startReconciler(config.Reconcile{})
	eventually(t, 5*time.Second, "c1-a Application", func() bool { _, ok := h.argo.Apps()["c1-a"]; return ok })
	if rn := h.argo.Apps()["c1-a"].Spec.Source.Helm.ReleaseName; rn != "legacy" {
		t.Errorf("Application releaseName = %q", rn)
	}
}

// TestImportReleaseNameWithDots: Helm takes dot-separated DNS labels of at
// most 53 characters as a release name.
func TestImportReleaseNameWithDots(t *testing.T) {
	h := newHarness(t)
	h.ready()
	for i, ok := range []string{"foo.bar", "a.b-c.d0", strings.Repeat("a", 26) + "." + strings.Repeat("b", 26)} {
		b := importBody()
		b["release_name"] = ok
		if r := importInst(h, "admin-token", "ok"+strconv.Itoa(i), b); r.Code != 201 || r.json(t)["release_name"] != ok {
			t.Errorf("%q: %d %s", ok, r.Code, r.Body)
		}
	}
	for _, bad := range []string{"foo..bar", ".foo", "foo.", "Foo", "foo.-bar", "foo-.bar", "foo_bar", strings.Repeat("a", 27) + "." + strings.Repeat("b", 26)} {
		b := importBody()
		b["release_name"] = bad
		if r := importInst(h, "admin-token", "bad", b); r.Code != 422 {
			t.Errorf("%q: %d %s", bad, r.Code, r.Body)
		}
	}
}
