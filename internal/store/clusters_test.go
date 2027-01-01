package store_test

import (
	"encoding/json"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func upsertOrigin(t *testing.T, s *store.Store, name, origin, state string) store.Cluster {
	t.Helper()
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com') ON CONFLICT DO NOTHING`)
	var c store.Cluster
	mustTx(t, s, func(tx *store.Tx) (err error) {
		c, err = tx.UpsertCluster(store.Cluster{Name: name, Labels: map[string]string{"env": "dev"}, ArgoCDInstance: "a1", AuthStrategy: "serviceaccount-token", Origin: origin, State: state})
		return err
	})
	return c
}

// cluster reads a cluster.
func cluster(t *testing.T, s *store.Store, name string) store.Cluster {
	t.Helper()
	c, err := s.GetCluster(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestClusterOriginDefault(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	c := upsertOrigin(t, s, "c1", "", store.ClusterOnboarding)
	if c.Origin != store.OriginOnboarded {
		t.Errorf("origin = %q, want onboarded", c.Origin)
	}
	got, err := s.GetCluster(ctx, "c1")
	if err != nil || got.Origin != "onboarded" {
		t.Errorf("read back = %q, %v", got.Origin, err)
	}
	b, _ := json.Marshal(got)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["origin"] != "onboarded" {
		t.Errorf("json origin = %v", m["origin"])
	}
}

func TestClusterOriginAdopted(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	upsertOrigin(t, s, "c1", store.OriginAdopted, store.ClusterOnboarding)
	got, err := s.GetCluster(ctx, "c1")
	if err != nil || got.Origin != "adopted" {
		t.Errorf("read back = %q, %v", got.Origin, err)
	}
}

func TestClusterOriginRejectsUnknown(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	err := s.InTx(ctx, func(tx *store.Tx) error {
		_, err := tx.UpsertCluster(store.Cluster{Name: "c1", ArgoCDInstance: "a1", Origin: "other"})
		return err
	})
	if err == nil {
		t.Error("an unknown origin was accepted")
	}
}

func TestClusterEventsByOrigin(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	for _, c := range []struct{ name, origin, up, down string }{
		{"c-on", store.OriginOnboarded, "cluster.onboarded", "cluster.offboarded"},
		{"c-ad", store.OriginAdopted, "cluster.adopted", "cluster.released"},
	} {
		upsertOrigin(t, s, c.name, c.origin, store.ClusterOnboarding)
		for _, st := range []string{store.ClusterReady, store.ClusterOffboarding, store.ClusterOffboarded} {
			mustTx(t, s, func(tx *store.Tx) error { _, err := tx.SetClusterState(c.name, st); return err })
		}
		for _, typ := range []string{c.up, c.down} {
			data := oneEvent(t, s, typ, "cluster", c.name, "name", "labels", "state", "path", "origin")
			if data["origin"] != c.origin {
				t.Errorf("%s origin = %v, want %s", typ, data["origin"], c.origin)
			}
		}
	}
	for _, typ := range []string{"cluster.onboarded", "cluster.offboarded", "cluster.adopted", "cluster.released"} {
		if n := len(eventsOf(t, s, typ)); n != 1 {
			t.Errorf("%s events = %d, want 1", typ, n)
		}
	}
}

func TestClusterInventoryMissingEventHasOrigin(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	upsertOrigin(t, s, "c1", store.OriginAdopted, store.ClusterReady)
	if err := s.SetInventoryFlags(ctx, "c1", true, ""); err != nil {
		t.Fatal(err)
	}
	data := oneEvent(t, s, "cluster.inventory_missing", "cluster", "c1", "name", "inventory", "path", "origin")
	if data["origin"] != "adopted" {
		t.Errorf("data = %v", data)
	}
}

func TestClusterOriginAfterOffboarded(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	upsertOrigin(t, s, "c1", store.OriginOnboarded, store.ClusterOffboarded)
	c := upsertOrigin(t, s, "c1", store.OriginAdopted, store.ClusterOnboarding)
	if c.Origin != store.OriginAdopted {
		t.Errorf("origin = %q, want adopted", c.Origin)
	}
	got, err := s.GetCluster(ctx, "c1")
	if err != nil || got.Origin != "adopted" {
		t.Errorf("read back = %q, %v", got.Origin, err)
	}
	c = upsertOrigin(t, s, "c1", "", store.ClusterOffboarded)
	if c.Origin != store.OriginOnboarded {
		t.Errorf("origin = %q, want onboarded", c.Origin)
	}
}

func TestListClustersOriginFilter(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	upsertOrigin(t, s, "a", store.OriginOnboarded, store.ClusterReady)
	upsertOrigin(t, s, "b", store.OriginAdopted, store.ClusterReady)
	upsertOrigin(t, s, "c", store.OriginAdopted, store.ClusterReady)
	names := func(f store.ClusterFilter, p store.Page) ([]string, string) {
		items, next, err := s.ListClusters(ctx, f, p)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range items {
			out = append(out, c.Name)
		}
		return out, next
	}
	if got, _ := names(store.ClusterFilter{}, store.Page{}); len(got) != 3 {
		t.Errorf("no filter = %v", got)
	}
	if got, _ := names(store.ClusterFilter{Origin: "onboarded"}, store.Page{}); len(got) != 1 || got[0] != "a" {
		t.Errorf("onboarded = %v", got)
	}
	got, next := names(store.ClusterFilter{Origin: "adopted"}, store.Page{Limit: 1})
	if len(got) != 1 || got[0] != "b" || next == "" {
		t.Errorf("adopted page 1 = %v next %q", got, next)
	}
	if got, _ = names(store.ClusterFilter{Origin: "adopted"}, store.Page{Limit: 1, Cursor: next}); len(got) != 1 || got[0] != "c" {
		t.Errorf("adopted page 2 = %v", got)
	}
}
