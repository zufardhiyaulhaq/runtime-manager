package reconcile_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/driver/argocdhelm"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// fleet makes READY clusters c001 and so on, each with the same instances
// a01 and so on, all installed (no Operation runs). c1 of newEnv goes away.
func (e *env) fleet(clusters, perCluster int) {
	e.t.Helper()
	storetest.Exec(e.t, e.store, `DELETE FROM clusters WHERE name = 'c1'`)
	for i := range perCluster {
		e.addon(fmt.Sprintf("a%02d", i+1), "cascade")
	}
	for i := range clusters {
		cl := fmt.Sprintf("c%03d", i+1)
		e.cluster(cl)
		for j := range perCluster {
			e.row(cl, fmt.Sprintf("a%02d", j+1))
		}
	}
}

// row makes a MANAGED instance of the addon with its name. No Operation runs.
func (e *env) row(cluster, addon string) {
	e.t.Helper()
	err := e.store.InTx(bg, func(tx *store.Tx) error {
		_, err := tx.PutInstance(store.Instance{Cluster: cluster, Instance: addon, Addon: addon, Namespace: addon, Version: "1.0.0", Desired: true, Generation: 1})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

// healthyFleet is fleet with every Application installed and healthy.
func (e *env) healthyFleet(clusters, perCluster int) *reconcile.Manager {
	e.t.Helper()
	e.fleet(clusters, perCluster)
	m := reconcile.New(e.deps)
	e.pass(m)
	for n := range e.argo.Apps() {
		e.healthy(n)
	}
	e.pass(m)
	if n := len(e.argo.Apps()); n != clusters*perCluster {
		e.t.Fatalf("%d Applications, want %d", n, clusters*perCluster)
	}
	return m
}

// A pass with nothing to change reads the project, the Application list and the
// record of each cluster, and no Application by itself.
func TestPassCallsPerCluster(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	m := e.healthyFleet(20, 10)
	before, _ := e.argo.Total()
	e.pass(m)
	after, _ := e.argo.Total()
	if n := after - before; n > 3*20 {
		t.Errorf("%d ArgoCD calls for 20 clusters with 10 instances, want at most 60", n)
	}
	for _, i := range []string{"a01", "a10"} {
		if got := e.stateOf("c020", i); got != store.StateReady {
			t.Errorf("c020-%s = %s", i, got)
		}
	}
}

// A pass works on the clusters of one ArgoCD at the same time, up to
// cluster_concurrency. The fake holds the calls until 10 are there, so the test
// does not measure time. With a concurrency of 1, one call is there at a time.
func TestPassWorksOnClustersInParallel(t *testing.T) {
	e := newEnv(t, config.Reconcile{ClusterConcurrency: 10})
	pool := e.healthyFleet(20, 10)
	e.argo.Gather(10, 30*time.Second)
	e.pass(pool)
	if _, most := e.argo.Total(); most != 10 {
		t.Errorf("concurrency 10: %d calls at the same time, want 10", most)
	}

	e.deps.Config.ClusterConcurrency = 1
	one := reconcile.New(e.deps)
	e.pass(one) // its first pass also scans for orphans, with calls one by one
	// The first call stays alone for half a second. A second one has that time to
	// come, and the delay makes the later ones overlap too.
	e.argo.Delay(5 * time.Millisecond)
	e.argo.Gather(2, 500*time.Millisecond)
	e.pass(one)
	if _, most := e.argo.Total(); most != 1 {
		t.Errorf("concurrency 1: %d calls at the same time, want 1", most)
	}
}

// One ArgoCD gets at most cluster_concurrency clusters at the same time. All
// workers together use at most half of the database connections.
func TestClusterLimit(t *testing.T) {
	for _, tc := range []struct{ conns, concurrency, workers, want int }{
		{20, 10, 0, 10}, {20, 10, 1, 10}, {20, 3, 1, 3}, {20, 10, 2, 5}, {20, 10, 30, 1},
		{4, 10, 1, 2}, {1, 10, 1, 1}, {100, 10, 2, 10},
		{20, 0, 1, 10}, // a config that was not loaded from a file
	} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			t.Setenv(storetest.URLEnv, fmt.Sprintf("%s&pool_max_conns=%d", storetest.URL(t), tc.conns))
			e := newEnv(t, config.Reconcile{ClusterConcurrency: tc.concurrency})
			if got := reconcile.New(e.deps).ClusterLimit(tc.workers); got != tc.want {
				t.Errorf("limit = %d, want %d", got, tc.want)
			}
		})
	}
	e := newEnv(t, config.Reconcile{ClusterConcurrency: 3})
	e.fleet(12, 1)
	e.argo.Delay(10 * time.Millisecond)
	e.pass(reconcile.New(e.deps))
	if _, most := e.argo.Total(); most != 3 {
		t.Errorf("%d calls at the same time, want 3", most)
	}
}

