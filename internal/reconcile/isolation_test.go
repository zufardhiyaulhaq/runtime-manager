package reconcile_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// One Application that ArgoCD refuses must not block the other instances of
// its cluster, and its Operation must still time out.
func TestRejectedAppIsPerInstance(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusForbidden} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			e := newEnv(t, config.Reconcile{OperationTimeout: 500 * time.Millisecond})
			e.addon("a", "cascade")
			e.addon("b", "cascade")
			e.argo.RejectApp("c1-a", code)
			opA := e.put("a", nil)
			opB := e.put("b", nil)
			e.start()
			waitFor(t, 5*time.Second, "c1-b applied", func() bool { _, ok := e.app("c1-b"); return ok })
			e.healthy("c1-b")
			waitFor(t, 5*time.Second, "b succeeds", func() bool { return e.op(opB.ID).State == store.OpSucceeded })
			waitFor(t, 5*time.Second, "a fails", func() bool { return e.op(opA.ID).State == store.OpFailed })
			if msg := e.op(opA.ID).Message; !strings.Contains(msg, "rejected") {
				t.Errorf("a message = %q", msg)
			}
			a, _ := e.store.GetInstance(bg, "c1", "a")
			if !strings.Contains(a.LastError, "rejected") {
				t.Errorf("a last_error = %q", a.LastError)
			}
			b, _ := e.store.GetInstance(bg, "c1", "b")
			if b.State != store.StateReady {
				t.Errorf("b state = %s", b.State)
			}
		})
	}
}

// An ArgoCD instance whose token cannot be read must not stop the workers
// of the other instances.
func TestBadCredentialDoesNotStopOtherWorkers(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	storetest.Exec(t, e.store, `INSERT INTO argocd_instances (name, url, token_ref) VALUES ('a0', 'https://argocd0.example.com', 'db://argocd/a0/token')`)
	e.addon("a", "cascade")
	e.put("a", nil)
	e.start()
	waitFor(t, 5*time.Second, "c1-a applied", func() bool { _, ok := e.app("c1-a"); return ok })
}

// An Application of the same name in another project belongs to someone
// else: the reconciler must not overwrite it.
func TestDoesNotOverwriteForeignApp(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	foreign := api.Application{}
	foreign.Metadata.Name = "c1-a"
	foreign.Metadata.Namespace = "argocd"
	foreign.Spec.Project = "default"
	foreign.Spec.Source.RepoURL = "https://git.example.com/other.git"
	e.argo.PutApp(foreign)
	e.addon("a", "cascade")
	e.put("a", nil)
	e.start()
	waitFor(t, 5*time.Second, "a last_error", func() bool {
		a, _ := e.store.GetInstance(bg, "c1", "a")
		return strings.Contains(a.LastError, "existing application spec is different")
	})
	if got, _ := e.app("c1-a"); got.Spec.Project != "default" || got.Spec.Source.RepoURL != foreign.Spec.Source.RepoURL {
		t.Fatalf("foreign app overwritten: %+v", got.Spec)
	}
}

