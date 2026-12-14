package reconcile_test

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// spend runs passes for d, one for each 2 intervals: the most that one pass adds
// to the active time of an Operation.
func (e *env) spend(m *reconcile.Manager, advance func(time.Duration), d time.Duration) {
	e.t.Helper()
	for step := 2 * e.deps.Config.Interval; d > 0; d -= step {
		advance(step)
		e.pass(m)
	}
}

// offboarding starts an offboard of a cluster and returns its Operation.
func (e *env) offboarding(cluster, mode string) store.Operation {
	e.t.Helper()
	storetest.Exec(e.t, e.store, `UPDATE clusters SET state = 'OFFBOARDING' WHERE name = $1`, cluster)
	storetest.Exec(e.t, e.store, `UPDATE instances SET desired = false WHERE cluster = $1`, cluster)
	storetest.Exec(e.t, e.store, `UPDATE operations SET state = 'SUPERSEDED' WHERE cluster = $1 AND state = 'RUNNING'`, cluster)
	storetest.Exec(e.t, e.store, `INSERT INTO operations (kind, cluster, state, started_at, params) VALUES ('offboard', $1, 'RUNNING', now(), jsonb_build_object('mode', $2::text))`, cluster, mode)
	op, err := e.store.RunningClusterOperation(bg, cluster, "offboard")
	if err != nil || op == nil {
		e.t.Fatalf("offboard of %s: %v %v", cluster, op, err)
	}
	return *op
}

// outages are the ways in which the whole ArgoCD can fail.
var outages = map[string]struct{ down, up func(e *env) }{
	"a proxy answers": {func(e *env) { e.argo.ProxyNotFound("/") }, func(e *env) { e.argo.EndProxyNotFound() }},
	"its own error for every cluster": {
		func(e *env) { e.argo.Break("GET", "addons-c1", 500, 13) }, func(e *env) { e.argo.Mend("addons-c1") }},
}

// ArgoCD is down for longer than the timeout. The Operations that waited go on
// after it, also the ones that had started before.
func TestOutageDoesNotFailAnOperation(t *testing.T) {
	for name, o := range outages {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, config.Reconcile{Interval: time.Minute, OperationTimeout: 15 * time.Minute})
			advance := e.clock()
			for _, n := range []string{"a", "b", "gone"} {
				e.addon(n, "cascade")
			}
			e.put("gone", nil)
			m := reconcile.New(e.deps)
			e.pass(m)
			started := e.put("a", nil)
			e.pass(m)
			o.down(e)
			queued, gone := e.put("b", nil), e.uninstallAll("gone")["gone"]
			for range 5 {
				advance(10 * time.Minute)
				if err := m.Pass(bg, "a1"); err == nil {
					t.Fatal("a pass worked in the outage")
				}
			}
			o.up(e)
			advance(10 * time.Minute)
			e.pass(m)
			for _, op := range []*store.Operation{started, queued, gone} {
				if got := e.op(op.ID); got.State != store.OpRunning {
					t.Errorf("%s of %s = %s %q after the outage", got.Kind, got.Instance, got.State, got.Message)
				}
			}
			e.healthy("c1-a")
			e.healthy("c1-b")
			e.pass(m)
			for _, op := range []*store.Operation{started, queued, gone} {
				if got := e.op(op.ID); got.State != store.OpSucceeded {
					t.Errorf("%s of %s = %s %q, want SUCCEEDED", got.Kind, got.Instance, got.State, got.Message)
				}
			}
		})
	}
}

