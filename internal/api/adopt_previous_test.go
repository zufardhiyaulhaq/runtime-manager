package api_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// sharedMsg is the SharedResourceWarning ArgoCD gives while the objects still
// carry the tracking-id of the removed Application old-app.
const sharedMsg = "Deployment/legacy is part of applications argocd/c1-legacy and old-app"

func adoptWith(h *harness, name, ifMatch string, body any) resp {
	h.t.Helper()
	return h.as("admin-token", "POST", "/v1/clusters/c1/instances/"+name+":adopt", body, "If-Match", ifMatch)
}

// startAdoptPrev imports legacy and adopts it with previous_applications.
func startAdoptPrev(h *harness, values map[string]any, prev ...string) store.Operation {
	h.t.Helper()
	r := adoptWith(h, "legacy", etag(adoptImport(h, "legacy", values)), map[string]any{"previous_applications": prev})
	if r.Code != 202 {
		h.t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	op := h.op(r.json(h.t)["operation"].(map[string]any)["id"].(string))
	if op.Kind != "adopt" || op.State != store.OpRunning {
		h.t.Fatalf("operation = %+v", op)
	}
	return op
}

func prevApps(t *testing.T, op store.Operation) []string {
	t.Helper()
	var p struct {
		Prev []string `json:"previous_applications"`
	}
	if err := json.Unmarshal(op.Params, &p); err != nil {
		t.Fatalf("params %s: %v", op.Params, err)
	}
	return p.Prev
}

// The objects keep the tracking-id of the Application the operator removed:
// with that Application in the list the warning is accounted for, and a
// clean comparison adopts.
func TestAdoptPreviousAppsAccountForSharedWarning(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdoptPrev(h, map[string]any{"replicas": 1}, "old-app")
	if got := prevApps(t, op); len(got) != 1 || got[0] != "old-app" {
		t.Errorf("params previous_applications = %v", got)
	}
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.argo.SetConditions("c1-legacy", []argoapi.Condition{{Type: "SharedResourceWarning", Message: sharedMsg}})
	h.argo.SetManagedResources("c1-legacy", deployDiff(
		deployState("1", "old-app:apps/Deployment:demo/legacy", ""),
		deployState("1", "c1-legacy:apps/Deployment:demo/legacy", "")))
	h.compared("c1-legacy", "OutOfSync")
	if done := h.waitOp(op.ID, store.OpSucceeded); done.Message != "adopted" {
		t.Errorf("message = %q", done.Message)
	}
	if !autoSync(h.argo.Apps()["c1-legacy"]) || h.instance("legacy").ManagementMode != "MANAGED" {
		t.Error("not adopted")
	}
}

// An accounted warning still goes through the normal comparison.
func TestAdoptPreviousAppsStillComparesValues(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdoptPrev(h, map[string]any{"replicas": 2}, "old-app")
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.argo.SetConditions("c1-legacy", []argoapi.Condition{{Type: "SharedResourceWarning", Message: sharedMsg}})
	h.argo.SetManagedResources("c1-legacy", deployDiff(
		deployState("1", "old-app:apps/Deployment:demo/legacy", ""),
		deployState("2", "c1-legacy:apps/Deployment:demo/legacy", "")))
	h.compared("c1-legacy", "OutOfSync")
	h.stopped(op, "c1-legacy", "adopt stopped: Deployment/demo/legacy: spec.replicas")
}

// An object tracked by an Application that is not in the list stops the
// adopt with the warning, as with no list.
func TestAdoptUndeclaredAppStops(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdoptPrev(h, map[string]any{"replicas": 1}, "old-app")
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	msg := "Deployment/legacy is part of applications argocd/c1-legacy and other-app"
	h.argo.SetConditions("c1-legacy", []argoapi.Condition{{Type: "SharedResourceWarning", Message: msg}})
	h.argo.SetManagedResources("c1-legacy", deployDiff(
		deployState("1", "other-app:apps/Deployment:demo/legacy", ""),
		deployState("1", "c1-legacy:apps/Deployment:demo/legacy", "")))
	h.compared("c1-legacy", "OutOfSync")
	h.stopped(op, "c1-legacy", "adopt stopped: "+msg)
}

// A warning with a live object that has no tracking-id cannot be explained
// by the list: stop.
func TestAdoptPreviousAppsNoTrackingStops(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdoptPrev(h, map[string]any{"replicas": 1}, "old-app")
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.argo.SetConditions("c1-legacy", []argoapi.Condition{{Type: "SharedResourceWarning", Message: sharedMsg}})
	h.argo.SetManagedResources("c1-legacy", deployDiff(deployState("1", "", "old-app"), deployState("1", "", "")))
	h.compared("c1-legacy", "Synced")
	h.stopped(op, "c1-legacy", "adopt stopped: "+sharedMsg)
}

// Until ArgoCD lists the objects, a warning is never accounted for: wait.
func TestAdoptPreviousAppsWaitsForObjects(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdoptPrev(h, map[string]any{"replicas": 1}, "old-app")
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.argo.SetConditions("c1-legacy", []argoapi.Condition{{Type: "SharedResourceWarning", Message: sharedMsg}})
	h.compared("c1-legacy", "Synced")
	h.passes(3)
	if o := h.op(op.ID); o.State != store.OpRunning || o.Message != "waiting for ArgoCD to list the objects" {
		t.Errorf("operation = %+v", o)
	}
	if autoSync(h.argo.Apps()["c1-legacy"]) || h.instance("legacy").ManagementMode != "IMPORTED" {
		t.Error("adopted before the objects were listed")
	}
	h.argo.SetManagedResources("c1-legacy", deployDiff(
		deployState("1", "old-app:apps/Deployment:demo/legacy", ""),
		deployState("1", "c1-legacy:apps/Deployment:demo/legacy", "")))
	h.waitOp(op.ID, store.OpSucceeded)
}

func TestAdoptBadPreviousApps(t *testing.T) {
	h := newHarness(t)
	h.ready()
	imp := adoptImport(h, "legacy", map[string]any{"replicas": 1})
	before := h.instance("legacy")
	ops := opsCount(h)
	eleven := make([]string, 11)
	for i := range eleven {
		eleven[i] = "app-" + strconv.Itoa(i)
	}
	for _, tc := range []struct {
		name string
		body any
		code int
		msg  string
	}{
		{"empty entry", map[string]any{"previous_applications": []string{"old", ""}}, 422, "must not be empty"},
		{"too many", map[string]any{"previous_applications": eleven}, 422, "at most 10"},
		{"duplicate", map[string]any{"previous_applications": []string{"old", "old"}}, 422, "more than once"},
		{"not a list", map[string]any{"previous_applications": "old"}, 400, "invalid JSON body"},
		{"unknown field", map[string]any{"previous": []string{"old"}}, 400, "invalid JSON body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := adoptWith(h, "legacy", etag(imp), tc.body)
			if r.Code != tc.code || !strings.Contains(r.Body.String(), tc.msg) {
				t.Errorf("adopt = %d %s, want %d with %q", r.Code, r.Body, tc.code, tc.msg)
			}
		})
	}
	if after := h.instance("legacy"); after.RV != before.RV || after.Generation != before.Generation {
		t.Errorf("row changed: %+v", after)
	}
	if n := opsCount(h); n != ops {
		t.Errorf("operations = %d, want %d", n, ops)
	}
	// An empty list is the same as no body.
	if r := adoptWith(h, "legacy", etag(imp), map[string]any{"previous_applications": []string{}}); r.Code != 202 {
		t.Errorf("empty list: %d %s", r.Code, r.Body)
	}
}

