package api_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// offboard sends DELETE /v1/clusters/{name} with the cluster's current ETag.
// An empty mode leaves the query out.
func (h *harness) offboard(name, mode string) resp {
	h.t.Helper()
	cur := h.do("GET", "/v1/clusters/"+name, nil)
	path := "/v1/clusters/" + name
	if mode != "" {
		path += "?mode=" + mode
	}
	return h.do("DELETE", path, nil, "If-Match", etag(cur))
}

// offboardOp checks a 202 and returns the Operation id.
func (h *harness) offboardOp(r resp) string {
	h.t.Helper()
	if r.Code != http.StatusAccepted {
		h.t.Fatalf("offboard: %d %s", r.Code, r.Body)
	}
	return r.json(h.t)["id"].(string)
}

func (h *harness) op(id string) store.Operation {
	h.t.Helper()
	o, err := h.store.GetOperation(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return o
}

func (h *harness) waitOp(id, state string) store.Operation {
	h.t.Helper()
	eventually(h.t, 10*time.Second, "operation "+state, func() bool { return h.op(id).State == state })
	return h.op(id)
}

func (h *harness) cluster(name string) store.Cluster {
	h.t.Helper()
	c, err := h.store.GetCluster(context.Background(), name)
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

func (h *harness) instance(name string) store.Instance {
	h.t.Helper()
	i, err := h.store.GetInstance(context.Background(), "c1", name)
	if err != nil {
		h.t.Fatal(err)
	}
	return i
}

// install puts an instance of addon name and waits for its Application.
// healthy marks the Application synced and healthy, so dependents can start.
func (h *harness) install(name string, healthy bool) string {
	h.t.Helper()
	r := put(h, name, map[string]any{"addon": name})
	if r.Code != 201 {
		h.t.Fatalf("install %s: %d %s", name, r.Code, r.Body)
	}
	app := "c1-" + name
	eventually(h.t, 5*time.Second, "application "+app, func() bool { _, ok := h.argo.Apps()[app]; return ok })
	if healthy {
		a := h.argo.Apps()[app]
		h.argo.SetStatus(app, argoapi.ApplicationStatus{
			Sync:   argoapi.SyncStatus{Status: "Synced", ComparedTo: argoapi.ComparedTo{Source: a.Spec.Source}},
			Health: argoapi.HealthStatus{Status: "Healthy"},
		})
	}
	return r.json(h.t)["operation"].(map[string]any)["id"].(string)
}

func (h *harness) clusterCall(prefix string) []string {
	var out []string
	for _, c := range h.argo.ClusterCalls() {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// deleteCall is a delete by server as the client sends it: ':' escaped too.
func deleteCall(server string) string {
	return "DELETE /api/v1/clusters/" + strings.ReplaceAll(url.PathEscape(server), ":", "%3A")
}

// checkOffboarded checks what every finished offboard leaves behind.
func (h *harness) checkOffboarded(name string) {
	h.t.Helper()
	if c := h.cluster(name); c.State != store.ClusterOffboarded {
		h.t.Errorf("cluster %s state = %s", name, c.State)
	}
	if _, ok := h.argo.Projects()["addons-"+name]; ok {
		h.t.Errorf("project addons-%s still in ArgoCD", name)
	}
	if recs := h.argo.ClustersNamed(name); len(recs) != 0 {
		h.t.Errorf("ArgoCD records named %s = %+v", name, recs)
	}
	for app, a := range h.argo.Apps() {
		if a.Spec.Project == "addons-"+name {
			h.t.Errorf("application %s still in project addons-%s", app, name)
		}
	}
}

func TestOffboardOrphan(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.startReconciler(config.Reconcile{})
	h.install("a", true)
	h.install("b", false)

	r := h.offboard("c1", "")
	id := h.offboardOp(r)
	b := r.json(t)
	if b["kind"] != "offboard" || b["state"] != "RUNNING" || b["params"].(map[string]any)["mode"] != "orphan" {
		t.Errorf("operation = %v", b)
	}
	op := h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
	dels := h.argo.Deletes()
	if len(dels) != 2 {
		t.Errorf("deletes = %+v", dels)
	}
	for _, d := range dels {
		if d.Cascade {
			t.Errorf("orphan mode deleted %s with cascade", d.Name)
		}
	}
	for _, n := range []string{"a", "b"} {
		i := h.instance(n)
		if i.State != store.StateDisabled || i.Desired || i.ObservedGeneration != i.Generation {
			t.Errorf("instance %s = %+v", n, i)
		}
	}
	if !strings.Contains(op.Message, "ServiceAccount kept") {
		t.Errorf("message = %q", op.Message)
	}
	audit := h.tableText(t, "audit_log")
	if !strings.Contains(audit, "offboard") || strings.Contains(audit, "SENTINEL") || strings.Contains(audit, "jwt-1") {
		t.Errorf("audit = %s", audit)
	}
}

func TestOffboardDeletesEveryRecord(t *testing.T) {
	h := newHarness(t)
	h.ready()
	// A failed endpoint change left a second record with our name.
	const old = "https://10.0.0.99:6443"
	h.argo.PutCluster(argoapi.Cluster{Name: "c1", Server: old})
	storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, old})
	// Its first delete fails; the next pass must try again.
	h.argo.FailClusterDelete(old)
	h.startReconciler(config.Reconcile{})
	id := h.offboardOp(h.offboard("c1", "orphan"))
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
	if n := len(h.clusterCall(deleteCall(old))); n != 2 {
		t.Errorf("deletes of %s = %d, want 2 (one failed, one retried)", old, n)
	}
	if n := len(h.clusterCall(deleteCall(argoServer))); n != 1 {
		t.Errorf("deletes of %s = %d", argoServer, n)
	}
	if got := h.clusterCall("DELETE /api/v1/clusters/c1"); len(got) != 0 {
		t.Errorf("delete by name sent: %v", got)
	}
}

func TestOffboardMissingRecordIsDone(t *testing.T) {
	h := newHarness(t)
	h.ready()
	c := argocd.New(adapter.ArgoCDInstance{URL: h.argo.URL(), Token: "argo-token"}, nil)
	if err := c.DeleteClusterByServer(context.Background(), argoServer); err != nil {
		t.Fatal(err)
	}
	h.startReconciler(config.Reconcile{})
	id := h.offboardOp(h.offboard("c1", ""))
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
	if got := h.clusterCall("GET /api/v1/clusters/"); len(got) != 0 {
		t.Errorf("GET by name sent: %v", got)
	}
	if n := len(h.clusterCall(deleteCall(argoServer))); n != 1 {
		t.Errorf("deletes after the test's own = %d, want only the test's", n)
	}
}

// Real ArgoCD answers 403, not 404, for a delete of a record that is gone.
// A record that someone else deleted between our list and our delete is done.
func TestOffboardMissingRecordForbidden(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.argo.ForbidMissingClusterDelete()
	h.argo.RemoveBeforeDelete(argoServer)
	h.startReconciler(config.Reconcile{})
	id := h.offboardOp(h.offboard("c1", ""))
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
	if n := len(h.clusterCall(deleteCall(argoServer))); n != 1 {
		t.Errorf("deletes = %d, want 1", n)
	}
	// The 403 was settled in the same pass by listing again, not by a
	// failed pass and a retry.
	if logs := h.rlogs.String(); strings.Contains(logs, "permission denied") {
		t.Errorf("the 403 failed a pass: %s", logs)
	}
}

// A 404 on a delete is not proof the record is gone (a wrong path answers
// 404 too). The offboard lists the server again, sees the record, and the next
// pass deletes it.
func TestOffboardDelete404IsNotDone(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.argo.FailClusterDeleteWith(argoServer, http.StatusNotFound)
	h.startReconciler(config.Reconcile{})
	id := h.offboardOp(h.offboard("c1", ""))
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
	if n := len(h.clusterCall(deleteCall(argoServer))); n != 2 {
		t.Errorf("deletes of %s = %d, want 2 (the 404, then the retry)", argoServer, n)
	}
}

func TestOffboardUninstallOrder(t *testing.T) {
	h := newHarness(t)
	h.ready()
	// a keeps its objects; b (which depends on a) removes them.
	storetest.Exec(t, h.store, `UPDATE addons SET uninstall_policy = 'orphan' WHERE name = 'a'`)
	h.startReconciler(config.Reconcile{})
	h.install("a", true)
	h.install("b", false)
	id := h.offboardOp(h.offboard("c1", "uninstall"))
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
	dels := h.argo.Deletes()
	if len(dels) != 2 || dels[0].Name != "c1-b" || dels[1].Name != "c1-a" {
		t.Fatalf("deletes = %+v, want c1-b then c1-a", dels)
	}
	if !dels[0].Cascade || dels[1].Cascade {
		t.Errorf("cascade does not follow the uninstall policy: %+v", dels)
	}
}

func TestOffboardSkipsCleanupWithoutKubeconfig(t *testing.T) {
	h := newHarness(t)
	h.ready() // the kubeconfig came inline and was not stored
	h.startReconciler(config.Reconcile{})
	id := h.offboardOp(h.offboard("c1", ""))
	op := h.waitOp(id, store.OpSucceeded)
	if !strings.Contains(op.Message, "ServiceAccount kept") {
		t.Errorf("message = %q", op.Message)
	}
	if _, err := h.kube.CoreV1().ServiceAccounts("kube-system").Get(context.Background(), "argocd-manager", metav1.GetOptions{}); err != nil {
		t.Errorf("ServiceAccount: %v", err)
	}
}

func TestOffboardRunsCleanup(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	if err := h.creds.Put(context.Background(), "db://kubeconfigs/c1", []byte("admin-kubeconfig")); err != nil {
		t.Fatal(err)
	}
	body := onboardBody("c1", "a1")
	body["access"] = map[string]any{"kubeconfig_ref": "db://kubeconfigs/c1"}
	if r := h.do("POST", "/v1/clusters", body); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	if len(h.tokenSecrets(t)) == 0 {
		t.Fatal("onboarding made no token Secret")
	}
	h.startReconciler(config.Reconcile{})
	id := h.offboardOp(h.offboard("c1", ""))
	op := h.waitOp(id, store.OpSucceeded)
	if strings.Contains(op.Message, "kept") {
		t.Errorf("message = %q", op.Message)
	}
	ctx := context.Background()
	if _, err := h.kube.CoreV1().ServiceAccounts("kube-system").Get(ctx, "argocd-manager", metav1.GetOptions{}); err == nil {
		t.Error("ServiceAccount still there")
	}
	if _, err := h.kube.RbacV1().ClusterRoleBindings().Get(ctx, "argocd-manager", metav1.GetOptions{}); err == nil {
		t.Error("ClusterRoleBinding still there")
	}
	if s := h.tokenSecrets(t); len(s) != 0 {
		t.Errorf("token Secrets = %v", s)
	}
}

// A 404 from something in front of ArgoCD is not "gone". For as long as it
// lasts the offboard waits: nothing more is deleted and the login on the
// cluster stays. When ArgoCD is back the offboard finishes.
func TestOffboardWaitsForProxy404(t *testing.T) {
	for _, mode := range []string{"orphan", "uninstall"} {
		for _, tc := range []struct{ name, prefix, call string }{
			{"every call", "/", "GET /api/v1/projects/addons-c1"},
			{"application list", "GET /api/v1/applications", "GET /api/v1/applications"},
			{"project delete", "DELETE /api/v1/projects/", "DELETE /api/v1/projects/addons-c1"},
			{"record list", "GET /api/v1/clusters", "GET /api/v1/clusters"},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				h := newHarness(t)
				h.seedArgoCD("a1")
				h.catalog()
				ctx := context.Background()
				if err := h.creds.Put(ctx, "db://kubeconfigs/c1", []byte("admin-kubeconfig")); err != nil {
					t.Fatal(err)
				}
				body := onboardBody("c1", "a1")
				body["access"] = map[string]any{"kubeconfig_ref": "db://kubeconfigs/c1"}
				if r := h.do("POST", "/v1/clusters", body); r.Code != 201 {
					t.Fatalf("onboard: %d %s", r.Code, r.Body)
				}
				h.startReconciler(config.Reconcile{})
				h.install("a", true)
				h.install("b", false)

				h.argo.ProxyNotFound(tc.prefix)
				id := h.offboardOp(h.offboard("c1", mode))
				start := h.argo.Calls(tc.call)
				eventually(t, 10*time.Second, "3 passes", func() bool {
					return h.argo.Calls(tc.call) >= start+3 || h.op(id).State != store.OpRunning
				})
				if op := h.op(id); op.State != store.OpRunning || !strings.Contains(op.Message, "404 from something in front of ArgoCD") {
					t.Errorf("operation = %s %q, want RUNNING and the cause", op.State, op.Message)
				}
				if c := h.cluster("c1"); c.State != store.ClusterOffboarding {
					t.Errorf("cluster state = %s", c.State)
				}
				if tc.prefix == "/" && (len(h.argo.Apps()) != 2 || len(h.argo.Projects()) != 1) {
					t.Errorf("ArgoCD changed: apps %v, projects %v", h.argo.Apps(), h.argo.Projects())
				}
				if len(h.argo.ClustersNamed("c1")) != 1 {
					t.Error("the record is gone")
				}
				if _, err := h.kube.CoreV1().ServiceAccounts("kube-system").Get(ctx, "argocd-manager", metav1.GetOptions{}); err != nil {
					t.Errorf("ServiceAccount: %v", err)
				}
				if len(h.tokenSecrets(t)) == 0 {
					t.Error("the token Secret is gone")
				}

				h.argo.EndProxyNotFound()
				h.waitOp(id, store.OpSucceeded)
				h.checkOffboarded("c1")
				if _, err := h.kube.CoreV1().ServiceAccounts("kube-system").Get(ctx, "argocd-manager", metav1.GetOptions{}); err == nil {
					t.Error("ServiceAccount still there after the offboard")
				}
			})
		}
	}
}

