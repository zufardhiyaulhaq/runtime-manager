package store_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

func seedLifecycleCluster(t *testing.T, s *store.Store, name string) store.Cluster {
	t.Helper()
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('lc-a1', 'https://argocd.example.com') ON CONFLICT DO NOTHING`)
	var c store.Cluster
	mustTx(t, s, func(tx *store.Tx) (err error) {
		c, err = tx.UpsertCluster(store.Cluster{Name: name, ArgoCDInstance: "lc-a1", AuthStrategy: "serviceaccount-token",
			Endpoint: adapter.Endpoint{Server: "https://old.example.com"}, AuthConfig: json.RawMessage(`{"a":1}`), State: store.ClusterReady})
		return err
	})
	return c
}

func TestMigrate0002Idempotent(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	names := store.MigrationNames()
	if got := names[len(names)-1]; got != "0002_cluster_lifecycle.sql" {
		t.Errorf("last migration = %q", got)
	}
}

func TestOperationParamsRoundTrip(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	seedLifecycleCluster(t, s, "c1")
	var op store.Operation
	mustTx(t, s, func(tx *store.Tx) (err error) {
		op, err = tx.CreateOperation(store.Operation{Kind: "offboard", Cluster: "c1", Actor: "a", Params: json.RawMessage(`{"mode":"orphan"}`)})
		return err
	})
	got, err := s.GetOperation(ctx, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]string
	if err := json.Unmarshal(got.Params, &p); err != nil || p["mode"] != "orphan" {
		t.Errorf("params = %s, err %v", got.Params, err)
	}
	mustTx(t, s, func(tx *store.Tx) (err error) {
		op, err = tx.CreateOperation(store.Operation{Kind: "install", Cluster: "c1", Instance: "i", Actor: "a"})
		return err
	})
	if got, _ := s.GetOperation(ctx, op.ID); strings.ReplaceAll(string(got.Params), " ", "") != "{}" {
		t.Errorf("default params = %s", got.Params)
	}
}

func TestSetClusterLoginBumpsRV(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	c := seedLifecycleCluster(t, s, "c1")
	if err := s.SetClusterError(ctx, "c1", "boom"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetCluster(ctx, "c1"); got.LastError != "boom" || got.RV != c.RV {
		t.Fatalf("SetClusterError: last_error %q rv %d (was %d)", got.LastError, got.RV, c.RV)
	}
	var got store.Cluster
	mustTx(t, s, func(tx *store.Tx) (err error) {
		got, err = tx.SetClusterLogin("c1", adapter.Endpoint{Server: "https://new.example.com", CAData: "Q0E="}, json.RawMessage(`{"b":2}`), "h1")
		return err
	})
	if got.RV != c.RV+1 {
		t.Errorf("rv = %d, want %d", got.RV, c.RV+1)
	}
	if got.Endpoint.Server != "https://new.example.com" || got.Endpoint.CAData != "Q0E=" {
		t.Errorf("endpoint = %+v", got.Endpoint)
	}
	if string(got.AuthConfig) != `{"b": 2}` && string(got.AuthConfig) != `{"b":2}` {
		t.Errorf("auth_config = %s", got.AuthConfig)
	}
	if got.RefsHash != "h1" || got.LastError != "" {
		t.Errorf("refs_hash %q last_error %q", got.RefsHash, got.LastError)
	}
}

func TestSetClusterRefsKeepsRV(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	c := seedLifecycleCluster(t, s, "c1")
	if err := s.SetClusterRefs(ctx, "c1", "h2", "a ref changed"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetCluster(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if got.RV != c.RV {
		t.Errorf("rv = %d, want %d", got.RV, c.RV)
	}
	if got.RefsHash != "h2" || got.LastError != "a ref changed" || got.RefsCheckedAt == nil {
		t.Errorf("got %+v", got)
	}
}