// The cluster locks of the workers are shared out too: each ArgoCD has its own
// slots, at least 1.
func TestPushSlots(t *testing.T) {
	m := reconcile.New(newEnv(t, config.Reconcile{}).deps)
	for workers, want := range map[int]int{0: 4, 1: 4, 2: 2, 4: 1, 9: 1} {
		if got := m.PushSlots(workers); got != want {
			t.Errorf("%d workers: %d slots, want %d", workers, got, want)
		}
	}
}

// With many ArgoCD instances, each one with its slot, the calls of users still get
// 2 of the connections for cluster locks.
func TestPushSlotsLeaveLocksForTheAPI(t *testing.T) {
	for workers, want := range map[int]int{1: 4, 4: 4, 6: 6, 8: 6, 12: 6} {
		m := reconcile.New(newEnv(t, config.Reconcile{}).deps)
		got := m.HeldLocks(workers)
		if got != want || got > store.LockConnections-2 {
			t.Errorf("%d workers hold %d locks, want %d of %d", workers, got, want, store.LockConnections)
		}
	}
}

// Slow writes hold database connections. The API still gets one.
func TestPassLeavesConnectionsForTheAPI(t *testing.T) {
	t.Setenv(storetest.URLEnv, storetest.URL(t)+"&pool_max_conns=4")
	e := newEnv(t, config.Reconcile{ClusterConcurrency: 10})
	e.fleet(5, 1)
	m := reconcile.New(e.deps)
	e.argo.Delay(300 * time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- m.Pass(bg, "a1") }()
	slowest := time.Duration(0)
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			if slowest > 200*time.Millisecond {
				t.Errorf("a query waited %s for a connection", slowest)
			}
			return
		default:
		}
		start := time.Now()
		if err := e.store.Ping(bg); err != nil {
			t.Fatal(err)
		}
		slowest = max(slowest, time.Since(start))
		time.Sleep(2 * time.Millisecond)
	}
}

// A CA that many clusters share changes, so all of them push their login. The
// calls of users still get a cluster lock at once, and every cluster is done in
// this pass.
func TestRefreshInAPoolLeavesLocks(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: time.Nanosecond})
	e.refreshCluster(true)
	for i := range 12 {
		storetest.Exec(t, e.store, `INSERT INTO clusters (name, argocd_instance, state, auth_strategy, auth_config, argocd_endpoint, record_servers)
			SELECT $1, argocd_instance, state, auth_strategy, auth_config, jsonb_set(argocd_endpoint, '{server}', to_jsonb($2::text)), ARRAY[$2::text] FROM clusters WHERE name = 'c1'`,
			fmt.Sprintf("r%02d", i), fmt.Sprintf("https://10.0.1.%d:6443", i))
	}
	m := reconcile.New(e.deps)
	e.pass(m) // stores the hash
	if err := e.creds.Put(bg, caRef, []byte("ca-two")); err != nil {
		t.Fatal(err)
	}
	e.argo.Delay(300 * time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- m.Pass(bg, "a1") }()
	slowest := time.Duration(0)
	for running := true; running; {
		start := time.Now()
		unlock, err := e.store.LockCluster(bg, "a-user")
		if err != nil {
			t.Fatal(err)
		}
		unlock()
		slowest = max(slowest, time.Since(start))
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			running = false
		case <-time.After(2 * time.Millisecond):
		}
	}
	if slowest > 200*time.Millisecond {
		t.Errorf("a user waited %s for a lock", slowest)
	}
	for server, c := range e.argo.Clusters() {
		if string(c.Config.TLSClientConfig.CAData) != "ca-two" {
			t.Errorf("%s has not the new CA", server)
		}
	}
	if n := len(e.argo.Clusters()); n != 13 {
		t.Errorf("%d records, want 13", n)
	}
}