// A list never answers "not found" for an empty result, so a 404 on a list
// is an error, also when it looks like ArgoCD's own.
func TestOffboardList404IsNotEmpty(t *testing.T) {
	for _, list := range []string{"GET /api/v1/applications", "GET /api/v1/clusters"} {
		t.Run(list, func(t *testing.T) {
			h := newHarness(t)
			h.ready()
			if r := put(h, "a", map[string]any{"addon": "a"}); r.Code != 201 {
				t.Fatalf("install: %d %s", r.Code, r.Body)
			}
			h.argo.PutApp(teamApp("c1-a"))
			h.setAppLabel("c1-a", true)
			id := h.offboardOp(h.offboard("c1", ""))
			h.argo.FailNextWith(list, http.StatusNotFound, 5)
			h.startReconciler(config.Reconcile{})
			h.waitOp(id, store.OpSucceeded)
			h.checkOffboarded("c1")
		})
	}
}

// Review Focus 4: once the cluster is OFFBOARDING no pass writes any of its
// Applications, its AppProject or its cluster record.
func TestNoUpsertWhileOffboarding(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.startReconciler(config.Reconcile{})
	install := h.install("a", false) // still RUNNING: not healthy yet
	if s := h.op(install).State; s != store.OpRunning {
		t.Fatalf("install op = %s", s)
	}
	id := h.offboardOp(h.offboard("c1", ""))
	posts := map[string]int{}
	for _, p := range []string{"POST /api/v1/applications", "POST /api/v1/projects", "POST /api/v1/clusters"} {
		posts[p] = h.argo.Calls(p)
	}
	if s := h.op(install).State; s != store.OpSuperseded {
		t.Errorf("install op = %s, want SUPERSEDED", s)
	}
	if i := h.instance("a"); i.Desired || i.Generation != 2 {
		t.Errorf("instance = %+v", i)
	}
	// Drift that a READY cluster would undo.
	if a, ok := h.argo.Apps()["c1-a"]; ok {
		a.Spec.Source.Helm.ValuesObject = map[string]any{"replicas": float64(9)}
		h.argo.PutApp(a)
	}
	h.waitOp(id, store.OpSucceeded)
	time.Sleep(300 * time.Millisecond) // a few more passes
	for p, n := range posts {
		if got := h.argo.Calls(p); got != n {
			t.Errorf("%s: %d calls after the DELETE", p, got-n)
		}
	}
	if s := h.op(install).State; s != store.OpSuperseded {
		t.Errorf("install op = %s after offboarding", s)
	}
}