// cluster makes a READY cluster.
func (e *env) cluster(name string) {
	e.t.Helper()
	storetest.Exec(e.t, e.store, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ($1, 'a1', 'serviceaccount-token', 'READY')`, name)
}

// install installs an addon on a cluster and returns its Operation.
func (e *env) install(cluster, addon string) *store.Operation {
	e.t.Helper()
	_, op, _, err := e.svc.Put(bg, admin, cluster, addon, instances.PutRequest{Addon: addon}, nil, instances.PutOptions{})
	if err != nil {
		e.t.Fatal(err)
	}
	return op
}

func (e *env) stateOf(cluster, name string) string {
	e.t.Helper()
	i, err := e.store.GetInstance(bg, cluster, name)
	if err != nil {
		e.t.Fatal(err)
	}
	return i.State
}

// ArgoCD's own 5xx about one Application, as it answers when it cannot reach
// the cluster, stops only that Application. Its Operation ends with ArgoCD's
// text, and the cluster after it is installed.
func TestUnreachableClusterDoesNotStopOthers(t *testing.T) {
	for _, tc := range []struct{ code, grpc int }{{500, 13}, {504, 4}} {
		t.Run(http.StatusText(tc.code), func(t *testing.T) {
			e := newEnv(t, config.Reconcile{OperationTimeout: 500 * time.Millisecond})
			e.cluster("c2")
			e.addon("a", "cascade")
			e.addon("b", "cascade")
			e.argo.Break("POST", "c1-a", tc.code, tc.grpc)
			op1, op1b, op2 := e.install("c1", "a"), e.install("c1", "b"), e.install("c2", "a")
			e.start()
			waitFor(t, 5*time.Second, "c1-b and c2-a", func() bool { return len(e.argo.Apps()) == 2 })
			e.healthy("c1-b")
			e.healthy("c2-a")
			for _, op := range []*store.Operation{op1b, op2} {
				waitFor(t, 5*time.Second, "the others succeed", func() bool { return e.op(op.ID).State == store.OpSucceeded })
			}
			waitFor(t, 5*time.Second, "c1-a fails", func() bool { return e.op(op1.ID).State == store.OpFailed })
			if msg := e.op(op1.ID).Message; !strings.Contains(msg, "timed out") || !strings.Contains(msg, "cannot work on c1-a") {
				t.Errorf("message = %q, want the timeout and ArgoCD's text", msg)
			}
			if got := e.instance("a").LastError; !strings.Contains(got, "cannot work on c1-a") {
				t.Errorf("last_error = %q", got)
			}
			if got := e.stateOf("c2", "a"); got != store.StateReady {
				t.Errorf("c2 state = %s", got)
			}

			e.argo.Mend("c1-a")
			waitFor(t, 5*time.Second, "c1-a created", func() bool { _, ok := e.app("c1-a"); return ok })
			e.healthy("c1-a")
			waitFor(t, 5*time.Second, "c1-a READY", func() bool { return e.stateOf("c1", "a") == store.StateReady })
		})
	}
}

// The same for the delete of one Application, the read of one, and the
// managed-resources call of an adopt.
func TestServerErrorIsPerObject(t *testing.T) {
	setup := func(t *testing.T) (*env, *reconcile.Manager, func(time.Duration)) {
		e := newEnv(t, config.Reconcile{Interval: time.Hour, OperationTimeout: time.Hour})
		e.cluster("c2")
		e.addon("a", "cascade")
		return e, nil, e.clock()
	}
	check := func(t *testing.T, e *env, m *reconcile.Manager, advance func(time.Duration), op *store.Operation, text string) {
		t.Helper()
		e.install("c2", "a")
		e.pass(m)
		if got := e.op(op.ID); got.State != store.OpRunning || !strings.Contains(got.Message, text) {
			t.Errorf("operation = %s %q, want RUNNING with ArgoCD's text", got.State, got.Message)
		}
		if _, ok := e.app("c2-a"); !ok {
			t.Error("c2 got nothing")
		}
		advance(2 * time.Hour)
		e.pass(m)
		if got := e.op(op.ID); got.State != store.OpFailed || !strings.Contains(got.Message, text) {
			t.Errorf("operation = %s %q, want FAILED with ArgoCD's text", got.State, got.Message)
		}
	}
	t.Run("delete", func(t *testing.T) {
		e, _, advance := setup(t)
		e.put("a", nil)
		m := reconcile.New(e.deps)
		e.pass(m)
		op := e.uninstallAll("a")["a"]
		e.argo.Break("DELETE", "c1-a", 500, 13)
		check(t, e, m, advance, op, "cannot work on c1-a")
		if _, ok := e.app("c1-a"); !ok {
			t.Error("c1-a is gone")
		}
	})
	t.Run("read", func(t *testing.T) {
		e, _, advance := setup(t)
		op := e.put("a", nil)
		e.argo.Break("GET", "c1-a", 500, 13)
		check(t, e, reconcile.New(e.deps), advance, op, "cannot work on c1-a")
		if _, ok := e.app("c1-a"); ok {
			t.Error("c1-a was created although it could not be read")
		}
	})
	t.Run("managed-resources", func(t *testing.T) {
		e, _, advance := setup(t)
		imp, _, err := e.svc.Import(bg, admin, "c1", "legacy", instances.ImportRequest{Addon: "a", Version: "1.0.0", Namespace: "demo"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		op, err := e.svc.Adopt(bg, admin, "c1", "legacy", imp.RV, instances.AdoptRequest{})
		if err != nil {
			t.Fatal(err)
		}
		m := reconcile.New(e.deps)
		e.pass(m)
		a, _ := e.app("c1-legacy")
		e.argo.SetStatus("c1-legacy", api.ApplicationStatus{Sync: api.SyncStatus{Status: "OutOfSync",
			ComparedTo: api.ComparedTo{Source: a.Spec.Source, Destination: a.Spec.Destination}}})
		e.argo.Break("GET", "managed-resources:c1-legacy", 500, 13)
		check(t, e, m, advance, op, "cannot work on managed-resources:c1-legacy")
		if got := e.instance("legacy").ManagementMode; got != "IMPORTED" {
			t.Errorf("mode = %s", got)
		}
	})
}

// clusterCalls are the calls about a cluster as a whole, by the name that the
// fake's Break uses.
var clusterCalls = map[string]string{
	"project": "addons-c1",
	"record":  "record:https://10.0.0.10:6443",
	"list":    "list:addons-c1",
}

// ArgoCD's own 5xx on a call about a cluster as a whole makes only its
// instances UNKNOWN. Its Operations wait: they do not time out on it. The next
// good pass ends it.
func TestClusterFailureIsPerCluster(t *testing.T) {
	for name, object := range clusterCalls {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, config.Reconcile{Interval: time.Hour, OperationTimeout: time.Hour})
			storetest.Exec(t, e.store, `UPDATE clusters SET argocd_endpoint = '{"server":"https://10.0.0.10:6443"}'`)
			e.cluster("c2")
			e.addon("a", "cascade")
			e.addon("b", "cascade")
			advance := e.clock()
			e.put("a", nil)
			e.install("c2", "a")
			m := reconcile.New(e.deps)
			e.pass(m)
			e.healthy("c1-a")
			e.healthy("c2-a")
			e.pass(m)

			op := e.install("c1", "b")
			op2 := e.install("c2", "b")
			e.argo.Break("GET", object, 500, 13)
			advance(30 * time.Minute)
			e.pass(m)
			advance(90 * time.Minute)
			e.pass(m)
			for _, n := range []string{"a", "b"} {
				if got := e.stateOf("c1", n); got != store.StateUnknown {
					t.Errorf("c1-%s = %s, want UNKNOWN", n, got)
				}
			}
			if got := e.stateOf("c2", "a"); got != store.StateReady {
				t.Errorf("c2-a = %s, want READY", got)
			}
			if _, ok := e.app("c2-b"); !ok {
				t.Error("c2 got no new Application")
			}
			if got := e.op(op.ID); got.State != store.OpRunning || got.Message != "" {
				t.Errorf("operation of c1 = %s %q, want RUNNING and no message", got.State, got.Message)
			}
			if got := e.op(op2.ID).State; got != store.OpFailed { // a clock of 2 hours
				t.Errorf("operation of c2 = %s", got)
			}

			e.argo.Mend(object)
			advance(-2 * time.Hour)
			e.pass(m)
			e.healthy("c1-b")
			e.pass(m)
			for _, n := range []string{"a", "b"} {
				if got := e.stateOf("c1", n); got != store.StateReady {
					t.Errorf("c1-%s after the repair = %s, want READY", n, got)
				}
			}
			if got := e.op(op.ID); got.State != store.OpSucceeded {
				t.Errorf("operation after the repair = %s %q", got.State, got.Message)
			}
		})
	}
}

// When ArgoCD fails for every cluster it is ArgoCD that has the problem: the
// worker backs off and counts the error. A cluster with nothing to do does not
// hide that.
func TestEveryClusterFails(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: 20 * time.Millisecond, MaxBackoff: time.Hour})
	e.cluster("c2")
	storetest.Exec(t, e.store, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ('c0', 'a1', 'serviceaccount-token', 'OFFBOARDING')`)
	e.addon("a", "cascade")
	e.put("a", nil)
	e.install("c2", "a")
	m := reconcile.New(e.deps)
	e.pass(m)
	e.argo.Break("GET", "addons-c1", 500, 13)
	e.argo.Break("GET", "addons-c2", 503, 14)
	err := m.Pass(bg, "a1")
	if err == nil || !strings.Contains(err.Error(), "every cluster") || !strings.Contains(err.Error(), "cannot work on addons-c") {
		t.Errorf("err = %v, want that every cluster failed, with ArgoCD's text", err)
	}
	for _, c := range []string{"c1", "c2"} {
		if got := e.stateOf(c, "a"); got != store.StateUnknown {
			t.Errorf("%s = %s, want UNKNOWN", c, got)
		}
	}
	const call = "GET /api/v1/projects/addons-c1"
	before := e.argo.Calls(call)
	e.start()
	waitFor(t, 5*time.Second, "a pass", func() bool { return e.argo.Calls(call) > before })
	time.Sleep(600 * time.Millisecond) // the first wait is 1 s
	if n := e.argo.Calls(call) - before; n != 1 {
		t.Errorf("%d passes in 600 ms, want 1 and then a wait", n)
	}
	if n := testutil.ToFloat64(e.deps.Metrics.ArgoCDErrors.WithLabelValues("a1")); n != 1 {
		t.Errorf("ArgoCD errors counted = %v, want 1", n)
	}
	// One cluster that works again is enough to go on.
	e.argo.Mend("addons-c2")
	waitFor(t, 5*time.Second, "c2 leaves UNKNOWN", func() bool { return e.stateOf("c2", "a") != store.StateUnknown })
	if got := e.stateOf("c1", "a"); got != store.StateUnknown {
		t.Errorf("c1 = %s, want UNKNOWN", got)
	}
}

