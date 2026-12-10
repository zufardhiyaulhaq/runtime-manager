package api_test

import (
	"context"
	"strings"
	"testing"
)

// catalog seeds: addon "a" (versions 1.0.0 default, 0.9.0 deprecated, 2.0.0
// needing k8s >= 1.30) with a schema, and addon "b" that depends on "a".
func (h *harness) catalog() {
	h.t.Helper()
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"replicas": map[string]any{"type": "integer"},
		"name":     map[string]any{"type": "string"},
		"region":   map[string]any{"type": "string"},
	}}
	art := func(v string) map[string]any {
		return map[string]any{"repo_url": "https://charts.example.com", "chart": "a", "target_revision": v}
	}
	for _, req := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/addons", map[string]any{"name": "a", "target_namespace": "a-ns"}},
		{"/v1/addons", map[string]any{"name": "b", "target_namespace": "b-ns", "depends_on": []string{"a"}}},
		{"/v1/addons", map[string]any{"name": "free", "target_namespace": "free", "allow_freeform_values": true}},
		{"/v1/addons/a/versions", map[string]any{"version": "1.0.0", "artifact": art("1.0.0"), "status": "default", "values_schema": schema,
			"default_values":   map[string]any{"replicas": 1, "name": "{{ .Cluster.Name }}-{{ .Instance }}"},
			"requires_secrets": []map[string]any{{"name": "a-creds", "namespace": "a-ns"}}}},
		{"/v1/addons/a/versions", map[string]any{"version": "0.9.0", "artifact": art("0.9.0"), "status": "deprecated"}},
		{"/v1/addons/a/versions", map[string]any{"version": "2.0.0", "artifact": art("2.0.0"), "k8s_min": "1.30", "values_schema": schema}},
		{"/v1/addons/b/versions", map[string]any{"version": "1.0.0", "artifact": art("1.0.0"), "status": "default"}},
		{"/v1/addons/free/versions", map[string]any{"version": "1.0.0", "artifact": art("1.0.0"), "status": "default", "values_schema": schema}},
		{"/v1/addons/a/overlays", map[string]any{"name": "prod", "selector": "env=prod", "priority": 10, "values": map[string]any{"region": "r1"}}},
	} {
		if r := h.do("POST", req.path, req.body); r.Code != 201 {
			h.t.Fatalf("seed %s: %d %s", req.path, r.Code, r.Body)
		}
	}
}

func (h *harness) ready() {
	h.t.Helper()
	h.seedArgoCD("a1")
	h.catalog()
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		h.t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
}

func put(h *harness, name string, body map[string]any, hdr ...string) resp {
	h.t.Helper()
	return h.as("ops-token", "PUT", "/v1/clusters/c1/instances/"+name, body, hdr...)
}