func TestOffboardIdempotentAndRetry(t *testing.T) {
	h := newHarness(t)
	h.ready()
	// An Application that no instance owns is left alone, and it holds up
	// the offboard until it is gone.
	stray := argoapi.Application{Metadata: argoapi.ObjectMeta{Name: "c1-stray", Namespace: "argocd"}, Spec: argoapi.ApplicationSpec{Project: "addons-c1"}}
	h.argo.PutApp(stray)
	h.startReconciler(config.Reconcile{OperationTimeout: time.Second})
	stale := h.do("GET", "/v1/clusters/c1", nil)
	first := h.offboardOp(h.offboard("c1", ""))

	again := h.offboard("c1", "orphan")
	if got := h.offboardOp(again); got != first {
		t.Errorf("second DELETE started %s, want %s", got, first)
	}
	if r := h.offboard("c1", "uninstall"); r.Code != http.StatusConflict {
		t.Errorf("other mode while running: %d %s", r.Code, r.Body)
	}
	if r := h.do("DELETE", "/v1/clusters/c1", nil, "If-Match", etag(stale)); r.Code != http.StatusPreconditionFailed {
		t.Errorf("stale ETag: %d %s", r.Code, r.Body)
	}

	op := h.waitOp(first, store.OpFailed)
	if !strings.Contains(op.Message, "timed out") || !strings.Contains(op.Message, "c1-stray") {
		t.Errorf("message = %q", op.Message)
	}
	if c := h.cluster("c1"); c.State != store.ClusterOffboarding {
		t.Errorf("state = %s", c.State)
	}
	if _, ok := h.argo.Apps()["c1-stray"]; !ok {
		t.Fatal("stray application deleted")
	}

	stray.Spec.Project = "default"
	h.argo.PutApp(stray)
	retry := h.offboardOp(h.offboard("c1", ""))
	if retry == first {
		t.Fatal("DELETE after a failure returned the failed operation")
	}
	h.waitOp(retry, store.OpSucceeded)
	h.checkOffboarded("c1")
	if r := h.offboard("c1", ""); r.Code != http.StatusConflict {
		t.Errorf("DELETE of an OFFBOARDED cluster: %d %s", r.Code, r.Body)
	}
}