// An answer that is not from ArgoCD, also on a call about one Application, is
// about ArgoCD as a whole.
func TestAnswerFromAProxyStopsThePass(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.cluster("c2")
	e.addon("a", "cascade")
	e.addon("b", "cascade")
	e.put("a", nil)
	e.install("c2", "a")
	m := reconcile.New(e.deps)
	e.pass(m)
	e.healthy("c2-a")
	e.pass(m)
	op := e.put("b", nil)
	e.argo.FailNext("POST /api/v1/applications", http.StatusBadGateway)
	if err := m.Pass(bg, "a1"); err == nil {
		t.Error("the pass reported no error")
	}
	for _, c := range []string{"c1", "c2"} {
		if got := e.stateOf(c, "a"); got != store.StateUnknown {
			t.Errorf("%s = %s, want UNKNOWN", c, got)
		}
	}
	if got := e.op(op.ID); got.State != store.OpRunning || strings.Contains(got.Message, "502") {
		t.Errorf("operation = %s %q", got.State, got.Message)
	}
}

// Each write of an instance or a cluster row wakes the worker. ArgoCD's text
// about a cluster it cannot reach is a little different each time, so it must
// not be written each time: else one such cluster makes passes run without a
// pause. The test looks at the rows and not at the passes, because the tests of
// other packages wake a worker too.
func TestFailedClusterDoesNotWakeTheWorker(t *testing.T) {
	for name, object := range map[string]string{"application": "c1-a", "namespaces": "c1-namespaces", "project": "addons-c1", "list": "list:addons-c1"} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, config.Reconcile{Interval: time.Minute, OperationTimeout: time.Hour})
			e.cluster("c2")
			e.addon("a", "cascade")
			e.addon("system-namespaces", "orphan")
			e.put("a", nil)
			e.nsRow("team-a")
			advance := e.clock()
			e.argo.Break("", object, 500, 13)
			// versions changes with every write of a row.
			versions := func() string {
				t.Helper()
				var v string
				if err := e.store.Pool().QueryRow(bg, `SELECT (SELECT string_agg(xmin::text, ',' ORDER BY name) FROM clusters) || ' ' ||
					(SELECT string_agg(xmin::text, ',' ORDER BY cluster, instance) FROM instances)`).Scan(&v); err != nil {
					t.Fatal(err)
				}
				return v
			}
			shown := func() string { return e.lastError() + e.instance("a").LastError }
			m := reconcile.New(e.deps)
			e.pass(m)
			e.pass(m)
			before, text := versions(), shown()
			for range 3 {
				advance(time.Second)
				e.pass(m)
			}
			if got := versions(); got != before {
				t.Errorf("a pass with nothing new wrote a row: %s, then %s", before, got)
			}
			// Later the text of today is shown.
			advance(time.Minute)
			e.pass(m)
			if strings.Contains(text, "cannot work on") && shown() == text {
				t.Errorf("the text is still the old one after the interval: %q", text)
			}
		})
	}
}

