package api_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

var validVersion = map[string]any{
	"version":  "2.0.0",
	"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "g", "target_revision": "2.0.0"},
}

// seedGitAddon makes an addon that a catalog source owns, with one version
// and one overlay, the way a sync leaves them.
func seedGitAddon(t *testing.T, h *harness, name, source string) {
	t.Helper()
	err := h.store.InTx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.CreateAddon(store.Addon{Name: name, TargetNamespace: name, Source: source}); err != nil {
			return err
		}
		if _, err := tx.CreateAddonVersion(store.AddonVersion{Addon: name, Version: "1.0.0",
			Artifact: store.Artifact{RepoURL: "https://charts.example.com", Chart: name, TargetRevision: "1.0.0"}}); err != nil {
			return err
		}
		_, err := tx.CreateOverlay(store.Overlay{Addon: name, Name: "prod", Selector: "env=prod", Source: source})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCatalogWriteToGitAddonIs409(t *testing.T) {
	h := newHarness(t)
	seedGitAddon(t, h, "g", "team-git")
	want := "addon g is owned by catalog source team-git; change it in git"
	one := `"1"`
	cases := []struct {
		name, method, path string
		body               any
		match              bool
	}{
		{"patch addon", "PATCH", "/v1/addons/g", map[string]any{"category": "x"}, true},
		{"delete addon", "DELETE", "/v1/addons/g", nil, true},
		{"create version", "POST", "/v1/addons/g/versions", validVersion, false},
		{"patch version", "PATCH", "/v1/addons/g/versions/1.0.0", map[string]any{"status": "deprecated"}, true},
		{"delete version", "DELETE", "/v1/addons/g/versions/1.0.0", nil, true},
		{"create overlay", "POST", "/v1/addons/g/overlays", map[string]any{"name": "dev", "selector": "env=dev"}, false},
		{"patch overlay", "PATCH", "/v1/addons/g/overlays/prod", map[string]any{"priority": 3}, true},
		{"delete overlay", "DELETE", "/v1/addons/g/overlays/prod", nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var hdr []string
			if c.match {
				hdr = []string{"If-Match", one}
			}
			r := h.do(c.method, c.path, c.body, hdr...)
			if r.Code != 409 || r.json(t)["detail"] != want {
				t.Fatalf("%s %s: %d %s", c.method, c.path, r.Code, r.Body)
			}
		})
	}
	// Nothing changed.
	if r := h.do("GET", "/v1/addons/g", nil); r.Code != 200 || etag(r) != `"1"` || r.json(t)["category"] != "" {
		t.Fatalf("addon changed: %d %q %s", r.Code, etag(r), r.Body)
	}
	if r := h.do("GET", "/v1/addons/g/versions/1.0.0", nil); r.Code != 200 {
		t.Fatalf("version gone: %d", r.Code)
	}
	if r := h.do("GET", "/v1/addons/g/overlays/prod", nil); r.Code != 200 {
		t.Fatalf("overlay gone: %d", r.Code)
	}
}

// The order of answers is: 404, 409 (owned elsewhere), 412 (stale rv),
// 422 (invalid body).
func TestCatalogWriteOrder(t *testing.T) {
	h := newHarness(t)
	seedGitAddon(t, h, "g", "team-git")
	// A stale If-Match and an owned addon: 409 wins over 412.
	if r := h.do("PATCH", "/v1/addons/g", map[string]any{"category": "x"}, "If-Match", `"99"`); r.Code != 409 {
		t.Errorf("stale + owned: %d %s, want 409", r.Code, r.Body)
	}
	// An invalid body and an owned addon: 409 wins over 422.
	if r := h.do("POST", "/v1/addons/g/overlays", map[string]any{"name": "Bad_Name", "selector": "env=dev"}); r.Code != 409 {
		t.Errorf("invalid + owned: %d %s, want 409", r.Code, r.Body)
	}
	// An unknown addon is 404 first, even with an invalid body.
	if r := h.do("POST", "/v1/addons/nope/overlays", map[string]any{"name": "Bad_Name"}); r.Code != 404 {
		t.Errorf("unknown addon: %d %s, want 404", r.Code, r.Body)
	}
	if r := h.do("PATCH", "/v1/addons/nope", map[string]any{"category": "x"}, "If-Match", `"1"`); r.Code != 404 {
		t.Errorf("unknown addon patch: %d, want 404", r.Code)
	}
	// An API addon: 412 wins over 422.
	h.do("POST", "/v1/addons", map[string]any{"name": "a", "target_namespace": "a"})
	h.do("PATCH", "/v1/addons/a", map[string]any{"category": "x"}, "If-Match", `"1"`)
	if r := h.do("PATCH", "/v1/addons/a", map[string]any{"target_namespace": "Bad_NS"}, "If-Match", `"1"`); r.Code != 412 {
		t.Errorf("stale + invalid: %d %s, want 412", r.Code, r.Body)
	}
	if r := h.do("PATCH", "/v1/addons/a", map[string]any{"target_namespace": "Bad_NS"}, "If-Match", `"2"`); r.Code != 422 {
		t.Errorf("invalid: %d %s, want 422", r.Code, r.Body)
	}
}

