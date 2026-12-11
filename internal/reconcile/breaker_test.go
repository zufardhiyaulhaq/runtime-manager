package reconcile_test

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const breakerMsg = "delete breaker tripped on ArgoCD instance a1; an admin must reset it"

// uninstallAll starts an uninstall of each instance and returns its Operation.
func (e *env) uninstallAll(names ...string) map[string]*store.Operation {
	e.t.Helper()
	ops := map[string]*store.Operation{}
	for _, n := range names {
		i, err := e.store.GetInstance(bg, "c1", n)
		if err != nil {
			e.t.Fatal(err)
		}
		_, op, err := e.svc.Delete(bg, admin, "c1", n, i.RV)
		if err != nil {
			e.t.Fatal(err)
		}
		ops[n] = op
	}
	return ops
}

func (e *env) tripped() bool {
	e.t.Helper()
	a, err := e.store.GetArgoCDInstance(bg, "a1")
	if err != nil {
		e.t.Fatal(err)
	}
	return a.DeleteBreakerTrippedAt != nil
}

func TestBreakerStopsFourthCascade(t *testing.T) {
	e := newEnv(t, config.Reconcile{MaxCascadeDeletesPerMinute: 3})
	names := []string{"a", "b", "c", "d"}
	for _, n := range names {
		e.addon(n, "cascade")
		e.put(n, nil)
	}
	e.start()
	waitFor(t, 5*time.Second, "4 applications", func() bool { return len(e.argo.Apps()) == 4 })
	ops := e.uninstallAll(names...)
	waitFor(t, 5*time.Second, "3 deletes", func() bool { return len(e.argo.Apps()) == 1 })
	var left string
	for n := range e.argo.Apps() {
		left = strings.TrimPrefix(n, "c1-")
	}
	waitFor(t, 3*time.Second, "breaker message", func() bool { return e.op(ops[left].ID).Message == breakerMsg })
	time.Sleep(400 * time.Millisecond) // more passes send nothing
	if d := e.argo.Deletes(); len(d) != 3 {
		t.Errorf("deletes = %+v, want 3", d)
	}
	if _, ok := e.app("c1-" + left); !ok {
		t.Errorf("c1-%s deleted after the trip", left)
	}
	for _, n := range names {
		if n == left {
			continue
		}
		waitFor(t, 3*time.Second, n+" SUCCEEDED", func() bool { return e.op(ops[n].ID).State == store.OpSucceeded })
	}
	if o := e.op(ops[left].ID); o.State != store.OpRunning {
		t.Errorf("op of %s = %s %q, want RUNNING", left, o.State, o.Message)
	}
	a, _ := e.store.GetArgoCDInstance(bg, "a1")
	if a.DeleteBreakerTrippedAt == nil || a.DeleteBreakerMessage == "" {
		t.Errorf("row not tripped: %+v", a)
	}
	if g := testutil.ToFloat64(e.deps.Metrics.DeleteBreakerTripped.WithLabelValues("a1")); g != 1 {
		t.Errorf("tripped gauge = %v, want 1", g)
	}
	if n := testutil.ToFloat64(e.deps.Metrics.ApplicationDeletes.WithLabelValues("a1", "true")); n != 3 {
		t.Errorf("cascade deletes counted = %v, want 3", n)
	}
}

func TestNonCascadeNotCounted(t *testing.T) {
	e := newEnv(t, config.Reconcile{MaxCascadeDeletesPerMinute: 3})
	names := []string{"a", "b", "c", "d", "e"}
	for _, n := range names {
		e.addon(n, "orphan")
		e.put(n, nil)
	}
	e.start()
	waitFor(t, 5*time.Second, "5 applications", func() bool { return len(e.argo.Apps()) == 5 })
	ops := e.uninstallAll(names...)
	waitFor(t, 5*time.Second, "all deleted", func() bool { return len(e.argo.Apps()) == 0 })
	for _, op := range ops {
		waitFor(t, 3*time.Second, "SUCCEEDED", func() bool { return e.op(op.ID).State == store.OpSucceeded })
	}
	for _, d := range e.argo.Deletes() {
		if d.Cascade {
			t.Errorf("%s deleted with cascade", d.Name)
		}
	}
	if e.tripped() {
		t.Error("non-cascade deletes tripped the breaker")
	}
	if n := testutil.ToFloat64(e.deps.Metrics.ApplicationDeletes.WithLabelValues("a1", "false")); n != 5 {
		t.Errorf("non-cascade deletes counted = %v, want 5", n)
	}
}

func TestBreakerWindowSlides(t *testing.T) {
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	e := newEnv(t, config.Reconcile{MaxCascadeDeletesPerMinute: 3, OperationTimeout: time.Hour})
	e.deps.Now = func() time.Time { return time.Unix(0, now.Load()) }
	names := []string{"a", "b", "c", "d", "e"}
	for _, n := range names {
		e.addon(n, "cascade")
		e.put(n, nil)
	}
	e.start()
	waitFor(t, 5*time.Second, "5 applications", func() bool { return len(e.argo.Apps()) == 5 })
	for _, n := range names {
		op := e.uninstallAll(n)[n]
		waitFor(t, 5*time.Second, n+" SUCCEEDED", func() bool { return e.op(op.ID).State == store.OpSucceeded })
		now.Add(int64(61 * time.Second))
	}
	if d := e.argo.Deletes(); len(d) != 5 {
		t.Errorf("deletes = %+v, want 5", d)
	}
	if e.tripped() {
		t.Error("breaker tripped although each delete was 61 s after the last")
	}
}

