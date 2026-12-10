package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func TestPutNamespaceRVRules(t *testing.T) {
	s := storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url, token_ref) VALUES ('a1', 'http://x', 'db://t')`)
	storetest.Exec(t, s, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ('c1', 'a1', 'provided-token', 'READY')`)
	ctx := context.Background()
	err := s.InTx(ctx, func(tx *store.Tx) error {
		n, err := tx.PutNamespace(store.Namespace{Cluster: "c1", Name: "a", Desired: true, Labels: map[string]string{"k": "v"}})
		if err != nil || n.RV != 1 || n.Labels["k"] != "v" || n.Annotations == nil {
			t.Fatalf("create: %+v %v", n, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A failed statement aborts its transaction, so each refusal gets its own.
	err = s.InTx(ctx, func(tx *store.Tx) error {
		_, err := tx.PutNamespace(store.Namespace{Cluster: "c1", Name: "a", Desired: true})
		return err
	})
	if !errors.Is(err, store.ErrExists) {
		t.Errorf("second create: %v, want ErrExists", err)
	}
	err = s.InTx(ctx, func(tx *store.Tx) error {
		_, err := tx.PutNamespace(store.Namespace{Cluster: "c1", Name: "a", RV: 7})
		return err
	})
	if !errors.Is(err, store.ErrConflict) {
		t.Errorf("stale rv: %v, want ErrConflict", err)
	}
	err = s.InTx(ctx, func(tx *store.Tx) error {
		n, err := tx.PutNamespace(store.Namespace{Cluster: "c1", Name: "a", RV: 1, Desired: false})
		if err != nil || n.RV != 2 || n.Desired {
			t.Errorf("update: %+v %v", n, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	items, next, err := s.ListNamespaces(ctx, "c1", store.Page{})
	if err != nil || len(items) != 1 || next != "" {
		t.Errorf("list: %v %q %v", items, next, err)
	}
}