// Every invalid case the API refuses also fails the pure check, with the
// same title and detail. The git sync calls the pure checks.
func TestCheckFunctionsMatchAPI(t *testing.T) {
	h := newHarness(t)
	h.do("POST", "/v1/addons", map[string]any{"name": "a", "target_namespace": "a"})
	art := map[string]any{"repo_url": "https://charts.example.com", "chart": "a", "target_revision": "1"}
	schema := map[string]any{"type": "object", "properties": map[string]any{"replicas": map[string]any{"type": "integer"}}}
	cases := []struct {
		name, path string
		body       map[string]any
		check      func(raw []byte) error
	}{
		{"addon name", "/v1/addons", map[string]any{"name": "Bad_Name", "target_namespace": "a"}, addonCheck},
		{"addon name too long", "/v1/addons", map[string]any{"name": "a0123456789012345678901234567890123456789012345678901234567890123", "target_namespace": "a"}, addonCheck},
		{"addon namespace", "/v1/addons", map[string]any{"name": "b", "target_namespace": "Bad NS"}, addonCheck},
		{"addon no namespace", "/v1/addons", map[string]any{"name": "b"}, addonCheck},
		{"addon selector", "/v1/addons", map[string]any{"name": "b", "target_namespace": "b", "install_selector": "env in ("}, addonCheck},
		{"addon type", "/v1/addons", map[string]any{"name": "b", "target_namespace": "b", "type": "kustomize"}, addonCheck},
		{"version required", "/v1/addons/a/versions", map[string]any{"version": "1"}, versionCheck},
		{"version status", "/v1/addons/a/versions", map[string]any{"version": "1", "artifact": art, "status": "nope"}, versionCheck},
		{"version schema", "/v1/addons/a/versions", map[string]any{"version": "1", "artifact": art, "values_schema": map[string]any{"type": 5}}, versionCheck},
		{"version defaults", "/v1/addons/a/versions", map[string]any{"version": "1", "artifact": art, "values_schema": schema, "default_values": map[string]any{"replicas": "two"}}, versionCheck},
		{"overlay name", "/v1/addons/a/overlays", map[string]any{"name": "Bad_Name", "selector": "env=dev"}, overlayCheck},
		{"overlay selector", "/v1/addons/a/overlays", map[string]any{"name": "dev", "selector": "env in ("}, overlayCheck},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := h.do("POST", c.path, c.body)
			if r.Code != 422 {
				t.Fatalf("api: %d %s, want 422", r.Code, r.Body)
			}
			raw, _ := json.Marshal(c.body)
			err := c.check(raw)
			var inv *catalog.Invalid
			if !errors.As(err, &inv) {
				t.Fatalf("pure check: %v, want *catalog.Invalid", err)
			}
			p := r.json(t)
			if inv.Title == "" {
				inv.Title = "Unprocessable Entity" // the API's default title
			}
			if p["title"] != inv.Title || p["detail"] != inv.Detail {
				t.Fatalf("api %q / %q, pure %q / %q", p["title"], p["detail"], inv.Title, inv.Detail)
			}
		})
	}
	// Valid input passes the pure checks.
	if err := versionCheck([]byte(`{"version":"1","artifact":{"repo_url":"u","chart":"c","target_revision":"1"}}`)); err != nil {
		t.Errorf("valid version: %v", err)
	}
}

func addonCheck(raw []byte) error {
	var a store.Addon
	if err := json.Unmarshal(raw, &a); err != nil {
		return err
	}
	return catalog.CheckAddon(a)
}

func versionCheck(raw []byte) error {
	var v store.AddonVersion
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	v.Addon = "a"
	return catalog.CheckVersion(v)
}

func overlayCheck(raw []byte) error {
	var o store.Overlay
	if err := json.Unmarshal(raw, &o); err != nil {
		return err
	}
	o.Addon = "a"
	return catalog.CheckOverlay(o)
}

func TestCheckOwner(t *testing.T) {
	if err := catalog.CheckOwner(store.Addon{Name: "a", Source: "api"}); err != nil {
		t.Errorf("api: %v", err)
	}
	if err := catalog.CheckOwner(store.Addon{Name: "a"}); err != nil {
		t.Errorf("empty source: %v", err)
	}
	err := catalog.CheckOwner(store.Addon{Name: "a", Source: "s1"})
	if !errors.Is(err, catalog.ErrOwned) || err.Error() != "addon a is owned by catalog source s1; change it in git" {
		t.Errorf("owned: %v", err)
	}
}
