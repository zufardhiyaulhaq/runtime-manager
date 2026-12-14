package api_test

import (
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// A cluster lock lives on its own database connection. When that connection ends, the
// lock is free, and the call that held it goes on and does not know it.

// loseLock ends the connection that holds the lock of cluster c1.
func (h *harness) loseLock() {
	h.t.Helper()
	const holder = `FROM pg_locks WHERE locktype = 'advisory' AND granted AND classid = 1919773548
		AND objid::bigint = hashtext(current_schema() || '/c1')::bigint & 4294967295`
	if n := h.count(`SELECT count(pg_terminate_backend(pid)) ` + holder); n != 1 {
		h.t.Errorf("%d calls hold the lock of c1, want 1", n)
	}
	eventually(h.t, 5*time.Second, "the end of the lock", func() bool { return h.count(`SELECT count(*) `+holder) == 0 })
}

// remove sends DELETE for c1 and waits until it is OFFBOARDED. An offboard with a
// record needs the reconciler to run.
func (h *harness) remove() {
	h.t.Helper()
	h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
}

// secondArgoCD registers another ArgoCD as a2.
func (h *harness) secondArgoCD() *argocdfake.Server {
	h.t.Helper()
	a2 := argocdfake.New("argo-token")
	h.t.Cleanup(a2.Close)
	if r := h.do("POST", "/v1/argocd-instances", map[string]any{"name": "a2", "url": a2.URL()}); r.Code != 201 {
		h.t.Fatalf("create a2: %d %s", r.Code, r.Body)
	}
	if r := h.putToken("a2", "argo-token"); r.Code != 204 {
		h.t.Fatalf("credentials: %d %s", r.Code, r.Body)
	}
	return a2
}

// throughFront registers a1 behind a front, whose hold runs f once, for the first
// request that match accepts.
func throughFront(t *testing.T, h *harness, match func(*http.Request) bool, f func()) {
	t.Helper()
	a1 := newFront(t, h.argo.URL())
	var ran atomic.Bool // not a sync.Once: f can send such a request itself
	a1.mu.Lock()
	a1.hold = func(r *http.Request) {
		if match(r) && ran.CompareAndSwap(false, true) {
			f()
		}
	}
	a1.mu.Unlock()
	if r := h.do("POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": a1.URL}); r.Code != 201 {
		t.Fatalf("create a1: %d %s", r.Code, r.Body)
	}
	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		t.Fatalf("credentials: %d %s", r.Code, r.Body)
	}
}

func projectWrite(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects"
}

// The name is used again, for another ArgoCD, while the first onboard call is at its
// login. That call then writes nothing to ArgoCD and nothing to the row.
func TestLostLockBeforePush(t *testing.T) {
	for name, ready := range map[string]bool{"the second onboarding is not finished": false, "the second cluster is READY": true} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			a2 := h.secondArgoCD()
			var before store.Cluster
			*h.beforeLogin = func() {
				*h.beforeLogin = nil
				h.loseLock()
				if r := h.offboard("c1", ""); r.json(t)["state"] != "SUCCEEDED" {
					t.Errorf("delete: %d %s", r.Code, r.Body)
				}
				b, want := onboardAt(otherServer), 201
				b["argocd_instance"] = "a2"
				if !ready {
					a2.FailNext("POST /api/v1/projects", 500)
					want = 502
				}
				if r := h.do("POST", "/v1/clusters", b); r.Code != want {
					t.Errorf("the second onboard: %d %s", r.Code, r.Body)
				}
				before = h.cluster("c1")
			}
			r := h.do("POST", "/v1/clusters", onboardAt(argoServer))
			wantError(t, r, 409, "cluster c1", "another call", "on ArgoCD instance a2")
			if strings.Contains(r.Body.String(), "may have left") {
				t.Errorf("it made nothing in ArgoCD: %s", r.Body)
			}
			if n, p := len(h.argo.Clusters()), len(h.argo.Projects()); n != 0 || p != 0 {
				t.Errorf("a1 has %d records and %d projects", n, p)
			}
			if got := h.cluster("c1"); !reflect.DeepEqual(got, before) {
				t.Errorf("the row of the second call changed:\n%+v\nwant\n%+v", got, before)
			}
		})
	}
}

// The same for a call that sends a half-done onboarding again: the server is in
// record_servers already.
func TestLostLockBeforePushOfRetry(t *testing.T) {
	h := halfOnboard(t)
	h.startReconciler(config.Reconcile{})
	*h.beforeLogin = func() {
		*h.beforeLogin = nil
		h.loseLock()
		h.remove()
	}
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 409, "cluster c1", "another call", "OFFBOARDED")
	if n, p := len(h.argo.Clusters()), len(h.argo.Projects()); n != 0 || p != 0 {
		t.Errorf("a1 has %d records and %d projects", n, p)
	}
}

