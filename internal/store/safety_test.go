package store_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func runningOp(t *testing.T, s *store.Store) store.Operation {
	t.Helper()
	seedLifecycleCluster(t, s, "c1")
	var op store.Operation
	mustTx(t, s, func(tx *store.Tx) (err error) {
		op, err = tx.CreateOperation(store.Operation{Kind: "install", Cluster: "c1", Instance: "i", Actor: "a",
			Params: json.RawMessage(`{"x":1}`)})
		return err
	})
	return op
}

func TestMigrate0003Idempotent(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	names := store.MigrationNames()
	if len(names) < 3 || names[2] != "0003_safety.sql" {
		t.Errorf("migrations = %v", names)
	}
	// An old Operation (no started_at) gets started_at = created_at.
	seedLifecycleCluster(t, s, "c1")
	storetest.Exec(t, s, `INSERT INTO operations (kind, cluster, instance, state, created_at) VALUES ('install', 'c1', 'i', 'RUNNING', now() - interval '1 hour')`)
	storetest.Exec(t, s, `UPDATE operations SET started_at = NULL`)
	storetest.Exec(t, s, `UPDATE operations SET started_at = created_at WHERE started_at IS NULL`)
	var same bool
	if err := s.Pool().QueryRow(ctx, `SELECT bool_and(started_at = created_at) FROM operations`).Scan(&same); err != nil || !same {
		t.Errorf("started_at = created_at: %v, err %v", same, err)
	}
}

func TestCreateOperationSetsStartedAtWhenRunning(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	run := runningOp(t, s)
	if run.StartedAt == nil {
		t.Error("RUNNING op has no started_at")
	}
}

func TestReleaseNameRoundTrip(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	createAddon(t, s, "a")
	createVersion(t, s, "a", "1.0.0", "default")
	seedCluster(t, s, "c1", "READY", `{}`)
	i := store.Instance{Cluster: "c1", Instance: "a", Addon: "a", Namespace: "a", Version: "1.0.0", Desired: true, Generation: 1, ReleaseName: "rel-a"}
	var got store.Instance
	mustTx(t, s, func(tx *store.Tx) (err error) { got, err = tx.PutInstance(i); return err })
	if got.ReleaseName != "rel-a" {
		t.Fatalf("insert release_name = %q", got.ReleaseName)
	}
	got.ReleaseName = "rel-b"
	mustTx(t, s, func(tx *store.Tx) (err error) { got, err = tx.PutInstance(got); return err })
	if r, _ := s.GetInstance(ctx, "c1", "a"); r.ReleaseName != "rel-b" {
		t.Errorf("update release_name = %q", r.ReleaseName)
	}
}

func TestSetInstanceManagementModeBumpsRV(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	createAddon(t, s, "a")
	createVersion(t, s, "a", "1.0.0", "default")
	seedCluster(t, s, "c1", "READY", `{}`)
	var got store.Instance
	mustTx(t, s, func(tx *store.Tx) (err error) {
		got, err = tx.PutInstance(store.Instance{Cluster: "c1", Instance: "a", Addon: "a", Namespace: "a", Version: "1.0.0", Desired: true, Generation: 1, ManagementMode: "IMPORTED"})
		return err
	})
	mustTx(t, s, func(tx *store.Tx) error { return tx.SetInstanceManagementMode("c1", "a", "MANAGED") })
	r, _ := s.GetInstance(ctx, "c1", "a")
	if r.ManagementMode != "MANAGED" || r.RV != got.RV+1 {
		t.Errorf("mode %q rv %d (was %d)", r.ManagementMode, r.RV, got.RV)
	}
}

func TestBreakerTripAndReset(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	seedLifecycleCluster(t, s, "c1")
	if err := s.TripDeleteBreaker(ctx, "lc-a1", "too many deletes"); err != nil {
		t.Fatal(err)
	}
	a, _ := s.GetArgoCDInstance(ctx, "lc-a1")
	if a.DeleteBreakerTrippedAt == nil || a.DeleteBreakerMessage != "too many deletes" {
		t.Fatalf("after trip: %+v", a)
	}
	got, err := s.ResetDeleteBreaker(ctx, "lc-a1")
	if err != nil || got.DeleteBreakerTrippedAt != nil || got.DeleteBreakerMessage != "" {
		t.Fatalf("after reset: %+v, err %v", got, err)
	}
	if _, err := s.ResetDeleteBreaker(ctx, "nope"); err != store.ErrNotFound {
		t.Errorf("reset unknown: err = %v", err)
	}
}