func TestBreakerSurvivesLeaderChange(t *testing.T) {
	e := newEnv(t, config.Reconcile{MaxCascadeDeletesPerMinute: 3})
	apps := []string{"c1-x1", "c1-x2", "c1-x3", "c1-x4", "c1-x5"}
	for _, n := range apps {
		e.argo.PutApp(api.Application{Metadata: api.ObjectMeta{Name: n, Namespace: "argocd"}, Spec: api.ApplicationSpec{Project: "addons-c1"}})
	}
	inst, err := e.deps.Registry.Get(bg, "a1")
	if err != nil {
		t.Fatal(err)
	}
	c := e.deps.NewArgoCD(inst)
	m1 := reconcile.New(e.deps)
	for _, n := range apps[:3] {
		if err := m1.DeleteApp(bg, c, "a1", n, "argocd", "addons-c1", true); err != nil {
			t.Fatalf("delete %s: %v", n, err)
		}
	}
	if err := m1.DeleteApp(bg, c, "a1", apps[3], "argocd", "addons-c1", true); !errors.Is(err, reconcile.ErrBreakerTripped) {
		t.Fatalf("4th cascade delete: %v, want ErrBreakerTripped", err)
	}
	// A new leader starts with an empty window, and still refuses.
	m2 := reconcile.New(e.deps)
	if err := m2.DeleteApp(bg, c, "a1", apps[3], "argocd", "addons-c1", true); !errors.Is(err, reconcile.ErrBreakerTripped) {
		t.Fatalf("cascade delete after a leader change: %v, want ErrBreakerTripped", err)
	}
	// A non-cascade delete still goes.
	if err := m2.DeleteApp(bg, c, "a1", apps[4], "argocd", "addons-c1", false); err != nil {
		t.Fatalf("non-cascade delete: %v", err)
	}
	if _, ok := e.app(apps[3]); !ok {
		t.Errorf("%s deleted while the breaker is tripped", apps[3])
	}
	var got []string
	for _, d := range e.argo.Deletes() {
		got = append(got, d.Name)
	}
	if strings.Join(got, ",") != "c1-x1,c1-x2,c1-x3,c1-x5" {
		t.Errorf("deletes = %v", got)
	}
}

// An Application whose delete is sent again (it is still being deleted)
// counts once, and a delete of an Application that is gone counts nothing.
func TestBreakerCountsAnApplicationOnce(t *testing.T) {
	e := newEnv(t, config.Reconcile{MaxCascadeDeletesPerMinute: 3})
	inst, err := e.deps.Registry.Get(bg, "a1")
	if err != nil {
		t.Fatal(err)
	}
	c := e.deps.NewArgoCD(inst)
	m := reconcile.New(e.deps)
	del := func(n string) error { return m.DeleteApp(bg, c, "a1", n, "argocd", "addons-c1", true) }
	put := func(n string) {
		e.argo.PutApp(api.Application{Metadata: api.ObjectMeta{Name: n, Namespace: "argocd"}, Spec: api.ApplicationSpec{Project: "addons-c1"}})
	}
	for _, n := range []string{"c1-gone1", "c1-gone2", "c1-gone3"} {
		if err := del(n); !errors.Is(err, argocd.ErrNotFound) {
			t.Fatalf("delete of a missing app: %v", err)
		}
	}
	for range 5 {
		put("c1-x1")
		if err := del("c1-x1"); err != nil {
			t.Fatalf("delete c1-x1 again: %v", err)
		}
	}
	for _, n := range []string{"c1-x2", "c1-x3"} {
		put(n)
		if err := del(n); err != nil {
			t.Fatalf("delete %s: %v", n, err)
		}
	}
	// The window is full, but c1-x1 is already in it.
	put("c1-x1")
	if err := del("c1-x1"); err != nil {
		t.Fatalf("delete c1-x1 with a full window: %v", err)
	}
	put("c1-x4")
	if err := del("c1-x4"); !errors.Is(err, reconcile.ErrBreakerTripped) {
		t.Fatalf("4th Application: %v, want ErrBreakerTripped", err)
	}
	if !e.tripped() {
		t.Error("row not tripped")
	}
}

// TestUninstallSlowDeleteSentOnce: while the Application has a
// deletionTimestamp the uninstall waits and sends no second delete, even
// after the breaker window.
func TestUninstallSlowDeleteSentOnce(t *testing.T) {
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	e := newEnv(t, config.Reconcile{MaxCascadeDeletesPerMinute: 3, OperationTimeout: time.Hour})
	e.deps.Now = func() time.Time { return time.Unix(0, now.Load()) }
	e.addon("a", "cascade")
	e.put("a", nil)
	e.argo.SlowCascadeDelete()
	e.start()
	waitFor(t, 5*time.Second, "application", func() bool { return len(e.argo.Apps()) == 1 })
	ops := e.uninstallAll("a")
	waitFor(t, 5*time.Second, "first delete", func() bool { return len(e.argo.Deletes()) == 1 })
	time.Sleep(300 * time.Millisecond)
	now.Add(int64(2 * time.Minute)) // past the breaker window
	time.Sleep(300 * time.Millisecond)
	if d := e.argo.Deletes(); len(d) != 1 {
		t.Errorf("deletes = %+v, want 1", d)
	}
	if o := e.op(ops["a"].ID); o.Message != "waiting for ArgoCD to finish deleting c1-a" {
		t.Errorf("message = %q", o.Message)
	}
	e.argo.FinishDeletes()
	waitFor(t, 5*time.Second, "SUCCEEDED", func() bool { return e.op(ops["a"].ID).State == store.OpSucceeded })
}
