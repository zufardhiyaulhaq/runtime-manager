package server

import (
	"fmt"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	catgit "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/git"
	cathttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/http"
)

// buildCatalogSources makes one source per catalog_sources entry, keyed by
// the entry name. Types git and http are the built-in sources; any other type
// must be the Name of an added source. An added source no entry names is not
// used.
func buildCatalogSources(cfg []config.CatalogSource, added []adapter.CatalogSource) (map[string]adapter.CatalogSource, error) {
	byType, err := byName("catalog source", nil, added, adapter.CatalogSource.Name)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"git", "http"} {
		if _, ok := byType[name]; ok {
			return nil, fmt.Errorf("server: an added catalog source may not be named %s; that is a built-in type", name)
		}
	}
	out := map[string]adapter.CatalogSource{}
	for _, c := range cfg {
		switch c.Type {
		case "git":
			src, err := catgit.New(catgit.Options{Name: c.Name, URL: c.URL, Branch: c.Branch, Path: c.Path, Token: c.Token})
			if err != nil {
				return nil, fmt.Errorf("server: %w", err)
			}
			out[c.Name] = src
		case "http":
			src, err := cathttp.New(cathttp.Options{Name: c.Name, URL: c.URL, Token: c.Token})
			if err != nil {
				return nil, fmt.Errorf("server: %w", err)
			}
			out[c.Name] = src
		default:
			a, ok := byType[c.Type]
			if !ok {
				return nil, fmt.Errorf("server: catalog source %q has unknown type %q (the built-in types are git and http; add others with WithCatalogSource)", c.Name, c.Type)
			}
			out[c.Name] = a
		}
	}
	return out, nil
}
