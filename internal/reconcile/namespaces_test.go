package reconcile_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/nschart"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/driver/argocdhelm"
)

const foreignErr = "new endpoint is live; old record at https://old:6443 was not deleted"

func (e *env) nsRow(name string) {
	e.t.Helper()
	storetest.Exec(e.t, e.store, `INSERT INTO namespaces (cluster, name) VALUES ('c1', $1)`, name)
}

func (e *env) setLastError(msg string) {
	e.t.Helper()
	storetest.Exec(e.t, e.store, `UPDATE clusters SET last_error = $1 WHERE name = 'c1'`, msg)
}

// testChart is the namespace chart of every test env.
var testChart = nschart.Chart{RepoURL: "https://charts.example.com", Chart: "system-namespaces", TargetRevision: "0.1.0"}

// The namespaces Application comes from the built-in chart reference, not
// from the catalog: an empty catalog is enough.
func TestNamespacesAppBuiltInChart(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.nsRow("team-a")
	e.start()
	waitFor(t, 5*time.Second, "the Application", func() bool { _, ok := e.app("c1-namespaces"); return ok })
	app, _ := e.app("c1-namespaces")
	src := app.Spec.Source
	if src.RepoURL != testChart.RepoURL || src.Chart != testChart.Chart || src.TargetRevision != testChart.TargetRevision {
		t.Errorf("source = %+v, want %+v", src, testChart)
	}
	if got := app.Metadata.Labels[argocdhelm.LabelManagedBy]; got != "runtime-manager" {
		t.Errorf("label %s = %q", argocdhelm.LabelManagedBy, got)
	}
	if src.Helm == nil {
		t.Fatal("no Helm values")
	}
	list, _ := src.Helm.ValuesObject["namespaces"].([]any)
	if len(list) != 1 {
		t.Fatalf("namespaces = %v, want one", src.Helm.ValuesObject["namespaces"])
	}
	if first, _ := list[0].(map[string]any); first["name"] != "team-a" {
		t.Errorf("namespaces[0] = %v", list[0])
	}
	if sp := app.Spec.SyncPolicy; sp == nil || sp.Automated == nil || sp.Automated.Prune {
		t.Errorf("syncPolicy = %+v, want automated sync with prune=false", sp)
	}
	time.Sleep(300 * time.Millisecond) // several passes
	if got := e.lastError(); strings.Contains(got, "namespaces:") {
		t.Errorf("last_error = %q", got)
	}
}

// A new chart version rewrites the Application. The row stays desired.
func TestNamespacesAppChartMoves(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.nsRow("team-a")
	m := reconcile.New(e.deps)
	e.pass(m)
	if app, ok := e.app("c1-namespaces"); !ok || app.Spec.Source.TargetRevision != "0.1.0" {
		t.Fatalf("first pass: exists %v, source %+v", ok, app.Spec.Source)
	}
	e.svc.NamespaceChart.TargetRevision = "0.2.0"
	e.pass(m)
	if app, _ := e.app("c1-namespaces"); app.Spec.Source.TargetRevision != "0.2.0" {
		t.Errorf("targetRevision = %q, want 0.2.0", app.Spec.Source.TargetRevision)
	}
	row, err := e.store.GetNamespace(bg, "c1", "team-a")
	if err != nil || !row.Desired {
		t.Errorf("row = %+v, %v, want desired", row, err)
	}
}

// An error from the namespaces Application is shown on the cluster with the
// "namespaces: " prefix, and a later success clears it.
func TestNamespacesErrorSetsPrefixedLastError(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.argo.RejectApp("c1-namespaces", http.StatusBadRequest)
	e.nsRow("team-a")
	e.start()
	waitFor(t, 5*time.Second, "a prefixed last_error", func() bool { return strings.HasPrefix(e.lastError(), "namespaces: ") })
	if _, ok := e.app("c1-namespaces"); ok {
		t.Error("ArgoCD saved an Application it refused")
	}
	e.argo.AcceptApp("c1-namespaces")
	waitFor(t, 5*time.Second, "the Application", func() bool { _, ok := e.app("c1-namespaces"); return ok })
	waitFor(t, 5*time.Second, "last_error cleared", func() bool { return e.lastError() == "" })
}

// A success clears only an error that starts with the prefix.
func TestNamespacesSuccessKeepsForeignLastError(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.setLastError(foreignErr)
	e.nsRow("team-a")
	e.start()
	waitFor(t, 5*time.Second, "the Application", func() bool { _, ok := e.app("c1-namespaces"); return ok })
	time.Sleep(500 * time.Millisecond) // several passes
	if got := e.lastError(); got != foreignErr {
		t.Errorf("last_error = %q, want the foreign error kept", got)
	}
}

// With no namespace row the step does nothing, not even a clear.
func TestNamespacesNoRowsNoApplication(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.setLastError("namespaces: old")
	e.start()
	time.Sleep(500 * time.Millisecond)
	if _, ok := e.app("c1-namespaces"); ok {
		t.Error("an Application exists with no rows")
	}
}

// A namespaces error never overwrites an error another flow set.
func TestNamespacesErrorKeepsForeignError(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	foreign := "new endpoint is live; old record at https://x was not deleted"
	e.setLastError(foreign)
	e.argo.RejectApp("c1-namespaces", http.StatusBadRequest)
	e.nsRow("team-a")
	e.start()
	time.Sleep(700 * time.Millisecond) // several passes
	if got := e.lastError(); got != foreign {
		t.Errorf("last_error = %q, want the foreign error kept", got)
	}
}

// The namespaces Application never prunes, whatever the chart or driver: a
// namespace removed from the service must stay on the cluster.
func TestNamespacesAppNeverPrunes(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.nsRow("team-a")
	e.start()
	waitFor(t, 5*time.Second, "the Application", func() bool { _, ok := e.app("c1-namespaces"); return ok })
	app, _ := e.app("c1-namespaces")
	sp := app.Spec.SyncPolicy
	if sp == nil || sp.Automated == nil || sp.Automated.Prune {
		t.Errorf("syncPolicy = %+v, want automated sync with prune=false", sp)
	}
}
