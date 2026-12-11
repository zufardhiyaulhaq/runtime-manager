package api_test

import (
	"context"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

func TestListOrphansAPI(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.seedArgoCD("a2")
	seed := func(argo, cluster string, names ...string) {
		var os []store.Orphan
		for _, n := range names {
			os = append(os, store.Orphan{Project: "addons-" + cluster, Name: n})
		}
		if err := h.store.ReplaceOrphans(context.Background(), argo, cluster, os); err != nil {
			t.Fatal(err)
		}
	}
	seed("a1", "c1", "c1-x", "c1-y", "c1-z")
	seed("a2", "c2", "c2-x")

	r := h.do("GET", "/v1/orphans", nil)
	b := r.json(t)
	if r.Code != 200 || len(b["items"].([]any)) != 4 {
		t.Fatalf("all: %d %s", r.Code, r.Body)
	}
	it := b["items"].([]any)[0].(map[string]any)
	for _, k := range []string{"argocd_instance", "cluster", "project", "name", "first_seen", "last_seen"} {
		if _, ok := it[k]; !ok {
			t.Errorf("item has no %s: %v", k, it)
		}
	}
	if n := len(h.do("GET", "/v1/orphans?cluster=c2", nil).json(t)["items"].([]any)); n != 1 {
		t.Errorf("cluster filter: %d items, want 1", n)
	}
	if n := len(h.do("GET", "/v1/orphans?argocd_instance=a1", nil).json(t)["items"].([]any)); n != 3 {
		t.Errorf("argocd_instance filter: %d items, want 3", n)
	}
	var got []string
	cursor := ""
	for pages := 0; pages < 5; pages++ {
		path := "/v1/orphans?limit=2"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		b := h.do("GET", path, nil).json(t)
		for _, x := range b["items"].([]any) {
			got = append(got, x.(map[string]any)["name"].(string))
		}
		cursor, _ = b["next_cursor"].(string)
		if cursor == "" {
			break
		}
	}
	if len(got) != 4 || got[0] != "c1-x" || got[3] != "c2-x" {
		t.Errorf("paged names = %v", got)
	}
	if r := h.do("GET", "/v1/orphans?limit=0", nil); r.Code != 400 {
		t.Errorf("limit=0: %d", r.Code)
	}
}

func TestBadCursorIs400(t *testing.T) {
	h := newHarness(t)
	for _, path := range []string{
		"/v1/orphans?cursor=!!!",
		"/v1/orphans?cursor=YWJj", // valid base64, wrong shape ("abc")
		"/v1/audit?cursor=!!!",
		"/v1/operations?cursor=!!!",
	} {
		if r := h.do("GET", path, nil); r.Code != 400 {
			t.Errorf("GET %s = %d %s, want 400", path, r.Code, r.Body)
		}
	}
}