// An offboard shows the error in an outage, and the outage does not end it.
func TestOutageDoesNotFailAnOffboard(t *testing.T) {
	for name, o := range outages {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, config.Reconcile{Interval: time.Minute, OperationTimeout: 15 * time.Minute})
			advance := e.clock()
			e.addon("a", "cascade")
			e.put("a", nil)
			m := reconcile.New(e.deps)
			e.pass(m)
			op := e.offboarding("c1", "orphan")
			o.down(e)
			for range 30 {
				advance(2 * time.Minute)
				if err := m.Pass(bg, "a1"); err == nil {
					t.Fatal("a pass worked in the outage")
				}
			}
			if got := e.op(op.ID); got.State != store.OpRunning || !strings.Contains(got.Message, "reading the AppProject: ") {
				t.Fatalf("offboard in the outage = %s %q", got.State, got.Message)
			}
			o.up(e)
			advance(2 * time.Minute)
			for range 4 {
				e.pass(m)
			}
			if got := e.op(op.ID); got.State != store.OpSucceeded {
				t.Errorf("offboard = %s %q, want SUCCEEDED", got.State, got.Message)
			}
		})
	}
}

// The time in which passes work on the Operation still ends it.
func TestActiveTimeFailsAnOperation(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: time.Minute, OperationTimeout: 15 * time.Minute})
	advance := e.clock()
	e.addon("a", "cascade")
	op := e.put("a", nil)
	// It waited for a long time before the first pass.
	storetest.Exec(t, e.store, `UPDATE operations SET created_at = now() - interval '2 hours', started_at = now() - interval '1 hour'`)
	m := reconcile.New(e.deps)
	e.pass(m)
	e.argo.SetStatus("c1-a", api.ApplicationStatus{Health: api.HealthStatus{Status: "Degraded", Message: "image pull failed"}})
	for n := range 15 {
		advance(time.Minute)
		e.pass(m)
		if got := e.op(op.ID); got.State != store.OpRunning {
			t.Fatalf("after %d minutes = %s %q", n+1, got.State, got.Message)
		}
	}
	advance(time.Minute)
	e.pass(m)
	got := e.op(op.ID)
	if got.State != store.OpFailed || !strings.Contains(got.Message, "timed out after 15m0s: ") || !strings.Contains(got.Message, "image pull failed") {
		t.Errorf("after 16 minutes = %s %q, want FAILED with the reason", got.State, got.Message)
	}

	// A new change counts its own time.
	i := e.instance("a")
	next, _, _, err := e.svc.Put(bg, admin, "c1", "a", instances.PutRequest{Addon: "a", Values: map[string]any{"x": 1}}, &i.RV, instances.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		advance(time.Minute)
		e.pass(m)
	}
	op2, err := e.store.RunningOperation(bg, "c1", next.Instance)
	if err != nil || op2 == nil {
		t.Errorf("the new Operation = %+v, %v, want RUNNING", op2, err)
	}
}

// While the instance has no token, no pass runs. That time is no time of the
// Operation either.
func TestTimeWithoutATokenDoesNotCount(t *testing.T) {
	e := newEnv(t, config.Reconcile{OperationTimeout: time.Minute})
	var ahead atomic.Int64
	e.deps.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	e.addon("a", "cascade")
	op := e.put("a", nil)
	e.start()
	waitFor(t, 5*time.Second, "application", func() bool { _, ok := e.app("c1-a"); return ok })
	storetest.Exec(t, e.store, `UPDATE argocd_instances SET token_ref = ''`)
	waitFor(t, 5*time.Second, "the note", func() bool { return strings.Contains(e.op(op.ID).Message, "has no token") })
	ahead.Store(int64(time.Hour))
	storetest.Exec(t, e.store, `UPDATE argocd_instances SET token_ref = 'db://argocd/a1/token'`)
	waitFor(t, 5*time.Second, "a pass with the token", func() bool { return !strings.Contains(e.op(op.ID).Message, "has no token") })
	if got := e.op(op.ID); got.State != store.OpRunning {
		t.Fatalf("operation = %s %q, want RUNNING", got.State, got.Message)
	}
	e.healthy("c1-a")
	waitFor(t, 5*time.Second, "SUCCEEDED", func() bool { return e.op(op.ID).State == store.OpSucceeded })
}

