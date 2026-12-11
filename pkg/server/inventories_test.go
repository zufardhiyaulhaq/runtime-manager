package server

import (
	"context"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	invhttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/inventory/http"
)

type fakeInv string

func (i fakeInv) Name() string { return string(i) }
func (fakeInv) Get(context.Context, string) (adapter.InventoryCluster, error) {
	return adapter.InventoryCluster{}, adapter.ErrNotFound
}
func (fakeInv) List(context.Context) ([]adapter.InventoryCluster, error) { return nil, nil }

func TestBuildInventories(t *testing.T) {
	cfg := []config.Inventory{
		{Name: "cmdb", Type: "http", URL: "https://inv.example.com", Token: "t"},
		{Name: "mine", Type: "private-inv"},
	}
	var o options
	WithClusterInventory(fakeInv("private-inv"))(&o)
	WithClusterInventory(fakeInv("unused"))(&o)
	got, err := buildInventories(cfg, o.inventories)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("inventories = %v, want cmdb and mine only", got)
	}
	if _, ok := got["cmdb"].(*invhttp.Inventory); !ok {
		t.Errorf("cmdb = %T", got["cmdb"])
	}
	if got["mine"] != fakeInv("private-inv") {
		t.Errorf("mine = %v, want the added inventory", got["mine"])
	}
	none, err := buildInventories(nil, nil)
	if err != nil || len(none) != 0 {
		t.Errorf("no config = %v, %v", none, err)
	}
	for name, c := range map[string]struct {
		cfg   []config.Inventory
		added []adapter.ClusterInventory
		want  string
	}{
		"unknown type": {[]config.Inventory{{Name: "i", Type: "nope"}}, nil, "nope"},
		"two added":    {nil, []adapter.ClusterInventory{fakeInv("x"), fakeInv("x")}, "x"},
		"added http":   {nil, []adapter.ClusterInventory{fakeInv("http")}, "http"},
		"bad url":      {[]config.Inventory{{Name: "i", Type: "http", URL: "ftp://x"}}, nil, "i"},
	} {
		if _, err := buildInventories(c.cfg, c.added); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}