// uninstall starts the uninstall of an instance.
func (e *env) uninstall(cluster, name string) *store.Operation {
	e.t.Helper()
	i, err := e.store.GetInstance(bg, cluster, name)
	if err != nil {
		e.t.Fatal(err)
	}
	_, op, err := e.svc.Delete(bg, admin, cluster, name, i.RV)
	if err != nil {
		e.t.Fatal(err)
	}
	return op
}

// ArgoCD leaves out of a list what the token may not see. An Application that
// is missing in the list is read by name before anything is decided.
func TestFilteredListIsNoProof(t *testing.T) {
	for name, denied := range map[string]bool{"the read finds it": false, "the read is denied": true} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, config.Reconcile{OperationTimeout: time.Hour})
			m := e.healthyFleet(1, 2)
			e.argo.SlowCascadeDelete()
			for _, n := range []string{"c001-a01", "c001-a02"} {
				e.argo.Hide(n)
				if denied {
					e.argo.Break("GET", n, 403, 7)
				}
			}
			op := e.uninstall("c001", "a02")
			const create = "POST /api/v1/applications"
			before := e.argo.Calls(create)
			for range 3 {
				e.pass(m)
			}
			if n := e.argo.Calls(create) - before; n != 0 {
				t.Errorf("%d creates of an Application that exists", n)
			}
			if got := e.op(op.ID); got.State != store.OpRunning {
				t.Errorf("uninstall = %s %q, want RUNNING", got.State, got.Message)
			}
			if _, ok := e.app("c001-a02"); !ok {
				t.Fatal("c001-a02 is gone")
			}
			if denied {
				return
			}
			if got := e.stateOf("c001", "a01"); got != store.StateReady {
				t.Errorf("c001-a01 = %s", got)
			}
			e.argo.FinishDeletes()
			e.pass(m)
			if got := e.op(op.ID); got.State != store.OpSucceeded {
				t.Errorf("uninstall = %s %q, want SUCCEEDED after ArgoCD said that it is gone", got.State, got.Message)
			}
		})
	}
}

