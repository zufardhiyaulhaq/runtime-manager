package store_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func mustTx(t *testing.T, s *store.Store, fn func(*store.Tx) error) {
	t.Helper()
	if err := s.InTx(ctx, fn); err != nil {
		t.Fatal(err)
	}
}

func createAddon(t *testing.T, s *store.Store, name string) store.Addon {
	t.Helper()
	var a store.Addon
	mustTx(t, s, func(tx *store.Tx) (err error) {
		a, err = tx.CreateAddon(store.Addon{Name: name, TargetNamespace: name})
		return err
	})
	return a
}

func createVersion(t *testing.T, s *store.Store, addon, version, status string) store.AddonVersion {
	t.Helper()
	var v store.AddonVersion
	mustTx(t, s, func(tx *store.Tx) (err error) {
		v, err = tx.CreateAddonVersion(store.AddonVersion{
			Addon: addon, Version: version, Status: status,
			Artifact: store.Artifact{RepoURL: "https://charts.example.com", Chart: addon, TargetRevision: version},
		})
		return err
	})
	return v
}

// seedCluster adds an ArgoCD instance (if missing) and a cluster in a state.
func seedCluster(t *testing.T, s *store.Store, name, state string, labels string) {
	t.Helper()
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com') ON CONFLICT DO NOTHING`)
	storetest.Exec(t, s, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state, labels) VALUES ($1, 'a1', 'serviceaccount-token', $2, $3::jsonb)`, name, state, labels)
}

func seedInstance(t *testing.T, s *store.Store, cluster, addon, version string, desired bool) {
	t.Helper()
	storetest.Exec(t, s, `INSERT INTO instances (cluster, instance, addon, namespace, version, desired) VALUES ($1, $2, $2, $2, $3, $4)`, cluster, addon, version, desired)
}

func TestUpdateBumpsRV(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	a := createAddon(t, s, "a")
	if a.RV != 1 {
		t.Fatalf("rv = %d, want 1", a.RV)
	}
	a.Category = "certificates"
	mustTx(t, s, func(tx *store.Tx) (err error) { a, err = tx.UpdateAddon(a, 1); return err })
	if a.RV != 2 || a.Category != "certificates" {
		t.Errorf("after update: %+v", a)
	}
}

func TestUpdateStaleRVConflicts(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	a := createAddon(t, s, "a")
	err := s.InTx(ctx, func(tx *store.Tx) error { _, err := tx.UpdateAddon(a, a.RV-1); return err })
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	got, _ := s.GetAddon(ctx, "a")
	if got.RV != 1 {
		t.Errorf("rv = %d, want unchanged 1", got.RV)
	}
	err = s.InTx(ctx, func(tx *store.Tx) error { _, err := tx.UpdateAddon(store.Addon{Name: "zz"}, 1); return err })
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing addon: err = %v, want ErrNotFound", err)
	}
}

func TestCreateDuplicateExists(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	createAddon(t, s, "a")
	err := s.InTx(ctx, func(tx *store.Tx) error {
		_, err := tx.CreateAddon(store.Addon{Name: "a", TargetNamespace: "a"})
		return err
	})
	if !errors.Is(err, store.ErrExists) {
		t.Fatalf("err = %v, want ErrExists", err)
	}
}

func TestSetDefaultDemotesPrevious(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	createAddon(t, s, "a")
	createVersion(t, s, "a", "1.0.0", "default")
	v2 := createVersion(t, s, "a", "2.0.0", "available")
	v2.Status = "default"
	mustTx(t, s, func(tx *store.Tx) (err error) { _, err = tx.UpdateAddonVersion(v2, v2.RV); return err })
	v1, err := s.GetAddonVersion(ctx, "a", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if v1.Status != "available" {
		t.Errorf("v1 status = %s, want available", v1.Status)
	}
}

func TestDeleteAddonInUse(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	createAddon(t, s, "a")
	createAddon(t, s, "b")
	seedCluster(t, s, "c1", "READY", `{}`)
	seedInstance(t, s, "c1", "a", "1.0.0", false)
	err := s.InTx(ctx, func(tx *store.Tx) error { return tx.DeleteAddon("a", 1) })
	if !errors.Is(err, store.ErrInUse) {
		t.Fatalf("err = %v, want ErrInUse", err)
	}
	mustTx(t, s, func(tx *store.Tx) error { return tx.DeleteAddon("b", 1) })
}

func TestDeleteVersionInUse(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	createAddon(t, s, "a")
	createVersion(t, s, "a", "1.1.0", "available")
	createVersion(t, s, "a", "1.2.0", "available")
	seedCluster(t, s, "c1", "READY", `{}`)
	seedInstance(t, s, "c1", "a", "1.2.0", true)
	err := s.InTx(ctx, func(tx *store.Tx) error { return tx.DeleteAddonVersion("a", "1.2.0", 1) })
	if !errors.Is(err, store.ErrInUse) {
		t.Fatalf("err = %v, want ErrInUse", err)
	}
	mustTx(t, s, func(tx *store.Tx) error { return tx.DeleteAddonVersion("a", "1.1.0", 1) })
}

func TestDeleteOverlayMatchingEnabled(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	createAddon(t, s, "a")
	seedCluster(t, s, "c1", "READY", `{"env":"prod"}`)
	mustTx(t, s, func(tx *store.Tx) error {
		_, err := tx.CreateOverlay(store.Overlay{Addon: "a", Name: "prod", Selector: "env=prod", Values: map[string]any{"r": 1}})
		return err
	})
	seedInstance(t, s, "c1", "a", "1.0.0", true)
	err := s.InTx(ctx, func(tx *store.Tx) error { return tx.DeleteOverlay("a", "prod", 1) })
	if !errors.Is(err, store.ErrInUse) {
		t.Fatalf("enabled instance: err = %v, want ErrInUse", err)
	}
	storetest.Exec(t, s, `UPDATE instances SET desired = false`)
	mustTx(t, s, func(tx *store.Tx) error { return tx.DeleteOverlay("a", "prod", 1) })
}

func TestDeleteArgoCDInUse(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	seedCluster(t, s, "c1", "READY", `{}`)
	err := s.InTx(ctx, func(tx *store.Tx) error { return tx.DeleteArgoCDInstance("a1", 1) })
	if !errors.Is(err, store.ErrInUse) {
		t.Fatalf("READY cluster: err = %v, want ErrInUse", err)
	}
	storetest.Exec(t, s, `UPDATE clusters SET state = 'OFFBOARDED'`)
	mustTx(t, s, func(tx *store.Tx) error { return tx.DeleteArgoCDInstance("a1", 1) })
}

func TestArgoCDInstanceCRUD(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	var i store.ArgoCDInstance
	mustTx(t, s, func(tx *store.Tx) (err error) {
		i, err = tx.CreateArgoCDInstance(store.ArgoCDInstance{Name: "a2", URL: "https://argocd-2.example.com"})
		return err
	})
	if i.Namespace != "argocd" || i.Status != "active" || i.RV != 1 {
		t.Errorf("defaults = %+v", i)
	}
	i.Status = "draining"
	mustTx(t, s, func(tx *store.Tx) (err error) { i, err = tx.UpdateArgoCDInstance(i, 1); return err })
	if i.Status != "draining" || i.RV != 2 {
		t.Errorf("after update = %+v", i)
	}
}

func TestAuditRolledBackWithTx(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	boom := errors.New("boom")
	err := s.InTx(ctx, func(tx *store.Tx) error {
		if err := tx.Audit(store.AuditEntry{Actor: "u", Action: "create", ObjectKind: "addon", ObjectKey: "a"}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	rows, _, err := s.ListAudit(ctx, store.AuditFilter{}, store.Page{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Errorf("audit rows = %d, want 0", len(rows))
	}
}

func TestAuditFilter(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	mustTx(t, s, func(tx *store.Tx) error {
		_ = tx.Audit(store.AuditEntry{Actor: "u1", Action: "create", ObjectKind: "addon", ObjectKey: "a", After: map[string]any{"x": 1}})
		return tx.Audit(store.AuditEntry{Actor: "u2", Action: "create", ObjectKind: "addon", ObjectKey: "b"})
	})
	rows, _, err := s.ListAudit(ctx, store.AuditFilter{Object: "addon/a"}, store.Page{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Actor != "u1" {
		t.Errorf("rows = %+v", rows)
	}
}

func TestListCursor(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	for i := 0; i < 5; i++ {
		createAddon(t, s, fmt.Sprintf("a%d", i))
	}
	var names []string
	cursor, pages := "", 0
	for {
		items, next, err := s.ListAddons(ctx, store.Page{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, a := range items {
			names = append(names, a.Name)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if pages != 3 || fmt.Sprint(names) != "[a0 a1 a2 a3 a4]" {
		t.Errorf("pages = %d names = %v", pages, names)
	}
}

func TestPutInstanceCreateTwiceConflicts(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	createAddon(t, s, "a")
	createVersion(t, s, "a", "1.0.0", "default")
	seedCluster(t, s, "c1", "READY", `{}`)
	i := store.Instance{Cluster: "c1", Instance: "a", Addon: "a", Namespace: "a", Version: "1.0.0", Desired: true, Generation: 1}
	mustTx(t, s, func(tx *store.Tx) error { _, err := tx.PutInstance(i); return err })
	err := s.InTx(ctx, func(tx *store.Tx) error { _, err := tx.PutInstance(i); return err })
	if !errors.Is(err, store.ErrExists) {
		t.Fatalf("second create: err = %v, want ErrExists", err)
	}
}

func TestPutInstanceStaleRVConflicts(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	createAddon(t, s, "a")
	createVersion(t, s, "a", "1.0.0", "default")
	seedCluster(t, s, "c1", "READY", `{}`)
	var cur store.Instance
	mustTx(t, s, func(tx *store.Tx) (err error) {
		cur, err = tx.PutInstance(store.Instance{Cluster: "c1", Instance: "a", Addon: "a", Namespace: "a", Version: "1.0.0", Desired: true, Generation: 1})
		return err
	})
	next := cur
	next.Generation = 2
	mustTx(t, s, func(tx *store.Tx) error { _, err := tx.PutInstance(next); return err })
	err := s.InTx(ctx, func(tx *store.Tx) error { _, err := tx.PutInstance(next); return err }) // next.RV is now stale
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale update: err = %v, want ErrConflict", err)
	}
}
