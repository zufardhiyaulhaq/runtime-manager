package api_test

import (
	"strings"
	"testing"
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
