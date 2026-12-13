package reconcile_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const listApps = "GET /api/v1/applications"

func strayApp(name, project string) api.Application {
	return api.Application{Metadata: api.ObjectMeta{Name: name}, Spec: api.ApplicationSpec{Project: project}}
}

func (e *env) orphans() []store.Orphan {
	e.t.Helper()
	items, _, err := e.store.ListOrphans(bg, store.OrphanFilter{}, store.Page{})
	if err != nil {
		e.t.Fatal(err)
	}
	return items
}

func orphanNames(os []store.Orphan) []string {
	out := []string{}
	for _, o := range os {
		out = append(out, o.Name)
	}
	return out
}

func TestOrphanReported(t *testing.T) {
	e := newEnv(t, config.Reconcile{OrphanScanInterval: time.Hour})
	e.argo.PutApp(strayApp("c1-stray", "addons-c1"))
	e.argo.PutApp(strayApp("other-app", "addons-c2")) // another project: not listed
	e.start()
	waitFor(t, 5*time.Second, "orphan row", func() bool { return len(e.orphans()) == 1 })
	o := e.orphans()[0]
	if o.ArgoCDInstance != "a1" || o.Cluster != "c1" || o.Project != "addons-c1" || o.Name != "c1-stray" {
		t.Errorf("orphan = %+v", o)
	}
	time.Sleep(300 * time.Millisecond)
	if d := e.argo.Deletes(); len(d) != 0 {
		t.Errorf("deletes = %+v, want none", d)
	}
	if _, ok := e.app("c1-stray"); !ok {
		t.Error("the orphan was removed from ArgoCD")
	}
}

func TestOwnedNotOrphan(t *testing.T) {
	e := newEnv(t, config.Reconcile{OrphanScanInterval: time.Hour})
	e.addon("a", "cascade")
	e.addon("dis", "cascade")
	e.addon("imp", "cascade")
	e.put("a", nil)
	e.put("dis", nil)
	e.put("imp", nil)
	storetest.Exec(t, e.store, `UPDATE instances SET desired = false WHERE instance = 'dis'`)
	storetest.Exec(t, e.store, `UPDATE instances SET management_mode = 'IMPORTED' WHERE instance = 'imp'`)
	for _, n := range []string{"c1-dis", "c1-imp", "c1-namespaces"} {
		e.argo.PutApp(strayApp(n, "addons-c1"))
		e.label(n)
	}
	e.argo.PutApp(strayApp("c1-stray", "addons-c1"))
	e.start()
	waitFor(t, 5*time.Second, "orphan row", func() bool { return len(e.orphans()) > 0 })
	time.Sleep(300 * time.Millisecond)
	if got := orphanNames(e.orphans()); len(got) != 1 || got[0] != "c1-stray" {
		t.Errorf("orphans = %v, want only c1-stray", got)
	}
}

func TestOrphanGoneIsRemoved(t *testing.T) {
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	e := newEnv(t, config.Reconcile{OrphanScanInterval: time.Hour})
	e.deps.Now = func() time.Time { return time.Unix(0, now.Load()) }
	e.argo.PutApp(strayApp("c1-stray", "addons-c1"))
	e.start()
	waitFor(t, 5*time.Second, "orphan row", func() bool { return len(e.orphans()) == 1 })
	first := e.orphans()[0].FirstSeen
	e.argo.RemoveApp("c1-stray")
	now.Add(int64(2 * time.Hour))
	waitFor(t, 5*time.Second, "row removed", func() bool { return len(e.orphans()) == 0 })
	e.argo.PutApp(strayApp("c1-stray", "addons-c1"))
	now.Add(int64(2 * time.Hour))
	waitFor(t, 5*time.Second, "row back", func() bool { return len(e.orphans()) == 1 })
	if !e.orphans()[0].FirstSeen.After(first) {
		t.Error("first_seen did not start again for a new orphan")
	}
}