// A gated adopt keeps the list in its params through the approval, and the
// gate summary names it.
func TestGatedAdoptKeepsPreviousApps(t *testing.T) {
	h := gatedReady(t)
	r := importInst(h, "admin-token", "legacy", map[string]any{"addon": gatedAddon, "version": "1.0.0", "namespace": "demo"})
	op := waiting(h, adoptWith(h, "legacy", etag(r), map[string]any{"previous_applications": []string{"old-app"}}), "adopt")
	if reqs := h.gate.seen(); len(reqs) != 1 || !strings.Contains(reqs[0].Summary, "after removing old-app") {
		t.Errorf("gate requests = %+v", reqs)
	}
	h.decide(adapter.ApprovalApproved, "")
	run := h.op(op.ID)
	if got := prevApps(t, run); run.State != store.OpRunning || len(got) != 1 || got[0] != "old-app" {
		t.Fatalf("operation %+v, previous_applications %v", run, got)
	}
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.argo.SetConditions("c1-legacy", []argoapi.Condition{{Type: "SharedResourceWarning", Message: sharedMsg}})
	h.argo.SetManagedResources("c1-legacy", deployDiff(
		deployState("1", "old-app:apps/Deployment:demo/legacy", ""),
		deployState("1", "c1-legacy:apps/Deployment:demo/legacy", "")))
	h.compared("c1-legacy", "Synced")
	h.waitOp(op.ID, store.OpSucceeded)
}

