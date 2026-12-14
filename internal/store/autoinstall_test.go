package store_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// Nothing is installed on the clusters that were READY before the upgrade.
func TestMigrate0011NoInstallsOnExistingClusters(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t)
	migrateTo(t, s, 10)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	storetest.Exec(t, s, `INSERT INTO addons (name, target_namespace, install_selector) VALUES ('a', 'a', 'env=prod')`)
	storetest.Exec(t, s, `INSERT INTO clusters (name, env, provider, labels, argocd_instance, argocd_endpoint, auth_strategy, state, updated_at)
		VALUES ('c1', '', '', '{"env": "prod"}', 'a1', '{"server": "https://10.0.0.1:6443"}', 'exec', 'READY', now() - interval '1 day')`)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	c := cluster(t, s, "c1")
	if c.AutoInstallSince != nil || c.AutoInstallErrors == nil || len(c.AutoInstallErrors) != 0 {
		t.Errorf("since %v, errors %v", c.AutoInstallSince, c.AutoInstallErrors)
	}
	if names, err := s.ClustersWaitingForAutoInstalls(ctx, 0); err != nil || len(names) != 0 {
		t.Errorf("waiting: %v, err %v", names, err)
	}
}

func startInstalls(t *testing.T, s *store.Store, name string) store.Cluster {
	t.Helper()
	var c store.Cluster
	mustTx(t, s, func(tx *store.Tx) (err error) {
		if _, err = tx.SetClusterState(name, store.ClusterReady); err != nil {
			return err
		}
		c, err = tx.StartAutoInstalls(name)
		return err
	})
	if c.AutoInstallSince == nil {
		t.Fatal("the cluster does not wait for its installs")
	}
	return c
}

func TestAutoInstallColumns(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	upsertOrigin(t, s, "c1", "", store.ClusterOnboarding)
	storetest.Exec(t, s, `INSERT INTO addons (name, target_namespace) VALUES ('a', 'a'), ('b', 'b')`)
	first := startInstalls(t, s, "c1")
	waiting := func(age time.Duration) []string {
		t.Helper()
		names, err := s.ClustersWaitingForAutoInstalls(ctx, age)
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	if got := waiting(time.Minute); len(got) != 0 {
		t.Errorf("waiting for more than a minute: %v", got)
	}
	if got := waiting(0); !slices.Equal(got, []string{"c1"}) {
		t.Errorf("waiting = %v", got)
	}
	finish := func(since time.Time, failed ...store.AutoInstallError) (c store.Cluster, err error) {
		err = s.InTx(ctx, func(tx *store.Tx) (err error) { c, err = tx.FinishAutoInstalls("c1", since, failed); return err })
		return c, err
	}
	waits := func(since time.Time) (ok bool) {
		t.Helper()
		mustTx(t, s, func(tx *store.Tx) (err error) { ok, err = tx.WaitsForAutoInstalls("c1", since); return err })
		return ok
	}
	failed := []store.AutoInstallError{{Addon: "b", Error: "x"}, {Addon: "a", Error: "y"}}

	// Another life of the name.
	if _, err := finish(first.AutoInstallSince.Add(-time.Second), failed...); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("finish of another life: %v", err)
	}
	if waits(first.AutoInstallSince.Add(-time.Second)) || !waits(*first.AutoInstallSince) {
		t.Error("WaitsForAutoInstalls takes one life for another")
	}

	c, err := finish(*first.AutoInstallSince, failed...)
	if err != nil || c.AutoInstallSince != nil || !slices.Equal(c.AutoInstallErrors, failed) || c.RV != first.RV {
		t.Errorf("finish: %+v, err %v", c, err)
	}
	if _, err := finish(*first.AutoInstallSince); !errors.Is(err, store.ErrNotFound) || waits(*first.AutoInstallSince) {
		t.Errorf("a second finish: %v", err)
	}

	// An older build offboards the cluster and onboards the name again. It knows
	// nothing of the columns.
	startInstalls(t, s, "c1")
	storetest.Exec(t, s, `UPDATE clusters SET state = 'OFFBOARDING'`)
	if c := cluster(t, s, "c1"); c.AutoInstallSince != nil || len(c.AutoInstallErrors) != 0 {
		t.Errorf("OFFBOARDING: since %v, errors %v", c.AutoInstallSince, c.AutoInstallErrors)
	}
	for _, state := range []string{"OFFBOARDED", "ONBOARDING", "READY"} {
		storetest.Exec(t, s, `UPDATE clusters SET state = $1`, state)
	}
	if got := waiting(0); len(got) != 0 {
		t.Errorf("after the older build: waiting = %v", got)
	}
}