// An onboard or an adopt of an OFFBOARDING cluster answers 409. When the offboard
// FAILED, waiting does not help, so the text names the call that ends it.
func TestOffboardingSaysHowItEnds(t *testing.T) {
	for origin, word := range map[string]string{store.OriginOnboarded: "offboard", store.OriginAdopted: "release"} {
		t.Run(origin, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			onboard := func() resp { return h.do("POST", "/v1/clusters", onboardAt(argoServer)) }
			adopt := func() resp { return h.adopt("c1", map[string]any{"argocd_instance": "a1"}) }
			first := onboard
			if origin == store.OriginAdopted {
				h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
				first = adopt
			}
			if r := first(); r.Code != 201 {
				t.Fatalf("%d %s", r.Code, r.Body)
			}
			// An Application that no instance owns holds up the offboard.
			stray := argoapi.Application{Metadata: argoapi.ObjectMeta{Name: "c1-stray", Namespace: "argocd"}, Spec: argoapi.ApplicationSpec{Project: "addons-c1"}}
			h.argo.PutApp(stray)
			h.startReconciler(config.Reconcile{OperationTimeout: time.Second})
			h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpFailed)

			end := "; if its last " + word + " failed, send DELETE /v1/clusters/c1 again"
			wantError(t, onboard(), 409, "cluster c1 ("+origin+") is OFFBOARDING; onboard it again when it is OFFBOARDED"+end)
			wantError(t, adopt(), 409, "cluster c1 ("+origin+") is OFFBOARDING; adopt it when it is OFFBOARDED"+end)

			stray.Spec.Project = "default"
			h.argo.PutApp(stray)
			h.remove()
			if r := first(); r.Code != 201 {
				t.Errorf("after the DELETE: %d %s", r.Code, r.Body)
			}
		})
	}
}