// The list is older than the write that follows it. So what a write or a
// delete needs to know is read again right before it.
func TestWriteChecksTheApplicationAgain(t *testing.T) {
	// taken is the Application without our label, as after somebody took it.
	taken := func(e *env, name string) api.Application {
		a, _ := e.app(name)
		a.Metadata.Labels = map[string]string{"team": "x"}
		a.Spec.Source.TargetRevision = "theirs"
		return a
	}
	unchanged := func(t *testing.T, e *env, want api.Application) {
		t.Helper()
		got, ok := e.app(want.Metadata.Name)
		if !ok || got.Spec.Source.TargetRevision != "theirs" || len(e.argo.Deletes()) != 0 {
			t.Errorf("the Application of someone else was changed: there %v, %+v, deletes %v", ok, got.Spec.Source, e.argo.Deletes())
		}
	}
	t.Run("update", func(t *testing.T) {
		e := newEnv(t, config.Reconcile{})
		m := e.healthyFleet(1, 1)
		storetest.Exec(t, e.store, `UPDATE instances SET "values" = '{"replicas":3}'`)
		a := taken(e, "c001-a01")
		e.argo.PutAppAfterList(a)
		e.pass(m)
		unchanged(t, e, a)
	})
	t.Run("uninstall", func(t *testing.T) {
		e := newEnv(t, config.Reconcile{})
		m := e.healthyFleet(1, 1)
		op := e.uninstall("c001", "a01")
		a := taken(e, "c001-a01")
		e.argo.PutAppAfterList(a)
		e.pass(m)
		unchanged(t, e, a)
		if got := e.op(op.ID); got.State != store.OpRunning || !strings.Contains(got.Message, "has no label") {
			t.Errorf("operation = %s %q", got.State, got.Message)
		}
	})
	t.Run("adopt", func(t *testing.T) {
		e, m, _, _, _, _, op := adoptEnv(t)
		e.pass(m)
		a, _ := e.app("c1-legacy")
		synced := api.SyncStatus{Status: "Synced", ComparedTo: api.ComparedTo{Source: a.Spec.Source, Destination: a.Spec.Destination}}
		e.argo.SetStatus("c1-legacy", api.ApplicationStatus{Sync: synced})
		a, _ = e.app("c1-legacy")
		a.Status.Sync.Status = "OutOfSync"
		e.argo.SetManagedResources("c1-legacy", []api.ResourceDiff{deploy(state(1, "", ""), state(2, "", ""))})
		e.argo.PutAppAfterList(a)
		e.pass(m)
		if got, _ := e.app("c1-legacy"); got.Spec.SyncPolicy.Automated != nil {
			t.Errorf("the adopt turned auto-sync on over a difference: %+v", e.op(op.ID))
		}
	})
}

// Only an Application that is surely the one a GET would give is used from the
// list.
func TestListed(t *testing.T) {
	app := func(name, ns, project string) api.Application {
		return api.Application{Metadata: api.ObjectMeta{Name: name, Namespace: ns}, Spec: api.ApplicationSpec{Project: project}}
	}
	apps := []api.Application{
		app("ok", "argocd", "addons-c1"), app("other-ns", "team", "addons-c1"), app("other-project", "argocd", "addons-c2"),
		app("twice", "argocd", "addons-c1"), app("twice", "team", "addons-c1"),
	}
	for _, tc := range []struct {
		ns   string
		want []string
	}{{"argocd", []string{"ok", "twice"}}, {"", []string{"ok", "other-ns"}}} {
		got := slices.Sorted(maps.Keys(reconcile.Listed(apps, "addons-c1", tc.ns)))
		if !slices.Equal(got, tc.want) {
			t.Errorf("namespace %q: %v, want %v", tc.ns, got, tc.want)
		}
	}
}

// Clusters in parallel never send more cascade deletes than the breaker lets
// through, also while one of them trips it.
func TestBreakerHoldsInParallel(t *testing.T) {
	e := newEnv(t, config.Reconcile{MaxCascadeDeletesPerMinute: 3})
	inst, err := e.deps.Registry.Get(bg, "a1")
	if err != nil {
		t.Fatal(err)
	}
	c := e.deps.NewArgoCD(inst)
	// Each read of the row takes a moment, so its answer can be older than a
	// trip in another goroutine. That must not look like a reset.
	storetest.Exec(t, e.store, `ALTER TABLE argocd_instances RENAME TO argocd_rows`)
	storetest.Exec(t, e.store, `CREATE FUNCTION nap() RETURNS boolean VOLATILE LANGUAGE sql AS 'SELECT pg_sleep(random() * 0.01) IS NOT NULL'`)
	storetest.Exec(t, e.store, `CREATE VIEW argocd_instances AS SELECT * FROM argocd_rows WHERE nap()`)
	for round := range 10 {
		m := reconcile.New(e.deps)
		var wg sync.WaitGroup
		var sent, refused atomic.Int32
		for n := range 30 {
			name := fmt.Sprintf("x%02d-%02d", round, n)
			e.argo.PutApp(strayApp(name, "addons-c1"))
			wg.Go(func() {
				switch err := m.DeleteApp(bg, c, "a1", name, "argocd", "addons-c1", true); {
				case err == nil:
					sent.Add(1)
				case errors.Is(err, reconcile.ErrBreakerTripped):
					refused.Add(1)
				default:
					t.Errorf("delete %s: %v", name, err)
				}
			})
		}
		wg.Wait()
		if sent.Load() != 3 || refused.Load() != 27 || !e.tripped() {
			t.Fatalf("round %d: %d deletes sent and %d refused, tripped %v, want 3 and 27 and tripped", round, sent.Load(), refused.Load(), e.tripped())
		}
		if _, err := e.store.ResetDeleteBreaker(bg, "a1"); err != nil {
			t.Fatal(err)
		}
	}
}

