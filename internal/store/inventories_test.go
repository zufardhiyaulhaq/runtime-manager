package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func createInventory(t *testing.T, s *store.Store, name string) store.Inventory {
	t.Helper()
	var out store.Inventory
	if err := s.InTx(context.Background(), func(tx *store.Tx) (err error) {
		out, err = tx.CreateInventory(store.Inventory{Name: name, URL: "https://cmdb.example.com", IntervalSeconds: 3600, TokenRef: "db://x"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInventoryRows(t *testing.T) {
	ctx, s := context.Background(), storetest.New(t)
	b := createInventory(t, s, "b")
	createInventory(t, s, "a")
	if got, err := s.GetInventory(ctx, "b"); err != nil || got != b || b.RV != 1 || b.CreatedAt.IsZero() {
		t.Errorf("Get = %+v, %v, want %+v", got, err, b)
	}
	if list, err := s.ListInventories(ctx); err != nil || len(list) != 2 || list[0].Name != "a" {
		t.Errorf("List = %+v, %v", list, err)
	}
	in := func(f func(*store.Tx) error) error { return s.InTx(ctx, f) }
	if err := in(func(tx *store.Tx) error { _, err := tx.CreateInventory(b); return err }); !errors.Is(err, store.ErrExists) {
		t.Errorf("second create = %v, want ErrExists", err)
	}
	b.URL, b.IntervalSeconds, b.TokenRef = "https://other.example.com", 60, ""
	if err := in(func(tx *store.Tx) error { _, err := tx.UpdateInventory(b, 7); return err }); !errors.Is(err, store.ErrConflict) {
		t.Errorf("update with an old rv = %v, want ErrConflict", err)
	}
	var upd store.Inventory
	if err := in(func(tx *store.Tx) (err error) { upd, err = tx.UpdateInventory(b, 1); return err }); err != nil {
		t.Fatal(err)
	}
	if upd.RV <= b.RV || upd.URL != b.URL || upd.IntervalSeconds != 60 || upd.TokenRef != "" {
		t.Errorf("updated = %+v", upd)
	}
	if err := in(func(tx *store.Tx) error { return tx.DeleteInventory("b", 1) }); !errors.Is(err, store.ErrConflict) {
		t.Errorf("delete with an old rv = %v, want ErrConflict", err)
	}
	if err := in(func(tx *store.Tx) error { return tx.DeleteInventory("b", upd.RV) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetInventory(ctx, "b"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("read after the delete = %v, want ErrNotFound", err)
	}
	if again := createInventory(t, s, "b"); again.RV <= upd.RV {
		t.Errorf("rv = %d; an rv must never come back", again.RV)
	}
}

func TestHoldInventory(t *testing.T) {
	ctx, s := context.Background(), storetest.New(t)
	old := createInventory(t, s, "a")
	hold := func() error { return s.InTx(ctx, func(tx *store.Tx) error { return tx.HoldInventory(old) }) }
	share := func(name string) error {
		return s.InTx(ctx, func(tx *store.Tx) error { return tx.ShareInventory(name) })
	}
	if err := errors.Join(hold(), share("a")); err != nil {
		t.Fatal(err)
	}
	if err := s.InTx(ctx, func(tx *store.Tx) error { _, err := tx.UpdateInventory(old, 1); return err }); err != nil {
		t.Fatal(err)
	}
	if err := hold(); !errors.Is(err, store.ErrConflict) {
		t.Errorf("hold of a changed row = %v, want ErrConflict", err)
	}
	if err := share("a"); err != nil {
		t.Errorf("share of a changed row = %v", err)
	}
	if err := share("nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("share of no row = %v, want ErrNotFound", err)
	}
}

func TestInventoryNotifies(t *testing.T) {
	ctx, s := context.Background(), storetest.New(t)
	conn, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `LISTEN runtime_manager`); err != nil {
		t.Fatal(err)
	}
	c := createInventory(t, s, "a")
	if err := s.InTx(ctx, func(tx *store.Tx) error { return tx.DeleteInventory("a", c.RV) }); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for seen := 0; seen < 2; { // other test packages use the same channel
		n, err := conn.WaitForNotification(wctx)
		if err != nil {
			t.Fatalf("%d notifications: %v", seen, err)
		}
		if n.Payload == store.InventoriesPayload {
			seen++
		}
	}
}

// The clusters of an inventory that is deleted stay, and are builtin from then on.
func TestReleaseInventoryClusters(t *testing.T) {
	ctx, s := context.Background(), storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	for name, inv := range map[string]string{"c1": "cmdb", "c2": "cmdb", "c3": "other"} {
		storetest.Exec(t, s, `INSERT INTO clusters (name, labels, argocd_instance, argocd_endpoint, auth_strategy, state, inventory_source, inventory_missing, inventory_note)
			VALUES ($1, '{"env": "prod"}', 'a1', '{"server": "https://10.0.0.1:6443"}', 'exec', 'READY', $2, true, 'a note')`, name, inv)
	}
	var before, after []store.Cluster
	if err := s.InTx(ctx, func(tx *store.Tx) (err error) { before, after, err = tx.ReleaseInventoryClusters("cmdb"); return err }); err != nil {
		t.Fatal(err)
	}
	if len(before) != 2 || len(after) != 2 || before[0].Name != "c1" || before[0].InventorySource != "cmdb" {
		t.Fatalf("before = %+v, after = %+v", before, after)
	}
	for i, want := range []string{"c1", "c2"} {
		c, err := s.GetCluster(ctx, want)
		if err != nil || fmt.Sprint(c) != fmt.Sprint(after[i]) || c.InventorySource != "builtin" || c.InventoryMissing || c.InventoryNote != "" ||
			c.Labels["env"] != "prod" || c.RV != before[i].RV+1 {
			t.Errorf("%s = %+v, %v", want, c, err)
		}
	}
	if c, _ := s.GetCluster(ctx, "c3"); c.InventorySource != "other" || !c.InventoryMissing {
		t.Errorf("c3 = %+v", c)
	}
	states, err := s.ClusterStates(ctx)
	if err != nil || len(states) != 3 || states["c1"] != "READY" {
		t.Errorf("states = %v, %v", states, err)
	}
}