// The same for a server that an OFFBOARDING cluster still holds after a cut move.
func TestReservedServerOfFailedOffboard(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	if r := h.do("POST", "/v1/clusters", onboardAt(argoServer)); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, newServer})
	stray := argoapi.Application{Metadata: argoapi.ObjectMeta{Name: "c1-stray", Namespace: "argocd"}, Spec: argoapi.ApplicationSpec{Project: "addons-c1"}}
	h.argo.PutApp(stray)
	h.startReconciler(config.Reconcile{OperationTimeout: time.Second})
	h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpFailed)

	c2 := onboardOn("c2", "a1", newServer)
	wantError(t, h.do("POST", "/v1/clusters", c2), 409, usedBy(newServer, "c1", "a1")+"; c1 is being offboarded: the server is free when that ends; if its last offboard failed, send DELETE /v1/clusters/c1 again")

	stray.Spec.Project = "default"
	h.argo.PutApp(stray)
	h.remove()
	if r := h.do("POST", "/v1/clusters", c2); r.Code != 201 {
		t.Errorf("after the DELETE: %d %s", r.Code, r.Body)
	}
}

func TestOffboardBadMode400(t *testing.T) {
	h := newHarness(t)
	h.ready()
	cur := h.do("GET", "/v1/clusters/c1", nil)
	if r := h.do("DELETE", "/v1/clusters/c1?mode=cascade", nil, "If-Match", etag(cur)); r.Code != http.StatusBadRequest {
		t.Errorf("bad mode: %d %s", r.Code, r.Body)
	}
	if r := h.do("DELETE", "/v1/clusters/c1", nil); r.Code != http.StatusPreconditionRequired {
		t.Errorf("no If-Match: %d %s", r.Code, r.Body)
	}
	if r := h.as("ops-token", "DELETE", "/v1/clusters/c1", nil, "If-Match", etag(cur)); r.Code != http.StatusForbidden {
		t.Errorf("operator: %d %s", r.Code, r.Body)
	}
	if c := h.cluster("c1"); c.State != store.ClusterReady {
		t.Errorf("state = %s", c.State)
	}
	if n := opsCount(h); n != 0 {
		t.Errorf("operations = %d", n)
	}
}