// The same through a pass: 12 clusters lose an addon at the same time.
func TestBreakerStopsParallelClusters(t *testing.T) {
	e := newEnv(t, config.Reconcile{MaxCascadeDeletesPerMinute: 3})
	m := e.healthyFleet(12, 1)
	for i := range 12 {
		e.uninstall(fmt.Sprintf("c%03d", i+1), "a01")
	}
	for range 3 {
		e.pass(m)
	}
	if n := len(e.argo.Deletes()); n != 3 || !e.tripped() {
		t.Errorf("%d deletes, tripped %v, want 3 and tripped", n, e.tripped())
	}
}

// When ArgoCD is gone, no new cluster starts, the running ones end, and what
// they wrote does not hide that everything is UNKNOWN.
func TestPassStopsWhenArgoCDIsGone(t *testing.T) {
	e := newEnv(t, config.Reconcile{ClusterConcurrency: 2})
	m := e.healthyFleet(30, 1)
	storetest.Exec(t, e.store, `UPDATE instances SET state = 'APPLYING'`)
	e.argo.Delay(5 * time.Millisecond)
	e.argo.FailNext("GET /api/v1/projects/addons-c003", 502)
	before, _ := e.argo.Total()
	if err := m.Pass(bg, "a1"); err == nil {
		t.Error("no error")
	}
	after, _ := e.argo.Total()
	if n := after - before; n > 15 {
		t.Errorf("%d calls, want the pass to stop at the third cluster", n)
	}
	for i := range 30 {
		if got := e.stateOf(fmt.Sprintf("c%03d", i+1), "a01"); got != store.StateUnknown {
			t.Errorf("c%03d = %s, want UNKNOWN", i+1, got)
		}
	}
}

// After a pass was cancelled and returned, nothing of it goes on.
func TestCancelledPassEndsEverything(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.fleet(30, 2)
	m := reconcile.New(e.deps)
	e.argo.Delay(20 * time.Millisecond)
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	go func() { done <- m.Pass(ctx, "a1") }()
	waitFor(t, 5*time.Second, "a few Applications", func() bool { return len(e.argo.Apps()) >= 5 })
	cancel()
	if err := <-done; err == nil {
		t.Error("a cancelled pass reported success")
	}
	time.Sleep(50 * time.Millisecond) // a call sent before the cancel may arrive now
	n, _ := e.argo.Total()
	time.Sleep(200 * time.Millisecond)
	if after, _ := e.argo.Total(); after != n {
		t.Errorf("%d calls after the pass returned", after-n)
	}
	if apps := len(e.argo.Apps()); apps >= 60 {
		t.Errorf("the pass was not cancelled: %d Applications", apps)
	}
	for i := range 30 {
		if got := e.stateOf(fmt.Sprintf("c%03d", i+1), "a01"); got == store.StateUnknown {
			t.Errorf("c%03d is UNKNOWN, but only this replica stopped", i+1)
		}
	}
}

// heldDriver holds every call until free is closed, and does not know about
// the context of the pass.
type heldDriver struct {
	adapter.Driver
	free          chan struct{}
	calls         atomic.Int32
	running, most atomic.Int32
}

