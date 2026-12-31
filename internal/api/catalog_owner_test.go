package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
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
	// git1 is a configured source of the harness.
	seedGitAddon(t, h, "g", "git1")
	want := "addon g is owned by catalog source git1; change it in the source"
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
	seedGitAddon(t, h, "g", "git1")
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
		{"overlay priority too high", "/v1/addons/a/overlays", map[string]any{"name": "dev", "priority": 2147483648}, overlayCheck},
		{"overlay priority too low", "/v1/addons/a/overlays", map[string]any{"name": "dev", "priority": -2147483649}, overlayCheck},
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
	// The largest and the smallest priority that the database can store.
	for name, priority := range map[string]int{"max": 2147483647, "min": -2147483648} {
		o := h.do("POST", "/v1/addons/a/overlays", map[string]any{"name": name, "priority": priority})
		if o.Code != 201 || o.json(t)["priority"] != float64(priority) {
			t.Errorf("priority %d: %d %s, want 201", priority, o.Code, o.Body)
		}
		if r := h.do("PATCH", "/v1/addons/a/overlays/"+name, map[string]any{"priority": priority * 2}, "If-Match", etag(o)); r.Code != 422 {
			t.Errorf("change to priority %d: %d %s, want 422", priority*2, r.Code, r.Body)
		}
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
	configured := func(s string) bool { return s == "s1" }
	if err := catalog.CheckOwner(store.Addon{Name: "a", Source: "api"}, configured); err != nil {
		t.Errorf("api: %v", err)
	}
	if err := catalog.CheckOwner(store.Addon{Name: "a"}, configured); err != nil {
		t.Errorf("empty source: %v", err)
	}
	err := catalog.CheckOwner(store.Addon{Name: "a", Source: "s1"}, configured)
	if !errors.Is(err, catalog.ErrOwned) || err.Error() != "addon a is owned by catalog source s1; change it in the source" {
		t.Errorf("owned: %v", err)
	}
	// A source that is not configured any more owns nothing.
	if err := catalog.CheckOwner(store.Addon{Name: "a", Source: "gone"}, configured); err != nil {
		t.Errorf("unconfigured source: %v", err)
	}
	if !catalog.Released(store.Addon{Name: "a", Source: "gone"}, configured) || catalog.Released(store.Addon{Name: "a", Source: "s1"}, configured) ||
		catalog.Released(store.Addon{Name: "a", Source: "api"}, configured) || catalog.Released(store.Addon{Name: "a"}, configured) {
		t.Error("Released is wrong")
	}
}