func TestReplaceOrphansKeepsFirstSeen(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	seedLifecycleCluster(t, s, "c1")
	first := []store.Orphan{{Project: "addons-c1", Name: "c1-a"}, {Project: "addons-c1", Name: "c1-b"}}
	if err := s.ReplaceOrphans(ctx, "lc-a1", "c1", first); err != nil {
		t.Fatal(err)
	}
	before, _, err := s.ListOrphans(ctx, store.OrphanFilter{}, store.Page{})
	if err != nil || len(before) != 2 {
		t.Fatalf("list = %+v, err %v", before, err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := s.ReplaceOrphans(ctx, "lc-a1", "c1", []store.Orphan{{Project: "addons-c1", Name: "c1-a"}}); err != nil {
		t.Fatal(err)
	}
	after, _, _ := s.ListOrphans(ctx, store.OrphanFilter{Cluster: "c1", ArgoCDInstance: "lc-a1"}, store.Page{})
	if len(after) != 1 || after[0].Name != "c1-a" || after[0].Cluster != "c1" || after[0].ArgoCDInstance != "lc-a1" {
		t.Fatalf("after = %+v", after)
	}
	if !after[0].FirstSeen.Equal(before[0].FirstSeen) || !after[0].LastSeen.After(before[0].LastSeen) {
		t.Errorf("first_seen %v (was %v), last_seen %v (was %v)", after[0].FirstSeen, before[0].FirstSeen, after[0].LastSeen, before[0].LastSeen)
	}
	n, err := s.CountOrphans(ctx)
	if err != nil || n["lc-a1"] != 1 {
		t.Errorf("count = %v, err %v", n, err)
	}
	if err := s.ReplaceOrphans(ctx, "lc-a1", "c1", nil); err != nil {
		t.Fatal(err)
	}
	if left, _, _ := s.ListOrphans(ctx, store.OrphanFilter{}, store.Page{}); len(left) != 0 {
		t.Errorf("left = %+v", left)
	}
}

func TestListOrphansPagesInTupleOrder(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	for _, n := range []string{"lc-a", "lc-a1"} {
		storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ($1, 'https://argocd.example.com')`, n)
		if err := s.ReplaceOrphans(ctx, n, "c-"+n, []store.Orphan{{Project: "p", Name: "n1"}, {Project: "p", Name: "n2"}}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"lc-a/n1", "lc-a/n2", "lc-a1/n1", "lc-a1/n2"}
	var got []string
	cursor := ""
	for i := 0; i < 10; i++ {
		items, next, err := s.ListOrphans(ctx, store.OrphanFilter{}, store.Page{Limit: 1, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range items {
			got = append(got, o.ArgoCDInstance+"/"+o.Name)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestReplaceOrphansLeavesOthersAlone(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	for _, n := range []string{"x", "y"} {
		storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ($1, 'https://argocd.example.com')`, n)
	}
	o := func(n string) []store.Orphan { return []store.Orphan{{Project: "p", Name: n}} }
	for _, c := range []struct{ a, c, n string }{{"x", "c1", "a"}, {"x", "c2", "b"}, {"y", "c1", "c"}} {
		if err := s.ReplaceOrphans(ctx, c.a, c.c, o(c.n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ReplaceOrphans(ctx, "x", "c1", nil); err != nil {
		t.Fatal(err)
	}
	left, _, _ := s.ListOrphans(ctx, store.OrphanFilter{}, store.Page{})
	if len(left) != 2 || left[0].Name != "b" || left[1].Name != "c" {
		t.Errorf("left = %+v", left)
	}
}

func TestSupersedeRunningEndsOnlyThisInstance(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	run := runningOp(t, s)
	var elsewhere store.Operation
	mustTx(t, s, func(tx *store.Tx) (err error) {
		elsewhere, err = tx.CreateOperation(store.Operation{Kind: "install", Cluster: "c1", Instance: "j", Actor: "a"})
		return err
	})
	mustTx(t, s, func(tx *store.Tx) error { return tx.SupersedeRunning("c1", "i") })
	if got, _ := s.GetOperation(ctx, run.ID); got.State != store.OpSuperseded || got.FinishedAt == nil {
		t.Errorf("op of the instance = %+v", got)
	}
	if got, _ := s.GetOperation(ctx, elsewhere.ID); got.State != store.OpRunning {
		t.Errorf("op of another instance = %s", got.State)
	}
}
