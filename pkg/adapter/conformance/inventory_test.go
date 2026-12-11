package conformance

import (
	"context"
	"fmt"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// memInventory is a correct inventory. The fields below break it, for the
// checks.
type memInventory struct {
	name     string
	clusters []adapter.InventoryCluster
	// broken behaviour
	plainNotFound, ignoreCtx, dropLast, mangle, noName bool
}

func (m *memInventory) Name() string {
	if m.noName {
		return ""
	}
	return m.name
}

func (m *memInventory) Get(ctx context.Context, name string) (adapter.InventoryCluster, error) {
	if err := ctx.Err(); err != nil && !m.ignoreCtx {
		return adapter.InventoryCluster{}, err
	}
	for _, c := range m.clusters {
		if c.Name == name {
			if m.mangle {
				c.Env = "other"
			}
			return c, nil
		}
	}
	if m.plainNotFound {
		return adapter.InventoryCluster{}, fmt.Errorf("no cluster %s", name)
	}
	return adapter.InventoryCluster{}, fmt.Errorf("cluster %s: %w", name, adapter.ErrNotFound)
}

func (m *memInventory) List(ctx context.Context) ([]adapter.InventoryCluster, error) {
	if err := ctx.Err(); err != nil && !m.ignoreCtx {
		return nil, err
	}
	out := append([]adapter.InventoryCluster(nil), m.clusters...)
	if m.dropLast && len(out) > 0 {
		out = out[:len(out)-1]
	}
	return out, nil
}

func TestClusterInventorySuiteOnCorrectAdapter(t *testing.T) {
	ClusterInventory(t, func(t *testing.T, seed []adapter.InventoryCluster) adapter.ClusterInventory {
		return &memInventory{name: "mem", clusters: seed}
	})
}

func TestInventoryChecksFailOnBrokenAdapters(t *testing.T) {
	seed := inventorySeed()
	mk := func(f func(*memInventory)) *memInventory {
		m := &memInventory{name: "mem", clusters: seed}
		f(m)
		return m
	}
	if checkInventoryName(mk(func(m *memInventory) { m.noName = true })) == nil {
		t.Error("empty name passed")
	}
	if checkInventoryGet(mk(func(m *memInventory) { m.mangle = true }), seed) == nil {
		t.Error("a changed env passed")
	}
	if checkInventoryNotFound(mk(func(m *memInventory) { m.plainNotFound = true })) == nil {
		t.Error("an error that is not ErrNotFound passed")
	}
	if checkInventoryList(mk(func(m *memInventory) { m.dropLast = true }), seed) == nil {
		t.Error("a short list passed")
	}
	if checkInventoryEmptyList(mk(func(m *memInventory) {})) == nil {
		t.Error("a list with clusters passed as empty")
	}
	if checkInventoryCancelled(mk(func(m *memInventory) { m.ignoreCtx = true }), seed[0].Name) == nil {
		t.Error("an inventory that ignores its context passed")
	}
}
