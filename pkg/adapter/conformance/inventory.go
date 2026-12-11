package conformance

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// inventorySeed is what the suite puts in an inventory. Endpoint has only
// Server and CAData; an inventory may also carry ServerName and ProxyURL.
func inventorySeed() []adapter.InventoryCluster {
	return []adapter.InventoryCluster{
		{Name: "conformance-a", Env: "dev", Provider: "cloud-one",
			Labels:   map[string]string{"team": "x", "tier": "1"},
			Endpoint: adapter.Endpoint{Server: "https://198.51.100.10:6443", CAData: "Y2EtYQ=="}},
		{Name: "conformance-b", Env: "prod", Provider: "cloud-two",
			Labels:   map[string]string{"team": "y"},
			Endpoint: adapter.Endpoint{Server: "https://198.51.100.11:6443"}},
	}
}

// ClusterInventory checks an adapter.ClusterInventory. newInv returns an
// inventory that holds exactly the seed clusters. Each subtest gets a new
// one.
func ClusterInventory(t *testing.T, newInv func(t *testing.T, seed []adapter.InventoryCluster) adapter.ClusterInventory) {
	t.Helper()
	seed := inventorySeed()
	t.Run("name", func(t *testing.T) { report(t, checkInventoryName(newInv(t, seed))) })
	t.Run("get", func(t *testing.T) { report(t, checkInventoryGet(newInv(t, seed), seed)) })
	t.Run("not found", func(t *testing.T) { report(t, checkInventoryNotFound(newInv(t, seed))) })
	t.Run("list", func(t *testing.T) { report(t, checkInventoryList(newInv(t, seed), seed)) })
	t.Run("empty list", func(t *testing.T) { report(t, checkInventoryEmptyList(newInv(t, nil))) })
	t.Run("cancelled context", func(t *testing.T) { report(t, checkInventoryCancelled(newInv(t, seed), seed[0].Name)) })
}

func checkInventoryName(inv adapter.ClusterInventory) error {
	if inv.Name() == "" {
		return errors.New("Name() is empty")
	}
	return nil
}

// sameCluster compares 2 clusters. Nil and empty labels are the same.
func sameCluster(a, b adapter.InventoryCluster) bool {
	if len(a.Labels) == 0 && len(b.Labels) == 0 {
		a.Labels, b.Labels = nil, nil
	}
	return reflect.DeepEqual(a, b)
}

func checkInventoryGet(inv adapter.ClusterInventory, seed []adapter.InventoryCluster) error {
	for _, want := range seed {
		got, err := inv.Get(context.Background(), want.Name)
		if err != nil {
			return fmt.Errorf("Get(%q) gave an error: %w", want.Name, err)
		}
		if !sameCluster(got, want) {
			return fmt.Errorf("Get(%q) = %+v, want %+v", want.Name, got, want)
		}
	}
	return nil
}

func checkInventoryNotFound(inv adapter.ClusterInventory) error {
	_, err := inv.Get(context.Background(), "conformance-unknown")
	if err == nil {
		return errors.New("Get of an unknown cluster gave no error")
	}
	if !errors.Is(err, adapter.ErrNotFound) {
		return fmt.Errorf("Get of an unknown cluster gave %v, want an error for which errors.Is(err, adapter.ErrNotFound) is true", err)
	}
	return nil
}

func checkInventoryList(inv adapter.ClusterInventory, seed []adapter.InventoryCluster) error {
	got, err := inv.List(context.Background())
	if err != nil {
		return fmt.Errorf("List gave an error: %w", err)
	}
	// Sort a copy: the returned slice may be the adapter's own state.
	got = append([]adapter.InventoryCluster(nil), got...)
	seen := map[string]bool{}
	for _, c := range got {
		if seen[c.Name] {
			return fmt.Errorf("List gave cluster %q more than once", c.Name)
		}
		seen[c.Name] = true
	}
	if len(got) != len(seed) {
		return fmt.Errorf("List gave %d clusters, want %d", len(got), len(seed))
	}
	sort.Slice(got, func(i, j int) bool { return got[i].Name < got[j].Name })
	want := append([]adapter.InventoryCluster(nil), seed...)
	sort.Slice(want, func(i, j int) bool { return want[i].Name < want[j].Name })
	for i := range want {
		if !sameCluster(got[i], want[i]) {
			return fmt.Errorf("List gave %+v, want %+v", got[i], want[i])
		}
	}
	return nil
}

func checkInventoryEmptyList(inv adapter.ClusterInventory) error {
	got, err := inv.List(context.Background())
	if err != nil {
		return fmt.Errorf("List of an empty inventory gave an error: %w", err)
	}
	if len(got) != 0 {
		return fmt.Errorf("List of an empty inventory gave %d clusters", len(got))
	}
	return nil
}

func checkInventoryCancelled(inv adapter.ClusterInventory, name string) error {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := inv.Get(ctx, name); err == nil {
		return errors.New("Get with a cancelled context gave no error")
	}
	if _, err := inv.List(ctx); err == nil {
		return errors.New("List with a cancelled context gave no error")
	}
	return nil
}
