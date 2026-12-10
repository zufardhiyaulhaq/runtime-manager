package reconcile_test

import (
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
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

// An error from the namespaces Application is shown on the cluster with the
// "namespaces: " prefix, and a later success clears it.
func TestNamespacesErrorSetsPrefixedLastError(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.nsRow("team-a") // the catalog has no system-namespaces addon yet
	e.start()
	waitFor(t, 5*time.Second, "a prefixed last_error", func() bool { return strings.HasPrefix(e.lastError(), "namespaces: ") })
	if _, ok := e.app("c1-namespaces"); ok {
		t.Error("an Application was created without the addon")
	}
	e.addon("system-namespaces", "orphan")
	waitFor(t, 5*time.Second, "the Application", func() bool { _, ok := e.app("c1-namespaces"); return ok })
	waitFor(t, 5*time.Second, "last_error cleared", func() bool { return e.lastError() == "" })
}

// A success clears only an error that starts with the prefix.
func TestNamespacesSuccessKeepsForeignLastError(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("system-namespaces", "orphan")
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
	e.addon("system-namespaces", "orphan")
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
	e.nsRow("team-a") // no system-namespaces addon: the apply fails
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
	e.addon("system-namespaces", "orphan")
	e.nsRow("team-a")
	e.start()
	waitFor(t, 5*time.Second, "the Application", func() bool { _, ok := e.app("c1-namespaces"); return ok })
	app, _ := e.app("c1-namespaces")
	sp := app.Spec.SyncPolicy
	if sp == nil || sp.Automated == nil || sp.Automated.Prune {
		t.Errorf("syncPolicy = %+v, want automated sync with prune=false", sp)
	}
}