// Another tool runs an IMPORTED addon, and runtime-manager does not know its
// health. An addon that depends on it is installed.
func TestDependsOnImported(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("base", "cascade")
	e.addon("a", "cascade", "base")
	e.addon("b", "cascade", "a")
	if _, _, err := e.svc.Import(bg, admin, "c1", "base", instances.ImportRequest{Addon: "base", Version: "1.0.0", Namespace: "demo"}, nil); err != nil {
		t.Fatal(err)
	}
	op, opB := e.put("a", nil), e.put("b", nil)
	m := reconcile.New(e.deps)
	e.pass(m)
	if _, ok := e.app("c1-a"); !ok {
		t.Fatalf("c1-a was not created: %s", e.op(op.ID).Message)
	}
	if _, ok := e.app("c1-b"); ok {
		t.Error("c1-b was created before a, which is MANAGED, is healthy")
	}
	e.healthy("c1-a")
	e.pass(m)
	if got := e.op(op.ID); got.State != store.OpSucceeded {
		t.Errorf("operation = %s %q", got.State, got.Message)
	}
	if _, ok := e.app("c1-b"); !ok {
		t.Errorf("c1-b was not created: %s", e.op(opB.ID).Message)
	}
	if _, ok := e.app("c1-base"); ok {
		t.Error("the IMPORTED addon got an Application")
	}
}

// manyAddons installs n independent addons with uninstall_policy cascade on a
// cluster. Their names start with prefix.
func (e *env) manyAddons(m *reconcile.Manager, cluster, prefix string, n int) {
	e.t.Helper()
	for i := range n {
		name := fmt.Sprintf("%s%02d", prefix, i)
		e.addon(name, "cascade")
		e.install(cluster, name)
	}
	e.pass(m)
	if got := len(e.appsOf(cluster)); got != n {
		e.t.Fatalf("%d Applications on %s, want %d", got, cluster, n)
	}
}

func (e *env) appsOf(cluster string) (names []string) {
	for n := range e.argo.Apps() {
		if strings.HasPrefix(n, cluster+"-") {
			names = append(names, n)
		}
	}
	return names
}

// paceEnv is an env with the real limits and a clock of the test.
func paceEnv(t *testing.T) (*env, *reconcile.Manager, func(time.Duration)) {
	t.Helper()
	e := newEnv(t, config.Reconcile{Interval: time.Minute, OperationTimeout: 15 * time.Minute, MaxCascadeDeletesPerMinute: 10})
	e.cluster("c2")
	advance := e.clock()
	return e, reconcile.New(e.deps), advance
}

// An offboard with more cascade deletes than the limit waits for the next
// minute. The breaker does not trip.
func TestOffboardIsPaced(t *testing.T) {
	e, m, advance := paceEnv(t)
	e.manyAddons(m, "c1", "p", 12)
	op := e.offboarding("c1", "uninstall")
	e.pass(m)
	for range 3 { // still the same minute
		advance(10 * time.Second)
		e.pass(m)
	}
	// One slot stays free for the uninstall of another user.
	if n := len(e.argo.Deletes()); n != 9 {
		t.Errorf("%d deletes in the first minute, want 9", n)
	}
	if got := e.op(op.ID); got.State != store.OpRunning || got.Message != "deleting 3 Applications, at most 10 each minute" {
		t.Errorf("offboard = %s %q", got.State, got.Message)
	}
	advance(time.Minute)
	e.pass(m)
	if n := len(e.argo.Deletes()); n != 12 {
		t.Errorf("%d deletes after the second minute started, want 12", n)
	}
	for _, d := range e.argo.Deletes() {
		if !d.Cascade {
			t.Errorf("%s was deleted without cascade", d.Name)
		}
	}
	for range 3 {
		e.pass(m)
	}
	if got := e.op(op.ID); got.State != store.OpSucceeded {
		t.Errorf("offboard = %s %q, want SUCCEEDED", got.State, got.Message)
	}
	if e.tripped() {
		t.Error("the breaker tripped")
	}
}

