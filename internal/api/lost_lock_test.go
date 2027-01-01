package api_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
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
// record needs the reconciler to run, and a pass of it can hold the cluster lock at
// this moment. So the DELETE is sent again for that answer, and for no other one.
func (h *harness) remove() {
	h.t.Helper()
	r := h.offboard("c1", "")
	for end := time.Now().Add(5 * time.Second); r.Code == http.StatusConflict &&
		r.json(h.t)["detail"] == store.ErrBusy.Error() && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
		r = h.offboard("c1", "")
	}
	h.waitOp(h.offboardOp(r), store.OpSucceeded)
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

// heldCreate sends call, waits until its create of a record is on its way, and ends
// its lock. land lets the create go on and returns the answer of call.
func heldCreate(t *testing.T, h *harness, call func() resp) (land func() resp) {
	t.Helper()
	entered, release := h.argo.HoldNextClusterCreate()
	t.Cleanup(release)
	out := async(call)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the create never came")
	}
	h.loseLock()
	return func() resp { release(); return <-out }
}

// wantReadyAt fails unless c1 is READY at server, and ArgoCD has the record there that
// proves it.
func (h *harness) wantReadyAt(server string) {
	h.t.Helper()
	if c := h.cluster("c1"); c.State != store.ClusterReady || c.Endpoint.Server != server {
		h.t.Errorf("c1 is %s at %s, want READY at %s", c.State, c.Endpoint.Server, server)
	}
	h.wantRecordServers(server)
	if h.argo.Clusters()[server].Name != "c1" {
		h.t.Errorf("ArgoCD has no record of c1 at %s", server)
	}
}

// The call knows a record at another server from an earlier try, and deletes it after
// its create. When the lock is lost, a new cluster with the name can use that record.
func TestLostLockKeepsRecordOfNewCluster(t *testing.T) {
	h := halfOnboard(t) // a record at argoServer
	land := heldCreate(t, h, func() resp { return h.do("POST", "/v1/clusters", onboardAt(otherServer)) })
	h.startReconciler(config.Reconcile{})
	h.remove()
	if r := h.do("POST", "/v1/clusters", onboardAt(argoServer)); r.Code != 201 {
		t.Fatalf("onboard again: %d %s", r.Code, r.Body)
	}
	r := land()
	wantError(t, r, 409, "another call", "READY", "may have left the cluster record c1 at "+otherServer+" in ArgoCD instance a1")
	if strings.Contains(r.Body.String(), argoServer) {
		t.Errorf("it names the record of the READY cluster: %s", r.Body)
	}
	h.wantReadyAt(argoServer)
}

// The same for the calls that push a login for a READY cluster.
func TestLostLockOfReadyClusterKeepsRecord(t *testing.T) {
	for name, tc := range map[string]struct {
		left string // where the call makes its record
		code int
		call func(h *harness, cur resp) resp
	}{
		"move": {otherServer, 502, func(h *harness, cur resp) resp {
			return h.patchEndpoint("c1", map[string]any{"server": otherServer}, cur)
		}},
		"rotate": {argoServer, 409, func(h *harness, cur resp) resp {
			return h.do("POST", "/v1/clusters/c1:rotate-token", map[string]any{"access": map[string]any{"kubeconfig": "a3ViZWNvbmZpZw=="}}, "If-Match", etag(cur))
		}},
		"login": {argoServer, 409, func(h *harness, cur resp) resp {
			return h.put("/v1/clusters/c1/argocd-auth", map[string]any{"material": map[string]any{"token": "t"}}, cur)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			b := onboardAt(argoServer)
			if name != "rotate" {
				b["auth"] = map[string]any{"strategy": testMaterialStrategy, "material": map[string]any{"token": "t"}}
			}
			if r := h.do("POST", "/v1/clusters", b); r.Code != 201 {
				t.Fatalf("onboard: %d %s", r.Code, r.Body)
			}
			again := argoServer
			if tc.left == argoServer {
				// A record of ours that an earlier move left. The new cluster is there.
				again = otherServer
				h.argo.PutCluster(rec("c1", again))
				storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, again})
			}
			cur := h.do("GET", "/v1/clusters/c1", nil)
			land := heldCreate(t, h, func() resp { return tc.call(h, cur) })
			h.startReconciler(config.Reconcile{})
			h.remove()
			b["argocd_endpoint"] = map[string]any{"server": again}
			if r := h.do("POST", "/v1/clusters", b); r.Code != 201 {
				t.Fatalf("onboard again: %d %s", r.Code, r.Body)
			}
			wantError(t, land(), tc.code, "another call", "may have left the cluster record c1 at "+tc.left+" in ArgoCD instance a1")
			h.wantReadyAt(again)
		})
	}
}