func opsCount(h *harness) int {
	var n int
	_ = h.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM operations`).Scan(&n)
	return n
}

func TestPutCreatesInstanceAndOperation(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := put(h, "a", map[string]any{"addon": "a"})
	if r.Code != 201 {
		t.Fatalf("put: %d %s", r.Code, r.Body)
	}
	b := r.json(t)
	inst, op := b["instance"].(map[string]any), b["operation"].(map[string]any)
	if inst["generation"] != float64(1) || inst["version"] != "1.0.0" || inst["namespace"] != "a-ns" {
		t.Errorf("instance = %v", inst)
	}
	if op["kind"] != "install" || op["state"] != "RUNNING" || op["target_generation"] != float64(1) || op["actor"] != "token:ops" {
		t.Errorf("operation = %v", op)
	}
	a := h.do("GET", "/v1/audit?object=instance/c1/a", nil)
	if n := len(a.json(t)["items"].([]any)); n != 1 {
		t.Errorf("audit rows = %d", n)
	}
	if g := h.do("GET", "/v1/operations/"+op["id"].(string), nil); g.Code != 200 {
		t.Errorf("get operation: %d", g.Code)
	}
}

func TestPutSameSpecNoNewGeneration(t *testing.T) {
	h := newHarness(t)
	h.ready()
	body := map[string]any{"addon": "a", "values": map[string]any{"replicas": 2}}
	r := put(h, "a", body)
	r = put(h, "a", body, "If-Match", etag(r))
	if r.Code != 200 {
		t.Fatalf("second put: %d %s", r.Code, r.Body)
	}
	b := r.json(t)
	if b["operation"] != nil || b["instance"].(map[string]any)["generation"] != float64(1) || opsCount(h) != 1 {
		t.Errorf("body %v ops %d", b, opsCount(h))
	}
}

func TestPutChangingNamespace409(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := put(h, "a", map[string]any{"addon": "a"})
	r = put(h, "a", map[string]any{"addon": "a", "namespace": "other"}, "If-Match", etag(r))
	if r.Code != 409 || !strings.Contains(r.Body.String(), "uninstall first") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestPutChangingAddon409(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := put(h, "x", map[string]any{"addon": "a"})
	r = put(h, "x", map[string]any{"addon": "free", "namespace": "a-ns"}, "If-Match", etag(r))
	if r.Code != 409 || !strings.Contains(r.Body.String(), "uninstall first") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestPutDefaultVersionWhenOmitted(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := put(h, "a", map[string]any{"addon": "a"})
	if r.json(t)["instance"].(map[string]any)["version"] != "1.0.0" {
		t.Errorf("body %s", r.Body)
	}
}

func TestPutDeprecatedVersion422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	if r := put(h, "a", map[string]any{"addon": "a", "version": "0.9.0"}); r.Code != 422 || !strings.Contains(r.Body.String(), "deprecated") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestPutUnknownK8sWithRange422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	if r := put(h, "a", map[string]any{"addon": "a", "version": "2.0.0"}); r.Code != 422 || !strings.Contains(r.Body.String(), "Kubernetes version") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestPutOutsideK8sRange422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	_ = h.store.SetK8sVersion(context.Background(), "c1", "v1.28.3")
	if r := put(h, "a", map[string]any{"addon": "a", "version": "2.0.0"}); r.Code != 422 || !strings.Contains(r.Body.String(), "1.30") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
	_ = h.store.SetK8sVersion(context.Background(), "c1", "v1.31.0")
	if r := put(h, "a", map[string]any{"addon": "a", "version": "2.0.0"}); r.Code != 201 {
		t.Fatalf("in range: %d %s", r.Code, r.Body)
	}
}

func TestPutMissingDependency422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	if r := put(h, "b", map[string]any{"addon": "b"}); r.Code != 422 || !strings.Contains(r.Body.String(), `depends on \"a\"`) {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
	put(h, "a", map[string]any{"addon": "a"})
	if r := put(h, "b", map[string]any{"addon": "b"}); r.Code != 201 {
		t.Fatalf("with dependency: %d %s", r.Code, r.Body)
	}
}

