package api_test

import (
	"context"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// uninstalling installs "a", deletes it, and returns the uninstall op id.
func uninstalling(h *harness) string {
	h.t.Helper()
	ra := put(h, "a", map[string]any{"addon": "a"})
	r := h.as("admin-token", "DELETE", "/v1/clusters/c1/instances/a", nil, "If-Match", etag(ra))
	if r.Code != 202 {
		h.t.Fatalf("delete: %d %s", r.Code, r.Body)
	}
	return r.json(h.t)["id"].(string)
}

func TestPutNewNamespaceDuringUninstall409(t *testing.T) {
	h := newHarness(t)
	h.ready()
	uninstalling(h)
	g := h.do("GET", "/v1/clusters/c1/instances/a", nil)
	r := put(h, "a", map[string]any{"addon": "a", "namespace": "other"}, "If-Match", etag(g))
	if r.Code != 409 || !strings.Contains(r.Body.String(), "uninstall first") {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestPutNewNamespaceAfterUninstallFinished(t *testing.T) {
	h := newHarness(t)
	h.ready()
	id := uninstalling(h)
	ctx := context.Background()
	if err := h.store.SetInstanceStatus(ctx, "c1", "a", store.InstanceStatus{State: store.StateDisabled, ObservedGeneration: 2, Warnings: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.FinishOperation(ctx, id, store.OpSucceeded, "uninstalled"); err != nil {
		t.Fatal(err)
	}
	g := h.do("GET", "/v1/clusters/c1/instances/a", nil)
	r := put(h, "a", map[string]any{"addon": "a", "namespace": "other"}, "If-Match", etag(g))
	if r.Code != 200 || r.json(t)["instance"].(map[string]any)["namespace"] != "other" {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

func TestDeleteRetriesFailedUninstall(t *testing.T) {
	h := newHarness(t)
	h.ready()
	id := uninstalling(h)
	if err := h.store.FinishOperation(context.Background(), id, store.OpFailed, "timed out"); err != nil {
		t.Fatal(err)
	}
	g := h.do("GET", "/v1/clusters/c1/instances/a", nil)
	r := h.as("admin-token", "DELETE", "/v1/clusters/c1/instances/a", nil, "If-Match", etag(g))
	if r.Code != 202 || r.json(t)["kind"] != "uninstall" || r.json(t)["id"] == id || r.json(t)["target_generation"] != float64(2) {
		t.Fatalf("code %d %s", r.Code, r.Body)
	}
}

// Onboarding reads the Kubernetes version, so a version with a k8s range
// can be installed on a fresh cluster before ArgoCD reports one.
func TestOnboardRecordsK8sVersion(t *testing.T) {
	h := newHarness(t)
	*h.kubeVersion = "1.31"
	h.ready()
	if v := h.do("GET", "/v1/clusters/c1", nil).json(t)["k8s_version"]; v != "1.31" {
		t.Fatalf("k8s_version = %v", v)
	}
	if r := put(h, "a", map[string]any{"addon": "a", "version": "2.0.0"}); r.Code != 201 {
		t.Fatalf("install with k8s range: %d %s", r.Code, r.Body)
	}
}

// A version that instances run is frozen: changing what it installs would
// rewrite every Application with no Operation. Status and the k8s range can
// still change.
func TestPatchInUseVersion(t *testing.T) {
	h := newHarness(t)
	h.ready()
	put(h, "a", map[string]any{"addon": "a"})
	path := "/v1/addons/a/versions/1.0.0"
	for _, body := range []map[string]any{
		{"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "a", "target_revision": "1.0.1"}},
		{"default_values": map[string]any{"replicas": 3}},
		{"values_schema": map[string]any{"type": "object"}},
		{"argocd": map[string]any{"sync_wave": 5}},
	} {
		g := h.do("GET", path, nil)
		if r := h.do("PATCH", path, body, "If-Match", etag(g)); r.Code != 409 || !strings.Contains(r.Body.String(), "new version") {
			t.Errorf("PATCH %v: %d %s", body, r.Code, r.Body)
		}
	}
	g := h.do("GET", path, nil)
	if r := h.do("PATCH", path, map[string]any{"k8s_max": "1.40", "status": "default"}, "If-Match", etag(g)); r.Code != 200 {
		t.Errorf("PATCH status/k8s_max: %d %s", r.Code, r.Body)
	}
	// An unused version can still change.
	g = h.do("GET", "/v1/addons/a/versions/2.0.0", nil)
	if r := h.do("PATCH", "/v1/addons/a/versions/2.0.0", map[string]any{"default_values": map[string]any{"replicas": 3}}, "If-Match", etag(g)); r.Code != 200 {
		t.Errorf("PATCH unused version: %d %s", r.Code, r.Body)
	}
}

func TestPatchInUseAddonType409(t *testing.T) {
	h := newHarness(t)
	h.ready()
	put(h, "a", map[string]any{"addon": "a"})
	g := h.do("GET", "/v1/addons/a", nil)
	if r := h.do("PATCH", "/v1/addons/a", map[string]any{"type": "other-driver"}, "If-Match", etag(g)); r.Code != 409 {
		t.Fatalf("PATCH type: %d %s", r.Code, r.Body)
	}
	g = h.do("GET", "/v1/addons/a", nil)
	if r := h.do("PATCH", "/v1/addons/a", map[string]any{"category": "infra"}, "If-Match", etag(g)); r.Code != 200 {
		t.Fatalf("PATCH category: %d %s", r.Code, r.Body)
	}
}
