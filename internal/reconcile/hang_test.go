package reconcile_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const noAnswer = "ArgoCD did not answer in time; the cluster may not be reachable from ArgoCD"

// hangEnv is clusters c1 and c2 with a healthy addon "ok", and a client that
// waits a short time.
func hangEnv(t *testing.T) (*env, func(time.Duration)) {
	t.Helper()
	e := newEnv(t, config.Reconcile{Interval: time.Hour, OperationTimeout: time.Hour})
	hc := &http.Client{Timeout: 400 * time.Millisecond}
	e.deps.NewArgoCD = func(i adapter.ArgoCDInstance) *argocd.Client { return argocd.New(i, hc) }
	e.cluster("c2")
	e.addon("ok", "cascade")
	e.addon("a", "cascade")
	e.put("ok", nil)
	e.install("c2", "ok")
	m := reconcile.New(e.deps)
	e.pass(m)
	e.healthy("c1-ok")
	e.healthy("c2-ok")
	e.pass(m)
	return e, e.clock()
}

// wantOthers checks that only the work on one Application of c1 stopped.
func wantOthers(t *testing.T, e *env) {
	t.Helper()
	for _, c := range []string{"c1", "c2"} {
		if got := e.stateOf(c, "ok"); got != store.StateReady {
			t.Errorf("%s-ok = %s, want READY", c, got)
		}
	}
}

// ArgoCD waits for a cluster that drops packets, and our client stops waiting
// first. This is about that one Application as long as ArgoCD answers.
func TestHangingClusterDoesNotStopOthers(t *testing.T) {
	e, advance := hangEnv(t)
	e.argo.Hang("POST", "c1-a")
	op := e.put("a", nil)
	m := reconcile.New(e.deps)
	for range 2 {
		e.pass(m)
		wantOthers(t, e)
		if got := e.op(op.ID); got.State != store.OpRunning || got.Message != noAnswer {
			t.Errorf("operation = %s %q", got.State, got.Message)
		}
		if got := e.instance("a").LastError; got != noAnswer {
			t.Errorf("last_error = %q", got)
		}
	}
	op2 := e.install("c2", "a")
	advance(2 * time.Hour)
	e.pass(m)
	wantOthers(t, e)
	if got := e.op(op.ID); got.State != store.OpFailed || !strings.Contains(got.Message, noAnswer) {
		t.Errorf("operation = %s %q, want FAILED with the reason", got.State, got.Message)
	}
	if _, ok := e.app("c2-a"); !ok {
		t.Errorf("c2 got no install: %+v", e.op(op2.ID))
	}

	// The cluster is back.
	e.argo.Mend("c1-a")
	e.pass(m)
	e.healthy("c1-a")
	e.pass(m)
	if i := e.instance("a"); i.State != store.StateReady || i.LastError != "" {
		t.Errorf("after the repair: %s %q", i.State, i.LastError)
	}
}