// Deletes that go out are progress: a paced offboard can take longer than the
// timeout. Then, when ArgoCD does not finish the last deletes, it times out.
func TestPacedOffboardDoesNotTimeOut(t *testing.T) {
	e, _, advance := paceEnv(t)
	e.deps.Config.OperationTimeout = 5 * time.Minute
	m := reconcile.New(e.deps)
	e.manyAddons(m, "c1", "p", 60)
	op := e.offboarding("c1", "uninstall")
	e.argo.SlowCascadeDelete()
	minutes := 0
	for ; len(e.argo.Deletes()) < 60; minutes++ {
		e.pass(m)
		if got := e.op(op.ID); got.State != store.OpRunning {
			t.Fatalf("after %d minutes and %d deletes = %s %q", minutes, len(e.argo.Deletes()), got.State, got.Message)
		}
		advance(61 * time.Second)
	}
	if minutes < 6 {
		t.Errorf("60 deletes took %d minutes, want more than the timeout", minutes)
	}
	for range 4 {
		e.pass(m)
		advance(time.Minute)
	}
	if got := e.op(op.ID); got.State != store.OpRunning {
		t.Errorf("right after the last delete = %s %q", got.State, got.Message)
	}
	e.spend(m, advance, 4*time.Minute)
	if got := e.op(op.ID); got.State != store.OpFailed || !strings.Contains(got.Message, "waiting for ArgoCD to finish deleting") {
		t.Errorf("offboard = %s %q, want FAILED", got.State, got.Message)
	}
	if e.tripped() {
		t.Error("the breaker tripped")
	}
}

// A delete that ArgoCD refuses, and one of an Application that someone makes
// again each time, are no progress. The offboard times out.
func TestOffboardWithoutProgressTimesOut(t *testing.T) {
	for name, hold := range map[string]func(e *env, apps map[string]api.Application){
		"refused": func(e *env, _ map[string]api.Application) {
			for _, n := range e.appsOf("c1") {
				e.argo.Break("DELETE", n, 403, 7)
			}
		},
		"made again": func(e *env, apps map[string]api.Application) {
			for _, a := range apps {
				e.argo.PutApp(a)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, m, advance := paceEnv(t)
			e.manyAddons(m, "c1", "p", 12)
			apps := e.argo.Apps()
			op := e.offboarding("c1", "uninstall")
			for range 24 {
				hold(e, apps)
				e.pass(m)
				advance(61 * time.Second)
			}
			if got := e.op(op.ID); got.State != store.OpFailed || !strings.Contains(got.Message, "timed out after 15m0s: deleting 12 Applications") {
				t.Errorf("offboard = %s %q, want FAILED", got.State, got.Message)
			}
		})
	}
}

// One uninstall on another cluster in the same minute as a paced offboard works,
// and none of the 2 trips the breaker. The order does not matter.
func TestUninstallNextToAPacedOffboard(t *testing.T) {
	for _, first := range []string{"offboard", "uninstall"} {
		t.Run(first+" first", func(t *testing.T) {
			e, m, advance := paceEnv(t)
			e.manyAddons(m, "c1", "p", 12)
			e.addon("other", "cascade")
			e.install("c2", "other")
			e.pass(m)
			uninstall := func() *store.Operation {
				t.Helper()
				i, err := e.store.GetInstance(bg, "c2", "other")
				if err != nil {
					t.Fatal(err)
				}
				_, op, err := e.svc.Delete(bg, admin, "c2", "other", i.RV)
				if err != nil {
					t.Fatal(err)
				}
				return op
			}
			var off store.Operation
			var un *store.Operation
			if first == "offboard" {
				off = e.offboarding("c1", "uninstall")
				e.pass(m)
				un = uninstall()
			} else {
				un = uninstall()
				e.pass(m)
				off = e.offboarding("c1", "uninstall")
			}
			e.pass(m)
			e.pass(m)
			if got := e.op(un.ID); got.State != store.OpSucceeded {
				t.Errorf("uninstall = %s %q, want SUCCEEDED", got.State, got.Message)
			}
			advance(61 * time.Second)
			for range 4 {
				e.pass(m)
			}
			if got := e.op(off.ID); got.State != store.OpSucceeded {
				t.Errorf("offboard = %s %q, want SUCCEEDED", got.State, got.Message)
			}
			if e.tripped() {
				t.Error("the breaker tripped")
			}
		})
	}
}