func TestPutFreeformOperator422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	if r := put(h, "a", map[string]any{"addon": "a", "values": map[string]any{"extra": 1}}); r.Code != 422 || !strings.Contains(r.Body.String(), "extra") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestPutFreeformAdminSetsFlag(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := h.do("PUT", "/v1/clusters/c1/instances/a", map[string]any{"addon": "a", "values": map[string]any{"extra": 1}})
	if r.Code != 201 || r.json(t)["instance"].(map[string]any)["freeform"] != true {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestPutFreeformAddonFlag(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := put(h, "free", map[string]any{"addon": "free", "values": map[string]any{"extra": 1}})
	if r.Code != 201 || r.json(t)["instance"].(map[string]any)["freeform"] != true {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestPutSchemaViolation422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	if r := put(h, "a", map[string]any{"addon": "a", "values": map[string]any{"replicas": "two"}}); r.Code != 422 || !strings.Contains(r.Body.String(), "/replicas") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestPutSupersedesRunning(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r1 := put(h, "a", map[string]any{"addon": "a"})
	op1 := r1.json(t)["operation"].(map[string]any)["id"].(string)
	r2 := put(h, "a", map[string]any{"addon": "a", "values": map[string]any{"replicas": 3}}, "If-Match", etag(r1))
	b := r2.json(t)
	if r2.Code != 200 || b["instance"].(map[string]any)["generation"] != float64(2) || b["operation"].(map[string]any)["kind"] != "update" {
		t.Fatalf("second: %d %s", r2.Code, r2.Body)
	}
	if s := h.do("GET", "/v1/operations/"+op1, nil).json(t)["state"]; s != "SUPERSEDED" {
		t.Errorf("first op state = %v", s)
	}
	if n := len(h.do("GET", "/v1/operations?cluster=c1&state=RUNNING", nil).json(t)["items"].([]any)); n != 1 {
		t.Errorf("running ops = %d", n)
	}
}

func TestPutClusterNotReady409(t *testing.T) {
	h := newHarness(t)
	h.ready()
	_, _ = h.store.Pool().Exec(context.Background(), `UPDATE clusters SET state = 'ONBOARDING'`)
	if r := put(h, "a", map[string]any{"addon": "a"}); r.Code != 409 {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestPutWithoutIfMatchOnExisting428(t *testing.T) {
	h := newHarness(t)
	h.ready()
	put(h, "a", map[string]any{"addon": "a"})
	if r := put(h, "a", map[string]any{"addon": "a", "values": map[string]any{"replicas": 2}}); r.Code != 428 {
		t.Fatalf("code %d", r.Code)
	}
	if r := put(h, "a", map[string]any{"addon": "a", "values": map[string]any{"replicas": 2}}, "If-Match", `"99"`); r.Code != 412 {
		t.Fatalf("stale: %d", r.Code)
	}
}

func TestPutAppNameOver63_422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	if r := put(h, strings.Repeat("x", 61), map[string]any{"addon": "a"}); r.Code != 422 || !strings.Contains(r.Body.String(), "63") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestDeleteRefusedWhileDependent409(t *testing.T) {
	h := newHarness(t)
	h.ready()
	ra := put(h, "a", map[string]any{"addon": "a"})
	put(h, "b", map[string]any{"addon": "b"})
	if r := h.as("ops-token", "DELETE", "/v1/clusters/c1/instances/a", nil, "If-Match", etag(ra)); r.Code != 409 || !strings.Contains(r.Body.String(), "b") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestDeleteCreatesUninstall(t *testing.T) {
	h := newHarness(t)
	h.ready()
	ra := put(h, "a", map[string]any{"addon": "a"})
	r := h.as("ops-token", "DELETE", "/v1/clusters/c1/instances/a", nil, "If-Match", etag(ra))
	if r.Code != 202 || r.json(t)["kind"] != "uninstall" || r.json(t)["state"] != "RUNNING" {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
	g := h.do("GET", "/v1/clusters/c1/instances/a", nil).json(t)
	if g["desired"] != false || g["generation"] != float64(2) {
		t.Errorf("instance = %v", g)
	}
	if r := h.as("ops-token", "DELETE", "/v1/clusters/c1/instances/a", nil); r.Code != 428 {
		t.Errorf("no If-Match: %d", r.Code)
	}
}

func TestPreviewWritesNothing(t *testing.T) {
	h := newHarness(t)
	h.ready()
	var auditBefore int
	_ = h.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM audit_log`).Scan(&auditBefore)
	r := h.as("ops-token", "POST", "/v1/clusters/c1/instances/a:preview", map[string]any{"addon": "a", "values": map[string]any{"replicas": 2}})
	if r.Code != 200 {
		t.Fatalf("preview: %d %s", r.Code, r.Body)
	}
	b := r.json(t)
	v := b["values"].(map[string]any)
	if v["replicas"] != float64(2) || v["name"] != "c1-a" || v["region"] != "r1" {
		t.Errorf("values = %v", v)
	}
	app := b["application"].(map[string]any)
	if app["metadata"].(map[string]any)["name"] != "c1-a" || app["spec"].(map[string]any)["destination"].(map[string]any)["name"] != "c1" {
		t.Errorf("application = %v", app)
	}
	if s := b["required_secrets"].([]any); len(s) != 1 || s[0].(map[string]any)["name"] != "a-creds" {
		t.Errorf("required_secrets = %v", s)
	}
	var auditAfter, inst int
	_ = h.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM audit_log`).Scan(&auditAfter)
	_ = h.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM instances`).Scan(&inst)
	if auditAfter != auditBefore || inst != 0 || opsCount(h) != 0 {
		t.Errorf("preview wrote: audit %d→%d instances %d ops %d", auditBefore, auditAfter, inst, opsCount(h))
	}
}

func TestListInstancesAndOperations(t *testing.T) {
	h := newHarness(t)
	h.ready()
	put(h, "a", map[string]any{"addon": "a"})
	if n := len(h.do("GET", "/v1/clusters/c1/instances", nil).json(t)["items"].([]any)); n != 1 {
		t.Errorf("instances = %d", n)
	}
	if n := len(h.do("GET", "/v1/operations?cluster=c2", nil).json(t)["items"].([]any)); n != 0 {
		t.Errorf("ops on c2 = %d", n)
	}
	if r := h.do("GET", "/v1/operations/not-a-uuid", nil); r.Code != 404 {
		t.Errorf("bad id: %d", r.Code)
	}
}