// An addon whose source is no longer configured (the source was removed
// or renamed in config) is released: the API may change it, and the first
// API write makes the API its owner.
func TestReleasedAddonAPIWriteTakesOwnership(t *testing.T) {
	h := newHarness(t)
	seedGitAddon(t, h, "g", "removed-src")
	r := h.do("PATCH", "/v1/addons/g", map[string]any{"category": "x"}, "If-Match", `"1"`)
	if r.Code != 200 || r.json(t)["source"] != "api" || r.json(t)["category"] != "x" {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	tag := etag(r)
	if r := h.do("GET", "/v1/addons/g/overlays/prod", nil); r.Code != 200 || r.json(t)["source"] != "api" {
		t.Errorf("overlay: %d %s; its source must follow the addon", r.Code, r.Body)
	}
	r = h.do("GET", "/v1/audit?object=addon/g", nil)
	items, _ := r.json(t)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["action"] != "update" {
		t.Fatalf("audit: %s", r.Body)
	}
	// Now an API addon: the next update is a plain one.
	if r := h.do("PATCH", "/v1/addons/g", map[string]any{"category": "y"}, "If-Match", tag); r.Code != 200 || r.json(t)["source"] != "api" {
		t.Errorf("second patch: %d %s", r.Code, r.Body)
	}

	// A write to a version or an overlay of a released addon releases it
	// too, in the same transaction.
	seedGitAddon(t, h, "h", "removed-src")
	if r := h.do("PATCH", "/v1/addons/h/overlays/prod", map[string]any{"priority": 3}, "If-Match", `"1"`); r.Code != 200 || r.json(t)["source"] != "api" {
		t.Fatalf("patch overlay: %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/addons/h", nil); r.Code != 200 || r.json(t)["source"] != "api" {
		t.Errorf("addon h: %d %s, want source api", r.Code, r.Body)
	}
	seedGitAddon(t, h, "k", "removed-src")
	if r := h.do("POST", "/v1/addons/k/versions", map[string]any{"version": "2.0.0",
		"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "k", "target_revision": "2.0.0"}}); r.Code != 201 {
		t.Fatalf("create version: %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/addons/k", nil); r.json(t)["source"] != "api" {
		t.Errorf("addon k: %s, want source api", r.Body)
	}
	if r := h.do("GET", "/v1/addons/k/overlays/prod", nil); r.json(t)["source"] != "api" {
		t.Errorf("overlay k/prod: %s, want source api", r.Body)
	}
}

// markMissing sets a version's status to missing, as a sync does when the
// file is gone from git.
func markMissing(t *testing.T, h *harness, addon, version string) {
	t.Helper()
	if _, err := h.store.Pool().Exec(t.Context(), `UPDATE addon_versions SET status = 'missing', rv = rv + 1 WHERE addon = $1 AND version = $2`, addon, version); err != nil {
		t.Fatal(err)
	}
}

func useVersion(t *testing.T, h *harness, addon, version string) {
	t.Helper()
	if _, err := h.store.Pool().Exec(t.Context(), `INSERT INTO instances (cluster, instance, addon, namespace, version) VALUES ('c1', $1, $1, $1, $2)`, addon, version); err != nil {
		t.Fatal(err)
	}
}

// A missing version of a source-owned addon may be deleted when no
// instance uses it; nothing else of the addon may change.
func TestDeleteMissingVersionOfGitAddon(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	seedGitAddon(t, h, "g", "git1")
	owned := "addon g is owned by catalog source git1; change it in the source"
	// Not missing: 409 owned.
	if r := h.do("DELETE", "/v1/addons/g/versions/1.0.0", nil, "If-Match", `"1"`); r.Code != 409 || r.json(t)["detail"] != owned {
		t.Fatalf("available version: %d %s", r.Code, r.Body)
	}
	markMissing(t, h, "g", "1.0.0")
	// Missing and in use: 409 in use.
	useVersion(t, h, "g", "1.0.0")
	if r := h.do("DELETE", "/v1/addons/g/versions/1.0.0", nil, "If-Match", `"2"`); r.Code != 409 || r.json(t)["detail"] == owned {
		t.Fatalf("missing, in use: %d %s, want the in-use 409", r.Code, r.Body)
	}
	if _, err := h.store.Pool().Exec(t.Context(), `DELETE FROM instances`); err != nil {
		t.Fatal(err)
	}
	// A stale If-Match: 412.
	if r := h.do("DELETE", "/v1/addons/g/versions/1.0.0", nil, "If-Match", `"1"`); r.Code != 412 {
		t.Fatalf("missing, stale: %d %s", r.Code, r.Body)
	}
	// Missing, not in use: deleted. The addon stays with its source.
	if r := h.do("DELETE", "/v1/addons/g/versions/1.0.0", nil, "If-Match", `"2"`); r.Code != 204 {
		t.Fatalf("missing: %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/addons/g/versions/1.0.0", nil); r.Code != 404 {
		t.Errorf("version: %d, want deleted", r.Code)
	}
	if r := h.do("GET", "/v1/addons/g", nil); r.json(t)["source"] != "git1" {
		t.Errorf("addon: %s; it stays the source's", r.Body)
	}
	// Other writes to the addon stay 409.
	if r := h.do("PATCH", "/v1/addons/g/overlays/prod", map[string]any{"priority": 3}, "If-Match", `"1"`); r.Code != 409 {
		t.Errorf("patch overlay: %d", r.Code)
	}
}

// A source-owned addon may be deleted when every version is missing (the
// folder is gone from git) and no instance uses it.
func TestDeleteRetiredGitAddon(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	seedGitAddon(t, h, "g", "git1")
	if _, err := h.store.Pool().Exec(t.Context(), `INSERT INTO addon_versions (addon, version, artifact, status) VALUES ('g', '0.9.0', '{"repo_url":"https://charts.example.com","chart":"g","target_revision":"0.9.0"}', 'missing')`); err != nil {
		t.Fatal(err)
	}
	owned := "addon g is owned by catalog source git1; change it in the source"
	// One version is not missing: 409 owned.
	if r := h.do("DELETE", "/v1/addons/g", nil, "If-Match", `"1"`); r.Code != 409 || r.json(t)["detail"] != owned {
		t.Fatalf("one version available: %d %s", r.Code, r.Body)
	}
	markMissing(t, h, "g", "1.0.0")
	// All missing but in use: 409 in use.
	useVersion(t, h, "g", "0.9.0")
	if r := h.do("DELETE", "/v1/addons/g", nil, "If-Match", `"1"`); r.Code != 409 || r.json(t)["detail"] == owned {
		t.Fatalf("all missing, in use: %d %s, want the in-use 409", r.Code, r.Body)
	}
	if _, err := h.store.Pool().Exec(t.Context(), `DELETE FROM instances`); err != nil {
		t.Fatal(err)
	}
	if r := h.do("DELETE", "/v1/addons/g", nil, "If-Match", `"1"`); r.Code != 204 {
		t.Fatalf("all missing: %d %s", r.Code, r.Body)
	}
	for _, p := range []string{"/v1/addons/g", "/v1/addons/g/versions/1.0.0", "/v1/addons/g/overlays/prod"} {
		if r := h.do("GET", p, nil); r.Code != 404 {
			t.Errorf("GET %s: %d, want deleted", p, r.Code)
		}
	}
}

// An addon of a source that an admin added through the API is owned by it, like
// one of a source in the config. After the source is gone, the API may change it.
func TestUISourceOwnsItsAddons(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var src store.CatalogSource
	if err := h.store.InTx(ctx, func(tx *store.Tx) (err error) {
		if src, err = tx.CreateCatalogSource(store.CatalogSource{Name: "ui", Type: "http", URL: "https://c.example.com", IntervalSeconds: 300}); err != nil {
			return err
		}
		_, err = tx.CreateAddon(store.Addon{Name: "web", TargetNamespace: "web", Source: "ui"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	patch := func() resp {
		g := h.do("GET", "/v1/addons/web", nil)
		return h.do("PATCH", "/v1/addons/web", map[string]any{"category": "x"}, "If-Match", etag(g))
	}
	if r := patch(); r.Code != 409 || !strings.Contains(r.Body.String(), "owned by catalog source ui") {
		t.Errorf("write to an addon of a UI source = %d %s", r.Code, r.Body)
	}
	// Nobody knows the owner when the sources cannot be read: the write fails, and
	// the addon keeps its owner.
	storetest.Exec(t, h.store, `ALTER TABLE catalog_sources RENAME TO away`)
	if r := patch(); r.Code != 500 {
		t.Errorf("write while the sources cannot be read = %d %s, want 500", r.Code, r.Body)
	}
	if r := h.as("", "POST", "/v1/catalog-sources/ui:sync", nil); r.Code != 500 {
		t.Errorf("sync while the sources cannot be read = %d, want 500", r.Code)
	}
	if a, err := h.store.GetAddon(ctx, "web"); err != nil || a.Source != "ui" {
		t.Errorf("web = %+v, %v", a, err)
	}
	storetest.Exec(t, h.store, `ALTER TABLE away RENAME TO catalog_sources`)
	if err := h.store.InTx(ctx, func(tx *store.Tx) error { return tx.DeleteCatalogSource("ui", src.RV) }); err != nil {
		t.Fatal(err)
	}
	if r := patch(); r.Code != 200 || r.json(t)["source"] != "api" {
		t.Errorf("write after the source is gone = %d %s, want 200 and source api", r.Code, r.Body)
	}
}
