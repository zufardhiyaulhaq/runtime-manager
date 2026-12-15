package server

import (
	"context"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	catgit "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/git"
	cathttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/http"
)

type fakeCatalog string

func (c fakeCatalog) Name() string { return string(c) }
func (fakeCatalog) Fetch(context.Context, string) (adapter.CatalogSnapshot, bool, error) {
	return adapter.CatalogSnapshot{}, false, nil
}

func TestBuildCatalogSources(t *testing.T) {
	cfg := []config.CatalogSource{
		{Name: "shared", Type: "git", URL: "https://git.example.com/c.git", Branch: "main", Token: "t"},
		{Name: "service", Type: "http", URL: "https://catalog.example.com/api", Token: "t"},
		{Name: "mine", Type: "private-cat"},
	}
	var o options
	WithCatalogSource(fakeCatalog("private-cat"))(&o)
	WithCatalogSource(fakeCatalog("unused"))(&o)
	got, err := buildCatalogSources(cfg, o.catalogs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("catalog sources = %v, want shared, service and mine only", got)
	}
	if g, ok := got["shared"].(*catgit.Source); !ok || g.Name() != "shared" {
		t.Errorf("shared = %T", got["shared"])
	}
	if h, ok := got["service"].(*cathttp.Source); !ok || h.Name() != "service" {
		t.Errorf("service = %T", got["service"])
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
		"unknown type": {[]config.CatalogSource{{Name: "c", Type: "nope"}}, nil, `unknown type "nope" (the built-in types are git and http;`},
		"two added":    {nil, []adapter.CatalogSource{fakeCatalog("x"), fakeCatalog("x")}, "x"},
		"added git":    {nil, []adapter.CatalogSource{fakeCatalog("git")}, "an added catalog source may not be named git; that is a built-in type"},
		"added http":   {nil, []adapter.CatalogSource{fakeCatalog("http")}, "an added catalog source may not be named http; that is a built-in type"},
		"ssh url":      {[]config.CatalogSource{{Name: "c", Type: "git", URL: "ssh://git@git.example.com/c.git"}}, nil, "https"},
		"bad branch":   {[]config.CatalogSource{{Name: "c", Type: "git", URL: "https://git.example.com/c.git", Branch: "a..b"}}, nil, "branch"},
		"ftp url":      {[]config.CatalogSource{{Name: "c", Type: "http", URL: "ftp://catalog.example.com"}}, nil, "http"},
	} {
		if _, err := buildCatalogSources(c.cfg, c.added); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}