// An offboard of one cluster that ArgoCD cannot work on waits with ArgoCD's
// text, and the other clusters go on.
func TestOffboardServerErrorIsPerCluster(t *testing.T) {
	for name, object := range map[string]string{"project": "addons-c1", "list": "list:addons-c1", "application": "c1-a"} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, config.Reconcile{Interval: time.Hour, OperationTimeout: time.Hour})
			e.cluster("c2")
			e.addon("a", "cascade")
			e.put("a", nil)
			advance := e.clock()
			m := reconcile.New(e.deps)
			e.pass(m)
			storetest.Exec(t, e.store, `UPDATE clusters SET state = 'OFFBOARDING' WHERE name = 'c1'`)
			storetest.Exec(t, e.store, `UPDATE instances SET desired = false WHERE cluster = 'c1'`)
			storetest.Exec(t, e.store, `UPDATE operations SET state = 'SUPERSEDED'`)
			storetest.Exec(t, e.store, `INSERT INTO operations (kind, cluster, state, started_at, params) VALUES ('offboard', 'c1', 'RUNNING', now(), '{"mode":"orphan"}')`)
			offboard := func() store.Operation {
				t.Helper()
				op, err := e.store.RunningClusterOperation(bg, "c1", "offboard")
				if err != nil {
					t.Fatal(err)
				}
				if op == nil {
					return store.Operation{}
				}
				return *op
			}
			e.argo.Break("", object, 500, 13)
			op2 := e.install("c2", "a")
			e.pass(m)
			op := offboard()
			if op.State != store.OpRunning || !strings.Contains(op.Message, "cannot work on "+object) {
				t.Errorf("offboard = %s %q, want RUNNING with ArgoCD's text", op.State, op.Message)
			}
			if _, ok := e.app("c2-a"); !ok {
				t.Error("c2 got nothing")
			}
			if got := e.op(op2.ID).State; got != store.OpRunning {
				t.Errorf("c2 operation = %s", got)
			}
			advance(2 * time.Hour)
			e.pass(m)
			if got := e.op(op.ID); got.State != store.OpFailed || !strings.Contains(got.Message, "cannot work on "+object) {
				t.Errorf("offboard = %s %q, want FAILED with ArgoCD's text", got.State, got.Message)
			}
			if _, ok := e.app("c1-a"); !ok {
				t.Error("c1-a is gone")
			}
		})
	}
}

