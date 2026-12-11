package server

import (
	"fmt"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	invhttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/inventory/http"
)

// buildInventories makes one inventory per inventories entry, keyed by the
// entry name. Type http is the built-in inventory; any other type must be the
// Name of an added inventory. An added inventory no entry names is not used.
func buildInventories(cfg []config.Inventory, added []adapter.ClusterInventory) (map[string]adapter.ClusterInventory, error) {
	byType, err := byName("cluster inventory", nil, added, adapter.ClusterInventory.Name)
	if err != nil {
		return nil, err
	}
	if _, ok := byType["http"]; ok {
		return nil, fmt.Errorf("server: an added cluster inventory may not be named http; that is the built-in type")
	}
	out := map[string]adapter.ClusterInventory{}
	for _, c := range cfg {
		if c.Type == "http" {
			inv, err := invhttp.New(invhttp.Options{Name: c.Name, URL: c.URL, Token: c.Token})
			if err != nil {
				return nil, fmt.Errorf("server: %w", err)
			}
			out[c.Name] = inv
		} else if a, ok := byType[c.Type]; ok {
			out[c.Name] = a
		} else {
			return nil, fmt.Errorf("server: inventory %q has unknown type %q (the built-in type is http; add others with WithClusterInventory)", c.Name, c.Type)
		}
	}
	return out, nil
}