// A rotation ends with the delete of the old token Secrets. When the lock is lost, the
// ones with the name of the cluster can be those of a new cluster on the same API
// server: the rotation then deletes none.
func TestLostLockOfRotationKeepsTokenOfNewCluster(t *testing.T) {
	for name, again := range map[string]string{"the new cluster has the same server": argoServer, "it has another address": otherServer} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			cur := h.do("POST", "/v1/clusters", onboardAt(argoServer))
			if cur.Code != 201 {
				t.Fatalf("onboard: %d %s", cur.Code, cur.Body)
			}
			land := heldCreate(t, h, func() resp {
				return h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(cur))
			})
			h.startReconciler(config.Reconcile{})
			h.remove()
			// What an offboard deletes when a ref or the inventory gives the kubeconfig.
			for _, s := range h.tokenSecrets(t) {
				if err := h.kube.CoreV1().Secrets("kube-system").Delete(t.Context(), s, metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if r := h.do("POST", "/v1/clusters", onboardAt(again)); r.Code != 201 {
				t.Fatalf("onboard again: %d %s", r.Code, r.Body)
			}
			want := h.tokenSecrets(t)
			if len(want) != 1 {
				t.Fatalf("token Secrets of the new cluster = %v", want)
			}
			wantError(t, land(), 409, "ArgoCD has the new login, but the row was not updated: cluster c1 is not the one of this call any more", "another call", "READY")
			if got := h.tokenSecrets(t); !slices.Equal(got, want) {
				t.Errorf("token Secrets = %v, want %v of the new cluster", got, want)
			}
		})
	}
}

// A second onboarding has the same server, but it made no record yet. Its row proves
// nothing about the record of the first call, so the answer of that call names it.
func TestLostLockNamesRecordThatNoRowKnows(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	land := heldCreate(t, h, func() resp { return h.do("POST", "/v1/clusters", onboardAt(argoServer)) })
	h.startReconciler(config.Reconcile{})
	h.remove()
	b := onboardAt(argoServer)
	b["auth"] = map[string]any{"strategy": testMaterialStrategy} // no material
	wantError(t, h.do("POST", "/v1/clusters", b), 422, "material")
	if c := h.cluster("c1"); !c.MadeNoRecord() {
		t.Fatalf("c1 is %s with record_servers %v", c.State, c.RecordServers)
	}
	wantError(t, land(), 409, "another call", "ONBOARDING", "may have left the cluster record c1 at "+argoServer+" in ArgoCD instance a1")
	if n := len(h.argo.ClustersNamed("c1")); n != 1 {
		t.Errorf("%d records", n)
	}
}

// The same for the project: the DELETE of an onboarding with no record keeps it.
func TestLostLockNamesProjectThatNoRowKnows(t *testing.T) {
	h := newHarness(t)
	throughFront(t, h, projectWrite, func() {
		h.loseLock()
		h.remove()
		b := onboardAt(argoServer)
		b["auth"] = map[string]any{"strategy": testMaterialStrategy} // no material
		wantError(t, h.do("POST", "/v1/clusters", b), 422, "material")
	})
	h.startReconciler(config.Reconcile{})
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 409, "ONBOARDING", "the project addons-c1 in ArgoCD instance a1")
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