// A proxy that refuses the path of one cluster record (it has %2F in it) stops
// only the offboard that needs it. That one shows what to do and times out.
func TestRefusedRecordDeleteDoesNotStopOthers(t *testing.T) {
	const server = "https://10.0.0.10:6443"
	e := newEnv(t, config.Reconcile{Interval: time.Minute, OperationTimeout: 15 * time.Minute})
	advance := e.clock()
	e.cluster("c2")
	e.addon("a", "cascade")
	storetest.Exec(t, e.store, `UPDATE clusters SET record_servers = $1 WHERE name = 'c1'`, []string{server})
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: server})
	e.argo.ProxyNotFound("DELETE /api/v1/clusters")
	off, op := e.offboarding("c1", "orphan"), e.install("c2", "a")
	m := reconcile.New(e.deps)
	e.pass(m)
	e.healthy("c2-a")
	e.pass(m)
	if got := e.op(op.ID); got.State != store.OpSucceeded {
		t.Errorf("install on c2 = %s %q, want SUCCEEDED", got.State, got.Message)
	}
	if got := e.op(off.ID); got.State != store.OpRunning || !strings.Contains(got.Message, "allow %2F in paths") {
		t.Errorf("offboard = %s %q, want RUNNING with what to do", got.State, got.Message)
	}
	e.spend(m, advance, 18*time.Minute)
	if got := e.op(off.ID); got.State != store.OpFailed || !strings.Contains(got.Message, "timed out after 15m0s: deleting the ArgoCD cluster record: delete the record at "+server) {
		t.Errorf("offboard = %s %q, want FAILED", got.State, got.Message)
	}
	cl, err := e.store.GetCluster(bg, "c1")
	if err != nil || cl.State != store.ClusterOffboarding || len(cl.RecordServers) != 1 || len(e.argo.ClustersNamed("c1")) != 1 {
		t.Errorf("c1 = %s, record_servers %v, %v: want OFFBOARDING with its record", cl.State, cl.RecordServers, err)
	}

	// The proxy is corrected: a new offboard ends.
	e.argo.EndProxyNotFound()
	off = e.offboarding("c1", "orphan")
	e.pass(m)
	if got := e.op(off.ID); got.State != store.OpSucceeded || len(e.argo.ClustersNamed("c1")) != 0 {
		t.Errorf("offboard = %s %q, want SUCCEEDED", got.State, got.Message)
	}
}
