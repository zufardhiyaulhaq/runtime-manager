package server

import (
	"fmt"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	acchttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/http"
)

// buildAccess makes the access providers a cluster may name in
// access.provider: the built-in ones, each added one under its own Name(),
// and one per access_providers entry under the entry name. Type http is the
// built-in provider; any other type must be the Name() of an added provider.
func buildAccess(cfg []config.AccessProvider, builtins, added []adapter.ClusterAccessProvider) (map[string]adapter.ClusterAccessProvider, error) {
	out, err := byName("access provider", builtins, added, adapter.ClusterAccessProvider.Name)
	if err != nil {
		return nil, err
	}
	for _, a := range added {
		if a.Name() == "http" {
			return nil, fmt.Errorf("server: an added access provider may not be named http; that is the built-in type")
		}
	}
	byType := map[string]adapter.ClusterAccessProvider{}
	for _, a := range added {
		byType[a.Name()] = a
	}
	for _, c := range cfg {
		if _, taken := out[c.Name]; taken {
			return nil, fmt.Errorf("server: access provider %q is already taken by another provider", c.Name)
		}
		if c.Type == "http" {
			p, err := acchttp.New(acchttp.Options{Name: c.Name, URL: c.URL, Token: c.Token})
			if err != nil {
				return nil, fmt.Errorf("server: %w", err)
			}
			out[c.Name] = p
		} else if a, ok := byType[c.Type]; ok {
			out[c.Name] = a
		} else {
			return nil, fmt.Errorf("server: access provider %q has unknown type %q (the built-in type is http; add others with WithAccessProvider)", c.Name, c.Type)
		}
	}
	return out, nil
}