func (d *heldDriver) Application(in adapter.DriverInput) (api.Application, error) {
	d.calls.Add(1)
	d.most.Store(max(d.most.Load(), d.running.Add(1)))
	defer d.running.Add(-1)
	<-d.free
	return d.Driver.Application(in)
}

// An instance that loses its token and gets one again has a new worker. It
// waits until the last pass of the old one ended.
func TestPassesOfOneInstanceNeverOverlap(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	e.row("c1", "a")
	d := &heldDriver{Driver: argocdhelm.New(), free: make(chan struct{})}
	e.svc.Drivers["argocd-helm"] = d
	e.start()
	var once sync.Once
	free := func() { once.Do(func() { close(d.free) }) }
	defer free()
	waitFor(t, 5*time.Second, "a pass", func() bool { return d.calls.Load() == 1 })
	var ref string
	if err := e.store.Pool().QueryRow(bg, `SELECT token_ref FROM argocd_instances WHERE name = 'a1'`).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, e.store, `UPDATE argocd_instances SET token_ref = ''`)
	time.Sleep(300 * time.Millisecond)
	storetest.Exec(t, e.store, `UPDATE argocd_instances SET token_ref = $1`, ref)
	time.Sleep(500 * time.Millisecond)
	if n := d.most.Load(); n != 1 {
		t.Errorf("%d passes at the same time", n)
	}
	free()
	waitFor(t, 5*time.Second, "the new worker", func() bool { _, ok := e.app("c1-a"); return ok })
}

// The order inside one cluster stays: an addon is never before the one it
// depends on, with many clusters at the same time.
func TestDependsOnInAPool(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("base", "cascade")
	e.addon("app", "cascade", "base")
	for i := range 12 {
		cl := fmt.Sprintf("d%02d", i)
		e.cluster(cl)
		for _, a := range []string{"base", "app"} {
			if _, _, _, err := e.svc.Put(bg, admin, cl, a, instances.PutRequest{Addon: a}, nil, instances.PutOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	m := reconcile.New(e.deps)
	e.pass(m)
	if n := len(e.argo.Apps()); n != 12 {
		t.Errorf("%d Applications after the first pass, want only the 12 of base", n)
	}
	for i := range 12 {
		e.healthy(fmt.Sprintf("d%02d-base", i))
	}
	e.pass(m)
	e.pass(m)
	if n := len(e.argo.Apps()); n != 24 {
		t.Errorf("%d Applications, want 24", n)
	}
}

// panicDriver panics for one cluster.
type panicDriver struct{ adapter.Driver }

func (panicDriver) Application(adapter.DriverInput) (api.Application, error) {
	panic("a broken driver")
}

// A panic in the work of one cluster ends the process, so that it is seen and
// another replica takes over. The test runs itself again in a subprocess.
func TestPanicInAClusterEndsTheProcess(t *testing.T) {
	const child = "RUNTIME_MANAGER_TEST_PANIC"
	if os.Getenv(child) != "" {
		st, err := store.Open(bg, storetest.URL(t)+"&search_path="+os.Getenv(child))
		if err != nil {
			t.Fatal(err)
		}
		e := newEnvIn(t, st, config.Reconcile{})
		e.fleet(3, 1)
		e.svc.Drivers["argocd-helm"] = panicDriver{argocdhelm.New()}
		err = reconcile.New(e.deps).Pass(bg, "a1")
		t.Logf("the pass went on: %v", err)
		return
	}
	// The schema belongs to the parent, so it is removed after the panic.
	st := storetest.New(t)
	var schema string
	if err := st.Pool().QueryRow(bg, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestPanicInAClusterEndsTheProcess$", "-test.v")
	cmd.Env = append(os.Environ(), child+"="+schema)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "panic: a broken driver") || strings.Contains(string(out), "the pass went on") {
		t.Errorf("err = %v, want a process that ended with the panic:\n%s", err, out)
	}
}
