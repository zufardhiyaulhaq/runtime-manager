package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func createSource(t *testing.T, s *store.Store, name string) store.CatalogSource {
	t.Helper()
	var out store.CatalogSource
	if err := s.InTx(context.Background(), func(tx *store.Tx) (err error) {
		out, err = tx.CreateCatalogSource(store.CatalogSource{Name: name, Type: "git", URL: "https://git.example.com/c.git",
			Branch: "main", Path: "catalog", IntervalSeconds: 300, TokenRef: "db://x"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCatalogSourceRows(t *testing.T) {
	ctx, s := context.Background(), storetest.New(t)
	b := createSource(t, s, "b")
	createSource(t, s, "a")
	if b.RV != 1 || b.CreatedAt.IsZero() || b.UpdatedAt.IsZero() {
		t.Errorf("created = %+v", b)
	}
	if got, err := s.GetCatalogSource(ctx, "b"); err != nil || got != b {
		t.Errorf("Get = %+v, %v, want %+v", got, err, b)
	}
	list, err := s.ListCatalogSources(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "a" || list[1].Name != "b" {
		t.Errorf("List = %+v, %v", list, err)
	}
	in := func(f func(*store.Tx) error) error { return s.InTx(ctx, f) }
	if err := in(func(tx *store.Tx) error {
		names, err := tx.CatalogSourceNames()
		if len(names) != 2 {
			t.Errorf("names = %v", names)
		}
		return err
	}); err != nil {
		t.Error(err)
	}
	if err := in(func(tx *store.Tx) error { _, err := tx.CreateCatalogSource(b); return err }); !errors.Is(err, store.ErrExists) {
		t.Errorf("second create = %v, want ErrExists", err)
	}

	b.URL, b.Path, b.IntervalSeconds, b.TokenRef = "https://git.example.com/d.git", "", 60, ""
	var upd store.CatalogSource
	if err := in(func(tx *store.Tx) error { _, err := tx.UpdateCatalogSource(b, 7); return err }); !errors.Is(err, store.ErrConflict) {
		t.Errorf("update with an old rv = %v, want ErrConflict", err)
	}
	if err := in(func(tx *store.Tx) (err error) { upd, err = tx.UpdateCatalogSource(b, 1); return err }); err != nil {
		t.Fatal(err)
	}
	if upd.RV != 2 || upd.URL != b.URL || upd.Path != "" || upd.IntervalSeconds != 60 || upd.TokenRef != "" || !upd.CreatedAt.Equal(b.CreatedAt) {
		t.Errorf("updated = %+v", upd)
	}
	if err := in(func(tx *store.Tx) error { return tx.DeleteCatalogSource("b", 1) }); !errors.Is(err, store.ErrConflict) {
		t.Errorf("delete with an old rv = %v, want ErrConflict", err)
	}
	if err := in(func(tx *store.Tx) error { return tx.DeleteCatalogSource("b", 2) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetCatalogSource(ctx, "b"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("read after the delete = %v, want ErrNotFound", err)
	}
	if err := in(func(tx *store.Tx) error { return tx.DeleteCatalogSource("b", 2) }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete = %v, want ErrNotFound", err)
	}
}

// HoldCatalogSource must also see a row that was deleted and made again: its rv
// is 1 again.
func TestHoldCatalogSource(t *testing.T) {
	ctx, s := context.Background(), storetest.New(t)
	hold := func(c store.CatalogSource) error {
		return s.InTx(ctx, func(tx *store.Tx) error { return tx.HoldCatalogSource(c) })
	}
	old := createSource(t, s, "a")
	if err := hold(old); err != nil {
		t.Fatalf("hold of the current row = %v", err)
	}
	if err := s.InTx(ctx, func(tx *store.Tx) error { _, err := tx.UpdateCatalogSource(old, 1); return err }); err != nil {
		t.Fatal(err)
	}
	if err := hold(old); !errors.Is(err, store.ErrConflict) {
		t.Errorf("hold of a changed row = %v, want ErrConflict", err)
	}
	if err := s.InTx(ctx, func(tx *store.Tx) error { return tx.DeleteCatalogSource("a", 2) }); err != nil {
		t.Fatal(err)
	}
	if err := hold(old); !errors.Is(err, store.ErrConflict) {
		t.Errorf("hold of a deleted row = %v, want ErrConflict", err)
	}
	again := createSource(t, s, "a")
	if again.RV != old.RV {
		t.Fatalf("rv = %d, this test needs %d", again.RV, old.RV)
	}
	if err := hold(old); !errors.Is(err, store.ErrConflict) {
		t.Errorf("hold of a row that was made again = %v, want ErrConflict", err)
	}
}

func TestCatalogSourceNotifies(t *testing.T) {
	ctx, s := context.Background(), storetest.New(t)
	conn, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `LISTEN runtime_manager`); err != nil {
		t.Fatal(err)
	}
	next := func(what string) {
		t.Helper()
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		for { // other test packages use the same channel
			n, err := conn.WaitForNotification(wctx)
			if err != nil {
				t.Fatalf("no notification after the %s: %v", what, err)
			}
			if n.Payload == store.CatalogSourcesPayload {
				return
			}
		}
	}
	c := createSource(t, s, "a")
	next("create")
	if err := s.InTx(ctx, func(tx *store.Tx) error { _, err := tx.UpdateCatalogSource(c, 1); return err }); err != nil {
		t.Fatal(err)
	}
	next("update")
	if err := s.InTx(ctx, func(tx *store.Tx) error { return tx.DeleteCatalogSource("a", 2) }); err != nil {
		t.Fatal(err)
	}
	next("delete")
}

func TestSyncStatusInTx(t *testing.T) {
	ctx, s := context.Background(), storetest.New(t)
	boom := errors.New("boom")
	put := func(end error) error {
		return s.InTx(ctx, func(tx *store.Tx) error {
			if err := tx.PutSyncStatus(store.SyncStatus{Kind: store.SyncCatalog, Name: "a", Revision: "r1"}); err != nil {
				return err
			}
			return end
		})
	}
	if err := put(boom); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if l, _ := s.ListSyncStatus(ctx, store.SyncCatalog); len(l) != 0 {
		t.Errorf("a rolled back status is there: %+v", l)
	}
	if err := put(nil); err != nil {
		t.Fatal(err)
	}
	if err := s.InTx(ctx, func(tx *store.Tx) error { return tx.DeleteSyncStatus(store.SyncCatalog, "a") }); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.ListSyncStatus(ctx, store.SyncCatalog); len(l) != 0 {
		t.Errorf("the status is still there: %+v", l)
	}
}

func TestAddonOwners(t *testing.T) {
	ctx, s := context.Background(), storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO addons (name, target_namespace, source) VALUES ('a', 'x', 'api'), ('b', 'x', 'platform')`)
	got, err := s.AddonOwners(ctx)
	if err != nil || len(got) != 2 || got["a"] != "api" || got["b"] != "platform" {
		t.Errorf("AddonOwners = %v, %v", got, err)
	}
}