// The create of the record is on its way when the cluster is removed. The record
// comes after the offboard ended, so the answer names it. No project is made.
func TestLostLockDuringCreate(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	entered, release := h.argo.HoldNextClusterCreate()
	defer release()
	out := async(func() resp { return h.do("POST", "/v1/clusters", onboardAt(argoServer)) })
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the create never came")
	}
	h.loseLock()
	h.startReconciler(config.Reconcile{})
	h.remove()
	release()
	r := <-out
	wantError(t, r, 409, "another call", "OFFBOARDED", "may have left the cluster record c1 at "+argoServer+" in ArgoCD instance a1")
	if strings.Contains(r.Body.String(), "addons-c1") {
		t.Errorf("it made no project: %s", r.Body)
	}
	if n := len(h.argo.Projects()); n != 0 {
		t.Errorf("%d projects", n)
	}
	if n := len(h.argo.ClustersNamed("c1")); n != 1 {
		t.Errorf("%d records: the call has no lock, so it deletes nothing", n)
	}
}

// The project is on its way when the cluster is removed. The answer names what can
// stay, but nothing that a new cluster with the name uses.
func TestLostLockDuringProject(t *testing.T) {
	// The last call removed the cluster, and then also its ArgoCD instance.
	t.Run("removed with the instance", func(t *testing.T) {
		h := newHarness(t)
		throughFront(t, h, projectWrite, func() {
			h.loseLock()
			h.remove()
			if r := h.deleteArgoCD("a1"); r.Code != 204 {
				t.Errorf("delete a1: %d %s", r.Code, r.Body)
			}
		})
		h.startReconciler(config.Reconcile{})
		wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 409, "another call", "it does not exist now", "may have left the cluster record c1 at "+argoServer+" and the project addons-c1")
	})
	onboardAgain := func(h *harness) resp { return h.do("POST", "/v1/clusters", onboardAt(argoServer)) }
	adoptAgain := func(h *harness) resp {
		h.argo.PutCluster(owned("c1", argoServer, map[string]string{"env": "prod"}))
		return h.adopt("c1", map[string]any{"argocd_instance": "a1"})
	}
	for name, again := range map[string]func(*harness) resp{"removed": nil, "onboarded again": onboardAgain, "adopted": adoptAgain} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			throughFront(t, h, projectWrite, func() {
				h.loseLock()
				h.remove()
				if again != nil {
					if r := again(h); r.Code != 201 {
						t.Errorf("again: %d %s", r.Code, r.Body)
					}
				}
			})
			h.startReconciler(config.Reconcile{})
			r := h.do("POST", "/v1/clusters", onboardAt(argoServer))
			if again == nil {
				wantError(t, r, 409, "another call", "OFFBOARDED", "may have left the cluster record c1 at "+argoServer+" and the project addons-c1 in ArgoCD instance a1")
				return
			}
			wantError(t, r, 409, "another call", "READY")
			if strings.Contains(r.Body.String(), "may have left") {
				t.Errorf("the cluster uses them: %s", r.Body)
			}
		})
	}
}

// An adopt that lost the lock makes no project and no READY cluster either.
func TestLostLockDuringAdopt(t *testing.T) {
	adoptC1 := func(h *harness) resp { return h.adopt("c1", map[string]any{"argocd_instance": "a1"}) }
	t.Run("before the project", func(t *testing.T) {
		h := newHarness(t)
		h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
		throughFront(t, h, func(r *http.Request) bool {
			return r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/projects") && h.count(`SELECT count(*) FROM clusters`) == 1
		}, func() { h.loseLock(); h.remove() })
		h.startReconciler(config.Reconcile{})
		r := adoptC1(h)
		wantError(t, r, 409, "another call", "OFFBOARDED")
		if n := len(h.argo.Projects()); n != 0 || strings.Contains(r.Body.String(), "may have left") {
			t.Errorf("%d projects: %s", n, r.Body)
		}
	})
	t.Run("during the project", func(t *testing.T) {
		h := newHarness(t)
		h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
		throughFront(t, h, projectWrite, func() { h.loseLock(); h.remove() })
		h.startReconciler(config.Reconcile{})
		r := adoptC1(h)
		wantError(t, r, 409, "another call", "OFFBOARDED", "may have left the project addons-c1 in ArgoCD instance a1")
		if strings.Contains(r.Body.String(), "record") {
			t.Errorf("the record is not ours: %s", r.Body)
		}
	})
	t.Run("another adopt is not finished", func(t *testing.T) {
		h := newHarness(t)
		h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
		throughFront(t, h, projectWrite, func() {
			h.loseLock()
			h.remove()
			h.argo.FailNext("POST /api/v1/projects", 500)
			wantError(t, adoptC1(h), 502, "project")
		})
		h.startReconciler(config.Reconcile{})
		wantError(t, adoptC1(h), 409, "another call", "ONBOARDING")
		if c := h.cluster("c1"); c.State != store.ClusterOnboarding {
			t.Errorf("c1 is %s", c.State)
		}
		if r := adoptC1(h); r.Code != 201 {
			t.Errorf("adopt again: %d %s", r.Code, r.Body)
		}
	})
}