func TestReonboardAfterOffboard(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.startReconciler(config.Reconcile{})
	h.install("a", true)
	id := h.offboardOp(h.offboard("c1", ""))
	h.waitOp(id, store.OpSucceeded)

	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r.Code != 201 || r.json(t)["state"] != "READY" {
		t.Fatalf("onboard again: %d %s", r.Code, r.Body)
	}
	eventually(t, 5*time.Second, "project addons-c1", func() bool { _, ok := h.argo.Projects()["addons-c1"]; return ok })
	time.Sleep(300 * time.Millisecond) // a few passes on the READY cluster
	if _, ok := h.argo.Apps()["c1-a"]; ok {
		t.Error("c1-a installed again by itself")
	}
	if i := h.instance("a"); i.State != store.StateDisabled || i.Desired {
		t.Errorf("instance = %+v", i)
	}
}

func TestDeleteArgoCDAfterOffboard(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	for i, name := range []string{"c1", "c2"} {
		body := onboardBody(name, "a1")
		body["argocd_endpoint"] = map[string]any{"server": "https://10.0.0." + string(rune('1'+i)) + ":6443"}
		if r := h.do("POST", "/v1/clusters", body); r.Code != 201 {
			t.Fatalf("onboard %s: %d %s", name, r.Code, r.Body)
		}
	}
	h.startReconciler(config.Reconcile{})
	del := func() resp {
		cur := h.do("GET", "/v1/argocd-instances/a1", nil)
		return h.do("DELETE", "/v1/argocd-instances/a1", nil, "If-Match", etag(cur))
	}
	if r := del(); r.Code != http.StatusConflict {
		t.Fatalf("delete with clusters: %d %s", r.Code, r.Body)
	}
	id1 := h.offboardOp(h.offboard("c1", ""))
	h.waitOp(id1, store.OpSucceeded)
	if r := del(); r.Code != http.StatusConflict {
		t.Fatalf("delete with c2 READY: %d %s", r.Code, r.Body)
	}
	id2 := h.offboardOp(h.offboard("c2", ""))
	h.waitOp(id2, store.OpSucceeded)
	h.checkOffboarded("c1")
	h.checkOffboarded("c2")
	if r := del(); r.Code != http.StatusNoContent {
		t.Fatalf("delete after offboarding: %d %s", r.Code, r.Body)
	}
}

// A ServiceAccount and ClusterRoleBinding that were on the cluster before
// onboarding are used for the login, but offboarding keeps them and says so.
func TestOffboardKeepsServiceAccountItDidNotCreate(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	ctx := context.Background()
	if _, err := h.kube.CoreV1().ServiceAccounts("kube-system").Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "argocd-manager", Namespace: "kube-system"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.kube.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "argocd-manager"},
		RoleRef: rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.creds.Put(ctx, "db://kubeconfigs/c1", []byte("admin-kubeconfig")); err != nil {
		t.Fatal(err)
	}
	body := onboardBody("c1", "a1")
	body["access"] = map[string]any{"kubeconfig_ref": "db://kubeconfigs/c1"}
	if r := h.do("POST", "/v1/clusters", body); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.startReconciler(config.Reconcile{})
	id := h.offboardOp(h.offboard("c1", ""))
	op := h.waitOp(id, store.OpSucceeded)
	if !strings.Contains(op.Message, "kept") || !strings.Contains(op.Message, "not created by runtime-manager") {
		t.Errorf("message = %q", op.Message)
	}
	if _, err := h.kube.CoreV1().ServiceAccounts("kube-system").Get(ctx, "argocd-manager", metav1.GetOptions{}); err != nil {
		t.Errorf("ServiceAccount deleted: %v", err)
	}
	if _, err := h.kube.RbacV1().ClusterRoleBindings().Get(ctx, "argocd-manager", metav1.GetOptions{}); err != nil {
		t.Errorf("ClusterRoleBinding deleted: %v", err)
	}
	if s := h.tokenSecrets(t); len(s) != 0 {
		t.Errorf("token Secrets = %v", s)
	}
}