// Deletes on more than one cluster still trip the breaker, and so do many
// separate uninstalls.
func TestBreakerStillTrips(t *testing.T) {
	t.Run("2 offboards", func(t *testing.T) {
		for _, n := range [][2]int{{12, 12}, {6, 5}} {
			e, m, _ := paceEnv(t)
			e.manyAddons(m, "c1", "p", n[0])
			e.manyAddons(m, "c2", "q", n[1])
			ops := []store.Operation{e.offboarding("c1", "uninstall"), e.offboarding("c2", "uninstall")}
			for range 2 {
				e.pass(m)
			}
			if d := len(e.argo.Deletes()); !e.tripped() || d != 10 {
				t.Errorf("%v: tripped %v after %d deletes, want a trip after 10", n, e.tripped(), d)
			}
			shown := false
			for _, op := range ops {
				shown = shown || e.op(op.ID).Message == breakerMsg
			}
			if !shown {
				t.Errorf("%v: no offboard shows the breaker", n)
			}
		}
	})
	t.Run("11 uninstalls", func(t *testing.T) {
		e, m, _ := paceEnv(t)
		e.manyAddons(m, "c1", "p", 11)
		var names []string
		for i := range 11 {
			names = append(names, fmt.Sprintf("p%02d", i))
		}
		e.uninstallAll(names...)
		e.pass(m)
		if d := len(e.argo.Deletes()); !e.tripped() || d != 10 {
			t.Errorf("tripped %v after %d deletes, want a trip after 10", e.tripped(), d)
		}
	})
}

// The window is in the memory of the leader. A new leader goes on with the
// offboard at once, and does not trip.
func TestPacedOffboardAfterALeaderChange(t *testing.T) {
	e, m, _ := paceEnv(t)
	e.manyAddons(m, "c1", "p", 12)
	op := e.offboarding("c1", "uninstall")
	e.pass(m)
	m = reconcile.New(e.deps)
	for range 4 {
		e.pass(m)
	}
	if got := e.op(op.ID); got.State != store.OpSucceeded || e.tripped() {
		t.Errorf("offboard = %s %q, tripped %v", got.State, got.Message, e.tripped())
	}
}

// In orphan mode, an Application that ArgoCD is still deleting gets one delete
// without cascade in each Operation, also when something else keeps it. The
// message then says what to do.
func TestOrphanSendsOneDeleteForEachHangingApplication(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: time.Minute, OperationTimeout: 5 * time.Minute})
	advance := e.clock()
	m := reconcile.New(e.deps)
	e.manyAddons(m, "c1", "p", 2)
	e.argo.SlowCascadeDelete()
	e.argo.KeepFinalizer()
	op := e.offboarding("c1", "uninstall")
	e.spend(m, advance, 10*time.Minute)
	if got := e.op(op.ID); got.State != store.OpFailed || !strings.HasSuffix(got.Message, "; if the cluster does not exist any more, send DELETE /v1/clusters/c1?mode=orphan") {
		t.Fatalf("uninstall = %s %q", got.State, got.Message)
	}
	for range 2 {
		n := len(e.argo.Deletes())
		op = e.offboarding("c1", "orphan")
		e.spend(m, advance, 10*time.Minute)
		sent := e.argo.Deletes()[n:]
		if len(sent) != 2 || sent[0].Cascade || sent[1].Cascade || sent[0].Name == sent[1].Name {
			t.Errorf("deletes = %+v, want one without cascade for each", sent)
		}
		if got := e.op(op.ID); got.State != store.OpFailed || !strings.Contains(got.Message, "remove the finalizers (metadata.finalizers) of these Applications") || strings.Contains(got.Message, "mode=orphan") {
			t.Errorf("orphan = %s %q", got.State, got.Message)
		}
	}
	e.argo.FinishDeletes()
	op = e.offboarding("c1", "orphan")
	e.pass(m)
	e.pass(m)
	if got := e.op(op.ID); got.State != store.OpSucceeded {
		t.Errorf("orphan = %s %q, want SUCCEEDED", got.State, got.Message)
	}
}
