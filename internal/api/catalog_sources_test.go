package api_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// testCatalog is the harness catalog source "git1", in memory.
type testCatalog struct {
	mu    sync.Mutex
	rev   string
	files map[string]string
}

func (c *testCatalog) Name() string { return "git1" }

func (c *testCatalog) Fetch(_ context.Context, since string) (adapter.CatalogSnapshot, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if since == c.rev {
		return adapter.CatalogSnapshot{Revision: c.rev}, false, nil
	}
	s := adapter.CatalogSnapshot{Revision: c.rev}
	for p, d := range c.files {
		s.Files = append(s.Files, adapter.CatalogFile{Path: p, Data: []byte(d)})
	}
	return s, true, nil
}

func (c *testCatalog) set(rev string, files map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rev, c.files = rev, files
}

// listen returns the payloads of runtime_manager notifications that arrive
// within d.
func listen(t *testing.T, h *harness) func(d time.Duration) []string {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), h.store.ConnConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(context.Background(), `LISTEN runtime_manager`); err != nil {
		t.Fatal(err)
	}
	return func(d time.Duration) []string {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		var out []string
		for {
			n, err := conn.WaitForNotification(ctx)
			if err != nil {
				return out
			}
			out = append(out, n.Payload)
		}
	}
}

func TestSyncRouteAnonymous(t *testing.T) {
	h := newHarness(t)
	got := listen(t, h)
	// No token and a body that is not JSON: the body is ignored.
	r := h.as("", "POST", "/v1/catalog-sources/git1:sync", "this is not json")
	if r.Code != 202 {
		t.Fatalf("sync = %d %s", r.Code, r.Body)
	}
	// A token is fine too, and an empty body.
	if r := h.as("viewer-token", "POST", "/v1/catalog-sources/git1:sync", nil); r.Code != 202 {
		t.Fatalf("sync with a token = %d %s", r.Code, r.Body)
	}
	n := 0
	for _, p := range got(500 * time.Millisecond) {
		if p == "catalog-sync:git1" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("catalog-sync:git1 notifications = %d, want 2", n)
	}
	if r := h.as("", "POST", "/v1/catalog-sources/nope:sync", nil); r.Code != 404 {
		t.Errorf("unknown source = %d %s", r.Code, r.Body)
	}
	for _, p := range got(200 * time.Millisecond) {
		if strings.Contains(p, "nope") {
			t.Errorf("an unknown source was notified: %q", p)
		}
	}
	// The route takes no other action, and other routes still need a login.
	if r := h.as("", "POST", "/v1/catalog-sources/git1:other", nil); r.Code != 401 && r.Code != 404 {
		t.Errorf("unknown action = %d", r.Code)
	}
	if r := h.as("", "GET", "/v1/catalog-sources", nil); r.Code != 401 {
		t.Errorf("list without a token = %d, want 401", r.Code)
	}
}

func TestListCatalogSources(t *testing.T) {
	h := newHarness(t)
	r := h.as("viewer-token", "GET", "/v1/catalog-sources", nil)
	if r.Code != 200 {
		t.Fatalf("list: %d %s", r.Code, r.Body)
	}
	items, _ := r.json(t)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %s", r.Body)
	}
	it := items[0].(map[string]any)
	if it["name"] != "git1" || it["type"] != "git" || it["last_attempt_at"] != nil || it["revision"] != "" || it["error"] != "" {
		t.Errorf("item = %v", it)
	}

	h.cat.set("abc123", map[string]string{
		"addons/web/addon.yaml":       "target_namespace: web\n",
		"addons/web/versions/1.yaml":  "artifact: {repo_url: \"https://charts.example.com\", chart: web, target_revision: \"1\"}\nstatus: default\n",
		"addons/bad/addon.yaml":       "target_namespace: bad\nfoo: 1\n",
		"addons/bad/versions/1.yaml":  "status: default\n",
		"addons/also/overlays/o.yaml": "selector: env=prod\n",
	})
	if err := h.catSync.Sync(context.Background(), "git1", false); err != nil {
		t.Fatal(err)
	}
	it = h.as("viewer-token", "GET", "/v1/catalog-sources", nil).json(t)["items"].([]any)[0].(map[string]any)
	errs, _ := it["errors"].(map[string]any)
	if it["revision"] != "abc123" || it["last_success_at"] == nil || len(errs) != 2 || !strings.Contains(errs["bad"].(string), "foo") {
		t.Errorf("item = %v", it)
	}
	// The synced addon is owned by the source: the API refuses to change it.
	if a := h.do("GET", "/v1/addons/web", nil).json(t); a["source"] != "git1" {
		t.Errorf("addon = %v", a)
	}
}