// sharedPrev sets up the warning and the objects of a clean adopt whose
// objects still carry the tracking-id owner.
func sharedPrev(h *harness, owner string) {
	h.t.Helper()
	h.appCreated("c1-legacy")
	h.argo.SetConditions("c1-legacy", []argoapi.Condition{{Type: "SharedResourceWarning", Message: sharedMsg}})
	h.argo.SetManagedResources("c1-legacy", deployDiff(
		deployState("1", owner+":apps/Deployment:demo/legacy", ""),
		deployState("1", "c1-legacy:apps/Deployment:demo/legacy", "")))
	h.compared("c1-legacy", "OutOfSync")
}

// A previous Application that still exists is not removed: it would fight
// over the objects with ours. The adopt stops and names it.
func TestAdoptPreviousAppStillExistsStops(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.argo.PutApp(argoapi.Application{Metadata: argoapi.ObjectMeta{Name: "old-app"}, Spec: argoapi.ApplicationSpec{Project: "default"}})
	op := startAdoptPrev(h, map[string]any{"replicas": 1}, "old-app")
	h.startReconciler(config.Reconcile{})
	sharedPrev(h, "old-app")
	h.stopped(op, "c1-legacy", "adopt stopped: Application old-app still exists; delete it first")
}

// The "<namespace>_<name>" form reads the Application in that namespace.
func TestAdoptPreviousAppInNamespaceStillExistsStops(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.argo.PutApp(argoapi.Application{Metadata: argoapi.ObjectMeta{Name: "old-app", Namespace: "team"}, Spec: argoapi.ApplicationSpec{Project: "default"}})
	op := startAdoptPrev(h, map[string]any{"replicas": 1}, "team_old-app")
	h.startReconciler(config.Reconcile{})
	sharedPrev(h, "team_old-app")
	h.stopped(op, "c1-legacy", "adopt stopped: Application team_old-app still exists; delete it first")
	if q := h.argo.LastQuery("/api/v1/applications/old-app"); q.Get("appNamespace") != "team" {
		t.Errorf("appNamespace = %q, want team", q.Get("appNamespace"))
	}
}

// ArgoCD's 403 on the read (our token may not see that Application) goes on as
// before: the tracking-ids decide.
func TestAdoptPreviousAppForbiddenGoesOn(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdoptPrev(h, map[string]any{"replicas": 1}, "old-app")
	h.argo.FailNextWith("/api/v1/applications/old-app", 403, 7)
	h.startReconciler(config.Reconcile{})
	sharedPrev(h, "old-app")
	h.waitOp(op.ID, store.OpSucceeded)
	if h.argo.Calls("GET /api/v1/applications/old-app") == 0 {
		t.Error("the previous Application was never read")
	}
}

// A 404 or a 403 from a proxy says nothing about the previous Application. It
// still exists here, so the adopt must find it on a later pass and stop.
func TestAdoptPreviousAppProxyAnswerIsNoProof(t *testing.T) {
	for _, code := range []int{403, 404} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			h := newHarness(t)
			h.ready()
			h.argo.PutApp(argoapi.Application{Metadata: argoapi.ObjectMeta{Name: "old-app"}, Spec: argoapi.ApplicationSpec{Project: "default"}})
			op := startAdoptPrev(h, map[string]any{"replicas": 1}, "old-app")
			h.argo.FailNext("/api/v1/applications/old-app", code)
			h.startReconciler(config.Reconcile{})
			sharedPrev(h, "old-app")
			h.stopped(op, "c1-legacy", "adopt stopped: Application old-app still exists; delete it first")
			if n := h.argo.Calls("GET /api/v1/applications/old-app"); n < 2 {
				t.Errorf("%d reads of the previous Application, want the proxy's answer and one more", n)
			}
		})
	}
}

// A name that no Application can have, such as a whole tracking-id, is not
// asked for: ArgoCD's gateway has no route for it and answers a plain 404,
// which would stop the work on every cluster of this ArgoCD.
func TestAdoptPreviousAppImpossibleName(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdoptPrev(h, map[string]any{"replicas": 1}, "old-app:apps/Deployment:demo/legacy")
	h.argo.ProxyNotFound("/api/v1/applications/old-app:")
	h.startReconciler(config.Reconcile{})
	sharedPrev(h, "old-app")
	h.stopped(op, "c1-legacy", "adopt stopped: "+sharedMsg)
	if h.argo.Calls("GET /api/v1/applications/c1-legacy") == 0 {
		t.Error("the Application of the adopt was never read, so this test proves nothing")
	}
	if n := h.argo.Calls("GET /api/v1/applications/old-app:apps/Deployment:demo/legacy"); n != 0 {
		t.Errorf("the impossible name was sent %d times", n)
	}
}