// The other calls in which ArgoCD can wait for the cluster.
func TestHangingUpdateAndAdopt(t *testing.T) {
	t.Run("update", func(t *testing.T) {
		e, _ := hangEnv(t)
		e.argo.Hang("POST", "c1-ok")
		op := e.put("ok", map[string]any{"replicas": 2})
		e.pass(reconcile.New(e.deps))
		if got := e.op(op.ID); got.State != store.OpRunning || got.Message != noAnswer {
			t.Errorf("operation = %s %q", got.State, got.Message)
		}
		if got := e.stateOf("c2", "ok"); got != store.StateReady {
			t.Errorf("c2 = %s", got)
		}
	})
	// The adopt reads the objects, and then turns auto-sync on.
	for _, object := range []string{"managed-resources:c1-legacy", "c1-legacy"} {
		t.Run(object, func(t *testing.T) {
			e, _ := hangEnv(t)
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
			sync := api.SyncStatus{Status: "Synced", ComparedTo: api.ComparedTo{Source: a.Spec.Source, Destination: a.Spec.Destination}}
			method := "POST"
			if strings.HasPrefix(object, "managed") {
				sync.Status, method = "OutOfSync", "GET"
			}
			e.argo.SetStatus("c1-legacy", api.ApplicationStatus{Sync: sync})
			e.argo.Hang(method, object)
			e.pass(m)
			wantOthers(t, e)
			if got := e.op(op.ID); got.State != store.OpRunning || got.Message != noAnswer {
				t.Errorf("operation = %s %q", got.State, got.Message)
			}
			// An adopt shows its errors only on the Operation.
			if got := e.instance("legacy"); got.ManagementMode != "IMPORTED" || got.LastError != "" {
				t.Errorf("instance = %s %q", got.ManagementMode, got.LastError)
			}
			if e.argo.Hung() != 1 {
				t.Errorf("%d calls without an answer", e.argo.Hung())
			}
		})
	}
	// An IMPORTED Application that syncs by itself is turned back to manual.
	t.Run("keep manual", func(t *testing.T) {
		e, _ := hangEnv(t)
		storetest.Exec(t, e.store, `UPDATE instances SET management_mode = 'IMPORTED' WHERE cluster = 'c1' AND instance = 'ok'`)
		e.argo.Hang("POST", "c1-ok")
		e.pass(reconcile.New(e.deps))
		if e.argo.Hung() != 1 || e.stateOf("c2", "ok") != store.StateReady {
			t.Errorf("%d calls without an answer, c2 = %s", e.argo.Hung(), e.stateOf("c2", "ok"))
		}
	})
}

// One cluster with many changes costs a pass one wait, not one for each. The
// ones that were not sent show the same reason, and what needs no such call goes
// on.
func TestHangingClusterCostsOneWait(t *testing.T) {
	e, advance := hangEnv(t)
	var ops []*store.Operation
	for i := range 20 {
		n := fmt.Sprintf("p%02d", i)
		e.addon(n, "cascade")
		ops = append(ops, e.put(n, nil))
		e.argo.Hang("POST", "c1-"+n)
	}
	gone := e.uninstallAll("ok")["ok"]
	m := reconcile.New(e.deps)
	for pass := range 3 {
		before := e.argo.Hung()
		e.pass(m)
		if n := e.argo.Hung() - before; n != 1 {
			t.Errorf("pass %d: %d calls without an answer, want 1", pass, n)
		}
	}
	if got := e.op(gone.ID); got.State != store.OpSucceeded {
		t.Errorf("the uninstall = %s %q, want SUCCEEDED", got.State, got.Message)
	}
	advance(2 * time.Hour)
	e.pass(m)
	for i, op := range ops {
		if got := e.op(op.ID); got.State != store.OpFailed || !strings.Contains(got.Message, noAnswer) {
			t.Errorf("operation %d = %s %q", i, got.State, got.Message)
		}
		if got := e.instance(fmt.Sprintf("p%02d", i)).LastError; got != noAnswer {
			t.Errorf("last_error %d = %q", i, got)
		}
	}
	for i := range 20 {
		e.argo.Mend(fmt.Sprintf("c1-p%02d", i))
	}
	e.pass(m)
	for i := range 20 {
		n := fmt.Sprintf("p%02d", i)
		if _, ok := e.app("c1-" + n); !ok || e.instance(n).LastError != "" {
			t.Errorf("%s after the repair: there %v, last_error %q", n, ok, e.instance(n).LastError)
		}
	}
}

// ArgoCD's own error that comes late counts as such a wait too.
func TestLateServerErrorEndsTheCalls(t *testing.T) {
	for name, tc := range map[string]struct {
		limit time.Duration
		want  int
	}{"late": {time.Nanosecond, 1}, "fast": {time.Minute, 2}} {
		t.Run(name, func(t *testing.T) {
			e, _ := hangEnv(t)
			e.addon("b", "cascade")
			e.argo.Break("POST", "c1-a", 504, 4)
			e.argo.Break("POST", "c1-b", 504, 4)
			opA, opB := e.put("a", nil), e.put("b", nil)
			m := reconcile.New(e.deps)
			m.SetLateAnswer(tc.limit)
			const create = "POST /api/v1/applications"
			before := e.argo.Calls(create)
			e.pass(m)
			if n := e.argo.Calls(create) - before; n != tc.want {
				t.Errorf("%d creates, want %d", n, tc.want)
			}
			for _, op := range []*store.Operation{opA, opB} {
				if got := e.op(op.ID); !strings.Contains(got.Message, "cannot work on c1-") {
					t.Errorf("operation = %s %q", got.State, got.Message)
				}
			}
			wantOthers(t, e)
		})
	}
}