func TestOrphanScanInterval(t *testing.T) {
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	e := newEnv(t, config.Reconcile{OrphanScanInterval: time.Hour})
	e.deps.Now = func() time.Time { return time.Unix(0, now.Load()) }
	e.argo.PutApp(strayApp("c1-stray", "addons-c1"))
	e.start()
	waitFor(t, 5*time.Second, "first scan", func() bool { return e.argo.Calls(listApps) >= 1 })
	time.Sleep(500 * time.Millisecond) // several passes inside the interval
	if n := e.argo.Calls(listApps); n != 1 {
		t.Errorf("list calls inside the interval = %d, want 1", n)
	}
	now.Add(int64(61 * time.Minute))
	waitFor(t, 5*time.Second, "second scan", func() bool { return e.argo.Calls(listApps) >= 2 })
}

func TestOrphanListErrorKeepsRows(t *testing.T) {
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	e := newEnv(t, config.Reconcile{OrphanScanInterval: time.Hour})
	e.deps.Now = func() time.Time { return time.Unix(0, now.Load()) }
	e.argo.PutApp(strayApp("c1-stray", "addons-c1"))
	e.start()
	waitFor(t, 5*time.Second, "orphan row", func() bool { return len(e.orphans()) == 1 })
	e.argo.FailNext("/api/v1/applications", 500)
	now.Add(int64(2 * time.Hour))
	waitFor(t, 5*time.Second, "failed scan retried", func() bool { return e.argo.Calls(listApps) >= 3 })
	if got := orphanNames(e.orphans()); len(got) != 1 {
		t.Errorf("orphans after a list error = %v, want the old row", got)
	}
}

func TestOrphanMetric(t *testing.T) {
	e := newEnv(t, config.Reconcile{OrphanScanInterval: time.Hour})
	e.argo.PutApp(strayApp("c1-s1", "addons-c1"))
	e.argo.PutApp(strayApp("c1-s2", "addons-c1"))
	m := e.start()
	waitFor(t, 5*time.Second, "2 orphans", func() bool { return len(e.orphans()) == 2 })
	if err := m.Housekeep(bg); err != nil {
		t.Fatal(err)
	}
	if g := testutil.ToFloat64(e.deps.Metrics.OrphanApplications.WithLabelValues("a1")); g != 2 {
		t.Errorf("gauge = %v, want 2", g)
	}
	storetest.Exec(t, e.store, `DELETE FROM orphans`)
	if err := m.Housekeep(bg); err != nil {
		t.Fatal(err)
	}
	if g := testutil.ToFloat64(e.deps.Metrics.OrphanApplications.WithLabelValues("a1")); g != 0 {
		t.Errorf("gauge with no orphans = %v, want 0", g)
	}
}

// TestHousekeepDropsOrphansOfUnreadyClusters: only a READY cluster is
// scanned, so the rows of a cluster that is gone or not READY would never
// change again. Housekeep removes them and the gauge follows.
func TestHousekeepDropsOrphansOfUnreadyClusters(t *testing.T) {
	e := newEnv(t, config.Reconcile{OrphanScanInterval: time.Hour})
	storetest.Exec(t, e.store, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ('c2', 'a1', 'provided-token', 'OFFBOARDING')`)
	for cl, n := range map[string]string{"c1": "c1-keep", "c2": "c2-old", "gone": "gone-old"} {
		if err := e.store.ReplaceOrphans(bg, "a1", cl, []store.Orphan{{Project: "addons-" + cl, Name: n}}); err != nil {
			t.Fatal(err)
		}
	}
	m := reconcile.New(e.deps)
	if err := m.Housekeep(bg); err != nil {
		t.Fatal(err)
	}
	if got := orphanNames(e.orphans()); len(got) != 1 || got[0] != "c1-keep" {
		t.Errorf("orphans after housekeep = %v, want only c1-keep", got)
	}
	if g := testutil.ToFloat64(e.deps.Metrics.OrphanApplications.WithLabelValues("a1")); g != 1 {
		t.Errorf("gauge = %v, want 1", g)
	}
}
