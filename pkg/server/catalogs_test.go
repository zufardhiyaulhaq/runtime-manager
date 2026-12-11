package server

import (
	"context"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	catgit "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/git"
)

type fakeCatalog string

func (c fakeCatalog) Name() string { return string(c) }
func (fakeCatalog) Fetch(context.Context, string) (adapter.CatalogSnapshot, bool, error) {
	return adapter.CatalogSnapshot{}, false, nil
}

func TestBuildCatalogSources(t *testing.T) {
	cfg := []config.CatalogSource{
		{Name: "shared", Type: "git", URL: "https://git.example.com/c.git", Branch: "main", Token: "t"},
		{Name: "mine", Type: "private-cat"},
	}
	var o options
	WithCatalogSource(fakeCatalog("private-cat"))(&o)
	WithCatalogSource(fakeCatalog("unused"))(&o)
	got, err := buildCatalogSources(cfg, o.catalogs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("catalog sources = %v, want shared and mine only", got)
	}
	if g, ok := got["shared"].(*catgit.Source); !ok || g.Name() != "shared" {
		t.Errorf("shared = %T", got["shared"])
	}
	if got["mine"] != fakeCatalog("private-cat") {
		t.Errorf("mine = %v, want the added source", got["mine"])
	}
	none, err := buildCatalogSources(nil, nil)
	if err != nil || len(none) != 0 {
		t.Errorf("no config = %v, %v", none, err)
	}
	for name, c := range map[string]struct {
		cfg   []config.CatalogSource
		added []adapter.CatalogSource
		want  string
	}{
		"unknown type": {[]config.CatalogSource{{Name: "c", Type: "nope"}}, nil, "nope"},
		"two added":    {nil, []adapter.CatalogSource{fakeCatalog("x"), fakeCatalog("x")}, "x"},
		"added git":    {nil, []adapter.CatalogSource{fakeCatalog("git")}, "git"},
		"ssh url":      {[]config.CatalogSource{{Name: "c", Type: "git", URL: "ssh://git@git.example.com/c.git"}}, nil, "https"},
		"bad branch":   {[]config.CatalogSource{{Name: "c", Type: "git", URL: "https://git.example.com/c.git", Branch: "a..b"}}, nil, "branch"},
	} {
		if _, err := buildCatalogSources(c.cfg, c.added); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}
