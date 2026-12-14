package reconcile_test

import (
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/driver/argocdhelm"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const foreignProjectMsg = "project: ArgoCD project addons-c1 has no label runtime-manager.io/managed-by=runtime-manager: it is not runtime-manager's, so nothing on this cluster is changed; add the label if it is, or rename the project"

func foreignAppMsg(name string) string {
	return "Application " + name + " exists and has no label runtime-manager.io/managed-by=runtime-manager: runtime-manager did not make it; delete or rename it, or add the label if it is runtime-manager's"
}

// teamApp is an Application that a team made in project addons-c1.
func teamApp(name string) api.Application {
	return api.Application{
		Metadata: api.ObjectMeta{Name: name, Namespace: "argocd", Labels: map[string]string{"team": "x"}},
		Spec: api.ApplicationSpec{Project: "addons-c1", Source: api.Source{RepoURL: "https://git.example.com/team.git"},
			Destination: api.Destination{Name: "c1", Namespace: "team"},
			SyncPolicy:  &api.SyncPolicy{Automated: &api.Automated{Prune: true}}},
	}
}

// clock makes the reconciler's time start now and returns how to move it.
func (e *env) clock() (advance func(time.Duration)) {
	now := time.Now()
	e.deps.Now = func() time.Time { return now }
	return func(d time.Duration) { now = now.Add(d) }
}

func (e *env) pass(m *reconcile.Manager) {
	e.t.Helper()
	if err := m.Pass(bg, "a1"); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) instance(name string) store.Instance {
	e.t.Helper()
	i, err := e.store.GetInstance(bg, "c1", name)
	if err != nil {
		e.t.Fatal(err)
	}
	return i
}

// label gives an Application runtime-manager's label, as a user does.
func (e *env) label(name string) {
	a := e.argo.Apps()[name]
	a.Metadata.Labels = maps.Clone(a.Metadata.Labels)
	if a.Metadata.Labels == nil {
		a.Metadata.Labels = map[string]string{}
	}
	a.Metadata.Labels[onboard.LabelManagedBy] = onboard.ManagedBy
	e.argo.PutApp(a)
}

// unlabel removes runtime-manager's label from an Application.
func (e *env) unlabel(name string) api.Application {
	a := e.argo.Apps()[name]
	a.Metadata.Labels = maps.Clone(a.Metadata.Labels)
	delete(a.Metadata.Labels, onboard.LabelManagedBy)
	e.argo.PutApp(a)
	return a
}

// A READY cluster whose project has no label of ours is left alone, also when
// the project's spec is the one we want. The cluster says why, a running
// Operation times out with the reason, and the other clusters go on. With the
// label back, the work goes on and the error goes away.
func TestForeignProjectStopsItsCluster(t *testing.T) {
	ours := onboard.Project("c1", []string{"https://charts.example.com"})
	unlabelled := ours
	unlabelled.Metadata = api.ObjectMeta{Name: ours.Metadata.Name}
	theirs := api.AppProject{Metadata: api.ObjectMeta{Name: "addons-c1", Labels: map[string]string{"team": "x"}},
		Spec: api.AppProjectSpec{Description: "a team's", SourceRepos: []string{"*"}}}
	for name, p := range map[string]api.AppProject{"a team's project": theirs, "our project without its label": unlabelled} {
		for _, origin := range []string{store.OriginOnboarded, store.OriginAdopted} {
			t.Run(name+"/"+origin, func(t *testing.T) {
				e := newEnv(t, config.Reconcile{Interval: time.Minute, OrphanScanInterval: time.Nanosecond})
				storetest.Exec(t, e.store, `UPDATE clusters SET origin = $1 WHERE name = 'c1'`, origin)
				storetest.Exec(t, e.store, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ('c2', 'a1', 'serviceaccount-token', 'READY')`)
				advance := e.clock()
				e.addon("a", "cascade")
				e.addon("gone", "cascade")
				e.addon("imp", "cascade")
				e.addon("system-namespaces", "orphan")
				e.nsRow("team-a")
				op := e.put("a", nil)
				e.put("gone", nil)
				gone := e.uninstallAll("gone")["gone"]
				e.put("imp", nil)
				storetest.Exec(t, e.store, `UPDATE instances SET management_mode = 'IMPORTED' WHERE instance = 'imp'`)
				if _, _, _, err := e.svc.Put(bg, admin, "c2", "a", instances.PutRequest{Addon: "a"}, nil, instances.PutOptions{}); err != nil {
					t.Fatal(err)
				}
				e.argo.PutProject(p)
				apps := map[string]api.Application{}
				for _, n := range []string{"c1-gone", "c1-imp"} {
					a := teamApp(n)
					a.Metadata.Labels = map[string]string{onboard.LabelManagedBy: onboard.ManagedBy}
					e.argo.PutApp(a)
					apps[n] = a
				}
				e.setLastError("namespaces: an old error")

				m := reconcile.New(e.deps)
				check := func() {
					t.Helper()
					if got := e.argo.Projects()["addons-c1"]; !reflect.DeepEqual(got, p) {
						t.Errorf("project = %+v, want it unchanged", got)
					}
					got := e.argo.Apps()
					delete(got, "c2-a")
					if !reflect.DeepEqual(got, apps) || len(e.argo.Deletes()) != 0 {
						t.Errorf("applications = %+v, deletes %v, want no change", got, e.argo.Deletes())
					}
					if got := e.lastError(); got != foreignProjectMsg {
						t.Errorf("last_error = %q", got)
					}
				}
				e.pass(m)
				e.pass(m)
				check()
				if _, ok := e.app("c2-a"); !ok {
					t.Error("c2 got no Application")
				}
				if got := e.orphans(); len(got) != 0 {
					t.Errorf("orphans = %v, want none from a project that is not ours", got)
				}
				for _, id := range []string{op.ID, gone.ID} {
					if o := e.op(id); o.State != store.OpRunning || o.Message != foreignProjectMsg {
						t.Errorf("operation = %s %q", o.State, o.Message)
					}
				}
				advance(2 * time.Minute)
				e.pass(m)
				check()
				for _, id := range []string{op.ID, gone.ID} {
					if o := e.op(id); o.State != store.OpFailed || !strings.Contains(o.Message, foreignProjectMsg) {
						t.Errorf("operation after the timeout = %s %q", o.State, o.Message)
					}
				}

				labelled := p
				labelled.Metadata.Labels = map[string]string{onboard.LabelManagedBy: onboard.ManagedBy, "team": "x"}
				e.argo.PutProject(labelled)
				e.pass(m)
				if got := e.lastError(); got != "" {
					t.Errorf("last_error = %q, want it cleared", got)
				}
				if _, ok := e.app("c1-a"); !ok {
					t.Error("c1-a not created after the label came back")
				}
				if got := e.argo.Projects()["addons-c1"]; !reflect.DeepEqual(got.Spec, ours.Spec) || got.Metadata.Labels["team"] != "x" {
					t.Errorf("project = %+v, want our spec and the other label", got)
				}
			})
		}
	}
}

// The project error follows the rule of last_error: it never replaces or
// clears an error that another flow set.
func TestForeignProjectKeepsOtherLastError(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.setLastError(foreignErr)
	e.argo.PutProject(api.AppProject{Metadata: api.ObjectMeta{Name: "addons-c1"}})
	m := reconcile.New(e.deps)
	e.pass(m)
	if got := e.lastError(); got != foreignErr {
		t.Errorf("last_error = %q", got)
	}
	e.argo.RemoveProject("addons-c1")
	e.pass(m)
	if got := e.lastError(); got != foreignErr {
		t.Errorf("last_error = %q after the project is ours", got)
	}
}

// An Application in our project without our label is never upserted. The
// instance says so, its Operation times out with the reason, and the other
// instances go on.
func TestForeignApplicationNotOverwritten(t *testing.T) {
	for name, foreign := range map[string]func(e *env) api.Application{
		"a team's": func(e *env) api.Application {
			a := teamApp("c1-a")
			e.argo.PutApp(a)
			return a
		},
		"ours without its label": func(e *env) api.Application {
			e.pass(reconcile.New(e.deps))
			return e.unlabel("c1-a")
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, config.Reconcile{Interval: time.Minute})
			advance := e.clock()
			e.addon("a", "cascade")
			e.addon("b", "cascade")
			op := e.put("a", nil)
			want := foreign(e)
			e.put("b", nil)
			m := reconcile.New(e.deps)
			check := func() {
				t.Helper()
				if got, _ := e.app("c1-a"); !reflect.DeepEqual(got, want) {
					t.Errorf("application = %+v, want it unchanged", got)
				}
				if got := e.instance("a").LastError; got != foreignAppMsg("c1-a") {
					t.Errorf("last_error = %q", got)
				}
			}
			e.pass(m)
			check()
			if o := e.op(op.ID); o.State != store.OpRunning || o.Message != foreignAppMsg("c1-a") {
				t.Errorf("operation = %s %q", o.State, o.Message)
			}
			if _, ok := e.app("c1-b"); !ok {
				t.Error("c1-b not created")
			}
			advance(2 * time.Minute)
			e.pass(m)
			check()
			if o := e.op(op.ID); o.State != store.OpFailed || !strings.Contains(o.Message, foreignAppMsg("c1-a")) {
				t.Errorf("operation after the timeout = %s %q", o.State, o.Message)
			}
			if d := e.argo.Deletes(); len(d) != 0 {
				t.Errorf("deletes = %v", d)
			}

			e.label("c1-a")
			e.pass(m)
			e.healthy("c1-a")
			e.pass(m)
			if a, _ := e.app("c1-a"); a.Spec.Source.Chart != "a" || e.instance("a").LastError != "" || e.instance("a").State != store.StateReady {
				t.Errorf("with the label: application %+v, instance %+v", a.Spec, e.instance("a"))
			}
		})
	}
}

// The namespaces Application follows the same rule, and the cluster shows it.
func TestForeignNamespacesApplicationNotOverwritten(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("system-namespaces", "orphan")
	e.nsRow("team-a")
	want := teamApp("c1-namespaces")
	e.argo.PutApp(want)
	m := reconcile.New(e.deps)
	e.pass(m)
	if got, _ := e.app("c1-namespaces"); !reflect.DeepEqual(got, want) {
		t.Errorf("application = %+v, want it unchanged", got)
	}
	if got := e.lastError(); got != "namespaces: "+foreignAppMsg("c1-namespaces") {
		t.Errorf("last_error = %q", got)
	}
	e.argo.RemoveApp("c1-namespaces")
	e.pass(m)
	if _, ok := e.app("c1-namespaces"); !ok || e.lastError() != "" {
		t.Errorf("after the team's is gone: created %v, last_error %q", ok, e.lastError())
	}
}

// An uninstall never deletes an Application without our label.
func TestUninstallKeepsForeignApplication(t *testing.T) {
	for _, policy := range []string{"cascade", "orphan"} {
		t.Run(policy, func(t *testing.T) {
			e := newEnv(t, config.Reconcile{Interval: time.Minute})
			advance := e.clock()
			e.addon("a", policy)
			e.put("a", nil)
			m := reconcile.New(e.deps)
			e.pass(m)
			want := e.unlabel("c1-a")
			op := e.uninstallAll("a")["a"]
			e.pass(m)
			if o := e.op(op.ID); o.State != store.OpRunning || o.Message != foreignAppMsg("c1-a") {
				t.Errorf("operation = %s %q", o.State, o.Message)
			}
			if got := e.instance("a").LastError; got != foreignAppMsg("c1-a") {
				t.Errorf("last_error = %q", got)
			}
			advance(2 * time.Minute)
			e.pass(m)
			if o := e.op(op.ID); o.State != store.OpFailed || !strings.Contains(o.Message, foreignAppMsg("c1-a")) {
				t.Errorf("operation after the timeout = %s %q", o.State, o.Message)
			}
			if got, _ := e.app("c1-a"); !reflect.DeepEqual(got, want) || len(e.argo.Deletes()) != 0 {
				t.Errorf("application = %+v, deletes %v, want no change", got, e.argo.Deletes())
			}

			e.label("c1-a")
			advance(-2 * time.Minute) // a new Operation starts at the real time
			op = e.uninstallAll("a")["a"]
			e.pass(m)
			e.pass(m)
			if d := e.argo.Deletes(); len(d) != 1 || d[0].Cascade != (policy == "cascade") || e.op(op.ID).State != store.OpSucceeded {
				t.Errorf("with the label: deletes %v, operation %+v", d, e.op(op.ID))
			}
		})
	}
}

// An IMPORTED row never changes an Application without our label: not to turn
// auto-sync off, and not to adopt.
func TestImportedForeignApplicationUntouched(t *testing.T) {
	for _, adopting := range []bool{false, true} {
		e, m, _, _, _, row, op := adoptEnv(t)
		if !adopting {
			if _, _, err := e.svc.Import(bg, admin, "c1", "legacy", instances.ImportRequest{Addon: "a", Version: "1.0.0", Namespace: "demo"}, &row.RV); err != nil {
				t.Fatal(err)
			}
		}
		want := teamApp("c1-legacy")
		e.argo.PutApp(want)
		e.pass(m)
		if got, _ := e.app("c1-legacy"); !reflect.DeepEqual(got, want) || len(e.argo.Deletes()) != 0 {
			t.Errorf("adopting %v: application = %+v, want it unchanged", adopting, got)
		}
		if got := e.instance("legacy").LastError; got != foreignAppMsg("c1-legacy") {
			t.Errorf("adopting %v: last_error = %q", adopting, got)
		}
		if o := e.op(op.ID); adopting && (o.State != store.OpRunning || o.Message != foreignAppMsg("c1-legacy")) {
			t.Errorf("operation = %s %q", o.State, o.Message)
		}
		e.argo.RemoveApp("c1-legacy")
		e.pass(m)
		if _, ok := e.app("c1-legacy"); ok != adopting || e.instance("legacy").LastError != "" {
			t.Errorf("adopting %v, the team's is gone: created %v, last_error %q", adopting, ok, e.instance("legacy").LastError)
		}
	}
}

// An Application without our label is not an instance's, also when it has the
// name of one: the orphan scan reports it.
func TestForeignApplicationIsAnOrphan(t *testing.T) {
	e := newEnv(t, config.Reconcile{OrphanScanInterval: time.Hour})
	e.addon("a", "cascade")
	e.put("a", nil)
	e.argo.PutApp(teamApp("c1-a"))
	e.argo.PutApp(teamApp("c1-namespaces"))
	e.pass(reconcile.New(e.deps))
	if got := orphanNames(e.orphans()); !reflect.DeepEqual(got, []string{"c1-a", "c1-namespaces"}) {
		t.Errorf("orphans = %v", got)
	}
}

// bareDriver is a driver of someone else that sets no labels.
type bareDriver struct{ adapter.Driver }

func (d bareDriver) Application(in adapter.DriverInput) (api.Application, error) {
	a, err := d.Driver.Application(in)
	a.Metadata.Labels = nil
	return a, err
}

// Every Application runtime-manager makes has the label, whatever the driver
// does. Without it the next pass would refuse its own Application.
func TestEveryApplicationHasOurLabel(t *testing.T) {
	for name, drv := range map[string]adapter.Driver{"argocd-helm": argocdhelm.New(), "a driver without labels": bareDriver{argocdhelm.New()}} {
		t.Run(name, func(t *testing.T) {
			e, m, _, _, _, _, _ := adoptEnv(t)
			e.svc.Drivers["argocd-helm"] = drv
			e.addon("system-namespaces", "orphan")
			e.nsRow("team-a")
			e.put("a", nil)
			e.pass(m)
			e.pass(m)
			apps := e.argo.Apps()
			for _, n := range []string{"c1-a", "c1-legacy", "c1-namespaces"} {
				if a, ok := apps[n]; !ok || !onboard.ManagedByUs(a.Metadata) {
					t.Errorf("%s: exists %v, labels %v", n, ok, a.Metadata.Labels)
				}
			}
			if a, l := e.instance("a").LastError, e.instance("legacy").LastError; a != "" || l != "" || e.lastError() != "" {
				t.Errorf("last_error = %q, %q, %q", a, l, e.lastError())
			}
		})
	}
}
