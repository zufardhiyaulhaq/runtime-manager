package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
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
