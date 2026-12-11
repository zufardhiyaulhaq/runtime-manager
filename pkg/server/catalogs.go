package server

import (
	"fmt"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	catgit "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/git"
)

// buildCatalogSources makes one source per catalog_sources entry, keyed by
// the entry name. Type git is the built-in source; any other type must be
// the Name of an added source. An added source no entry names is not used.
func buildCatalogSources(cfg []config.CatalogSource, added []adapter.CatalogSource) (map[string]adapter.CatalogSource, error) {
	byType, err := byName("catalog source", nil, added, adapter.CatalogSource.Name)
	if err != nil {
		return nil, err
	}
	if _, ok := byType["git"]; ok {
		return nil, fmt.Errorf("server: an added catalog source may not be named git; that is the built-in type")
	}
	out := map[string]adapter.CatalogSource{}
	for _, c := range cfg {
		if c.Type == "git" {
			src, err := catgit.New(catgit.Options{Name: c.Name, URL: c.URL, Branch: c.Branch, Path: c.Path, Token: c.Token})
			if err != nil {
				return nil, fmt.Errorf("server: %w", err)
			}
			out[c.Name] = src
		} else if a, ok := byType[c.Type]; ok {
			out[c.Name] = a
		} else {
			return nil, fmt.Errorf("server: catalog source %q has unknown type %q (the built-in type is git; add others with WithCatalogSource)", c.Name, c.Type)
		}
	}
	return out, nil
}
