package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// memCatalog is an added catalog source of type mem-catalog with one addon.
type memCatalog struct{}

func (memCatalog) Name() string { return "mem-catalog" }

func (memCatalog) Fetch(_ context.Context, since string) (adapter.CatalogSnapshot, bool, error) {
	if since == "r1" {
		return adapter.CatalogSnapshot{Revision: "r1"}, false, nil
	}
	return adapter.CatalogSnapshot{Revision: "r1", Files: []adapter.CatalogFile{
		{Path: "addons/web/addon.yaml", Data: []byte("target_namespace: web\n")},
		{Path: "addons/web/versions/1.0.0.yaml", Data: []byte("artifact: {repo_url: \"https://charts.example.com\", chart: web, target_revision: 1.0.0}\nstatus: default\n")},
	}}, true, nil
}

func TestServerWiresCatalogSources(t *testing.T) {
	r := startWith(t, "catalog_sources:\n  - {name: cat1, type: mem-catalog}\n", server.WithCatalogSource(memCatalog{}))
	get := func(path string) (int, map[string]any) {
		t.Helper()
		resp := r.call(t, "GET", path, nil)
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	// The leader syncs each source when it starts to lead.
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, a := get("/v1/addons/web")
		if code == 200 && a["source"] == "cat1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("addon web = %d %v", code, a)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The sync writes its status after the addons, so it can come a moment later.
	for {
		_, list := get("/v1/catalog-sources")
		items, _ := list["items"].([]any)
		if len(items) == 1 && items[0].(map[string]any)["revision"] == "r1" && items[0].(map[string]any)["type"] == "mem-catalog" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("catalog sources = %v", list)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The webhook route needs no token and ignores the body.
	for path, want := range map[string]int{"/v1/catalog-sources/cat1:sync": 202, "/v1/catalog-sources/nope:sync": 404} {
		resp, err := http.Post(r.url+path, "application/json", strings.NewReader("not json"))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("POST %s = %d %s, want %d", path, resp.StatusCode, b, want)
		}
	}
}

// A name of a built-in type is refused before the config is read.
func TestServerRefusesAddedCatalogNamedHTTP(t *testing.T) {
	err := server.Run(context.Background(), "/nonexistent", server.WithCatalogSource(namedCatalog{}))
	if want := "an added catalog source may not be named http; that is a built-in type"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want %q", err, want)
	}
}

type namedCatalog struct{ memCatalog }

func (namedCatalog) Name() string { return "http" }

// A real sync of a source of type http: from the service, through the leader,
// to the database. The second sync comes from the webhook, at the end of the
// 10 seconds that the leader keeps between 2 syncs of one source.
func TestServerSyncsHTTPCatalog(t *testing.T) {
	const addon = `{"name": "web", "target_namespace": "web",
		"versions": [{"version": "1.0.0", "status": "default", "artifact": {"repo_url": "https://charts.example.com", "chart": "web", "target_revision": "1.0.0"}}],
		"overlays": %OVERLAYS%}`
	answer := func(rev, overlays string) string {
		return `{"revision": "` + rev + `", "addons": [` + strings.Replace(addon, "%OVERLAYS%", overlays, 1) + `]}`
	}
	var mu sync.Mutex
	body := answer("r1", `[{"name": "prod", "selector": "env=prod", "values": {"replicas": 3}}]`)
	var calls []string
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.String()+" "+r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, body)
	}))
	defer svc.Close()
	t.Setenv("CAT_TOKEN", "cat-token")
	r := startWith(t, "catalog_sources:\n  - {name: cat1, type: http, url: \""+svc.URL+"/api/\", token_env: CAT_TOKEN, interval: 1h}\n")
	get := func(path string) map[string]any {
		t.Helper()
		resp := r.call(t, "GET", path, nil)
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		m["code"] = resp.StatusCode
		return m
	}
	// status waits until the status of the source is good, and gives it.
	status := func(within time.Duration, good func(st map[string]any) bool) map[string]any {
		t.Helper()
		deadline := time.Now().Add(within)
		for {
			list := get("/v1/catalog-sources")
			items, _ := list["items"].([]any)
			if len(items) == 1 && good(items[0].(map[string]any)) {
				return items[0].(map[string]any)
			}
			if time.Now().After(deadline) {
				t.Fatalf("catalog sources = %v", list)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// rows are the addon, its version and its overlay, as the API gives them.
	rows := func() string {
		t.Helper()
		var out []any
		for _, path := range []string{"/v1/addons/web", "/v1/addons/web/versions/1.0.0", "/v1/addons/web/overlays/prod"} {
			m := get(path)
			if m["code"] != 200 {
				t.Fatalf("GET %s = %v", path, m)
			}
			out = append(out, m)
		}
		b, _ := json.Marshal(out)
		return string(b)
	}

	st := status(10*time.Second, func(st map[string]any) bool { return st["revision"] == "r1" })
	if st["type"] != "http" || st["error"] != "" {
		t.Errorf("status = %v", st)
	}
	before := rows()
	for _, want := range []string{`"source":"cat1"`, `"status":"default"`, `"selector":"env=prod"`} {
		if !strings.Contains(before, want) {
			t.Errorf("rows = %s, want %s in them", before, want)
		}
	}

	// A service that cannot read its overlays and sends null.
	mu.Lock()
	body = answer("r2", "null")
	mu.Unlock()
	resp, err := http.Post(r.url+"/v1/catalog-sources/cat1:sync", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("sync = %d", resp.StatusCode)
	}
	st = status(20*time.Second, func(st map[string]any) bool { return st["error"] != "" })
	msg, _ := st["error"].(string)
	if !strings.Contains(msg, `addon "web": has no "overlays" list`) || strings.Contains(msg, "cat-token") {
		t.Errorf("error = %q", msg)
	}
	if st["revision"] != "r1" {
		t.Errorf("revision = %v, want the last good one", st["revision"])
	}
	if after := rows(); after != before {
		t.Errorf("rows after the bad answer = %s, want %s", after, before)
	}

	mu.Lock()
	defer mu.Unlock()
	if want := []string{"GET /api/catalog Bearer cat-token", "GET /api/catalog?since=r1 Bearer cat-token"}; !slices.Equal(calls, want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
}