// One Application that never gets an answer, on a cluster that works, does not
// keep the others of the cluster, or its namespaces, from their turn.
func TestHangingApplicationDoesNotStarveItsCluster(t *testing.T) {
	e, _ := hangEnv(t)
	e.addon("system-namespaces", "orphan")
	e.nsRow("team-a")
	for _, n := range []string{"b", "z"} {
		e.addon(n, "cascade")
		e.put(n, nil)
	}
	e.put("a", nil)
	e.argo.Hang("POST", "c1-a")
	e.argo.Hang("POST", "c1-b")
	m := reconcile.New(e.deps)
	for range 3 {
		e.pass(m)
	}
	for _, n := range []string{"c1-z", "c1-namespaces"} {
		if _, ok := e.app(n); !ok {
			t.Errorf("%s was not created in 3 passes", n)
		}
	}
}

// When ArgoCD does not answer anything, it is ArgoCD that has the problem, also
// when the first call without an answer was about one Application.
func TestArgoCDHangs(t *testing.T) {
	for name, object := range map[string]string{"everything": "*", "the project too": "addons-c1"} {
		t.Run(name, func(t *testing.T) {
			e, _ := hangEnv(t)
			op := e.put("a", nil)
			e.argo.Hang("POST", "c1-a")
			m := reconcile.New(e.deps)
			if name == "everything" {
				e.argo.Hang("", object)
			} else {
				// It answers the first read of the project, and not the one after
				// the create.
				e.argo.OnHang(func() { e.argo.Hang("", object) })
			}
			if err := m.Pass(bg, "a1"); err == nil {
				t.Error("the pass reported no error")
			}
			for _, c := range []string{"c1", "c2"} {
				if got := e.stateOf(c, "ok"); got != store.StateUnknown {
					t.Errorf("%s-ok = %s, want UNKNOWN", c, got)
				}
			}
			if got := e.op(op.ID); got.State != store.OpRunning || got.Message != "" {
				t.Errorf("operation = %s %q", got.State, got.Message)
			}
		})
	}
}

// No database connection is held while the pass checks if ArgoCD answers.
func TestTimeoutCheckHoldsNoConnection(t *testing.T) {
	e, _ := hangEnv(t)
	e.put("a", nil)
	e.argo.Hang("POST", "c1-a")
	held := make(chan int32, 1)
	e.argo.OnHang(func() {
		e.argo.Delay(200 * time.Millisecond) // so the check takes a moment
		go func() {
			time.Sleep(300 * time.Millisecond) // c2 is done
			before, _ := e.argo.Total()
			for range 1000 {
				if n, _ := e.argo.Total(); n > before { // the check arrived
					held <- e.store.Pool().Stat().AcquiredConns()
					return
				}
				time.Sleep(time.Millisecond)
			}
			held <- -1
		}()
	})
	e.pass(reconcile.New(e.deps))
	if n := <-held; n != 0 {
		t.Errorf("%d connections held during the check (-1: there was no check)", n)
	}
}

// A cluster that is not in the pass any more leaves nothing in memory. The
// clusters of another ArgoCD are not in this pass either, and theirs stays.
func TestStoppedClusterIsForgotten(t *testing.T) {
	e, _ := hangEnv(t)
	m := reconcile.New(e.deps)
	m.SetStopped("another", "c9", "a")
	e.argo.Hang("POST", "c1-a")
	e.put("a", nil)
	e.pass(m)
	if got := m.Stopped(); !slices.Equal(got, []string{"c1", "c9"}) {
		t.Fatalf("stopped clusters = %v, want c1 and c9", got)
	}
	storetest.Exec(t, e.store, `UPDATE clusters SET state = 'OFFBOARDED' WHERE name = 'c1'`)
	e.pass(m)
	if got := m.Stopped(); !slices.Equal(got, []string{"c9"}) {
		t.Errorf("stopped clusters = %v, want only c9", got)
	}
}
