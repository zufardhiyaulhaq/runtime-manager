package api_test

import (
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// adoptImport imports addon a 1.0.0 into namespace demo, as another tool
// installed it.
func adoptImport(h *harness, name string, values map[string]any, hdr ...string) resp {
	h.t.Helper()
	body := map[string]any{"addon": "a", "version": "1.0.0", "namespace": "demo", "values": values}
	r := importInst(h, "admin-token", name, body, hdr...)
	if r.Code != 201 && r.Code != 200 {
		h.t.Fatalf("import %s: %d %s", name, r.Code, r.Body)
	}
	return r
}

func adopt(h *harness, name, ifMatch string) resp {
	h.t.Helper()
	return h.as("ops-token", "POST", "/v1/clusters/c1/instances/"+name+":adopt", nil, "If-Match", ifMatch)
}

// startAdopt imports name and adopts it; it returns the RUNNING Operation.
func startAdopt(h *harness, name string, values map[string]any) store.Operation {
	h.t.Helper()
	r := adopt(h, name, etag(adoptImport(h, name, values)))
	if r.Code != 202 {
		h.t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	op := h.op(r.json(h.t)["operation"].(map[string]any)["id"].(string))
	if op.Kind != "adopt" || op.State != store.OpRunning {
		h.t.Fatalf("operation = %+v", op)
	}
	return op
}

// appCreated waits for the Application of an adopt and returns it.
func (h *harness) appCreated(app string) argoapi.Application {
	h.t.Helper()
	eventually(h.t, 5*time.Second, "application "+app, func() bool { _, ok := h.argo.Apps()[app]; return ok })
	return h.argo.Apps()[app]
}

// compared sets the status ArgoCD gives after it compared app with its
// current source.
func (h *harness) compared(app, sync string) {
	h.t.Helper()
	a := h.argo.Apps()[app]
	h.argo.SetStatus(app, argoapi.ApplicationStatus{
		Sync:   argoapi.SyncStatus{Status: sync, ComparedTo: argoapi.ComparedTo{Source: a.Spec.Source, Destination: a.Spec.Destination}},
		Health: argoapi.HealthStatus{Status: "Healthy"},
	})
}

func autoSync(a argoapi.Application) bool {
	return a.Spec.SyncPolicy != nil && a.Spec.SyncPolicy.Automated != nil
}

// deployState is a Deployment demo/legacy as ArgoCD sends it: a JSON string.
func deployState(replicas, tracking, instanceLabel string) string {
	meta := `"name":"legacy","namespace":"demo"`
	if tracking != "" {
		meta += `,"annotations":{"argocd.argoproj.io/tracking-id":"` + tracking + `"}`
	}
	if instanceLabel != "" {
		meta += `,"labels":{"app.kubernetes.io/instance":"` + instanceLabel + `"}`
	}
	return `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{` + meta + `},"spec":{"replicas":` + replicas + `}}`
}

func deployDiff(live, predicted string) []argoapi.ResourceDiff {
	return []argoapi.ResourceDiff{{Group: "apps", Kind: "Deployment", Namespace: "demo", Name: "legacy",
		LiveState: live, NormalizedLiveState: live, PredictedLiveState: predicted}}
}

// stopped checks an adopt that stopped: the Operation FAILED with msg, the
// row is still IMPORTED, the Application is still there with auto-sync off,
// and nothing was deleted.
func (h *harness) stopped(op store.Operation, app, msg string) {
	h.t.Helper()
	got := h.waitOp(op.ID, store.OpFailed)
	if got.Message != msg {
		h.t.Errorf("message = %q, want %q", got.Message, msg)
	}
	h.passes(2)
	if i := h.instance("legacy"); i.ManagementMode != "IMPORTED" {
		h.t.Errorf("mode = %s", i.ManagementMode)
	}
	a, ok := h.argo.Apps()[app]
	if !ok || autoSync(a) {
		h.t.Errorf("application kept %v, auto-sync %v", ok, autoSync(a))
	}
	if d := h.argo.Deletes(); len(d) != 0 {
		h.t.Errorf("deletes = %v", d)
	}
}

func TestAdoptCleanBecomesManaged(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdopt(h, "legacy", map[string]any{"replicas": 1})
	if op.TargetGeneration != 2 || h.instance("legacy").Generation != 2 {
		t.Errorf("target generation %d, row %d", op.TargetGeneration, h.instance("legacy").Generation)
	}
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.compared("c1-legacy", "Synced")
	done := h.waitOp(op.ID, store.OpSucceeded)
	if done.Message != "adopted" {
		t.Errorf("message = %q", done.Message)
	}
	i := h.instance("legacy")
	if i.ManagementMode != "MANAGED" || i.State == store.StateUnknown || i.LastError != "" {
		t.Errorf("instance = %+v", i)
	}
	a := h.argo.Apps()["c1-legacy"]
	if !autoSync(a) || a.Spec.Source.Helm.ReleaseName != "legacy" {
		t.Errorf("application = %+v", a.Spec)
	}
	if acts := auditActions(h, "instance/c1/legacy"); len(acts) != 3 || acts[0] != "adopted" || acts[1] != "adopt" || acts[2] != "import" {
		t.Errorf("audit = %v", acts)
	}
	// The normal pass owns it now and makes it READY.
	eventually(t, 5*time.Second, "READY", func() bool { return h.instance("legacy").State == store.StateReady })
	if d := h.argo.Deletes(); len(d) != 0 {
		t.Errorf("deletes = %v", d)
	}
}

func TestAdoptCreatesWithoutAutoSync(t *testing.T) {
	h := newHarness(t)
	h.ready()
	body := map[string]any{"addon": "a", "version": "1.0.0", "namespace": "demo", "release_name": "legacy", "values": map[string]any{"replicas": 1}}
	r := importInst(h, "admin-token", "web", body)
	if a := adopt(h, "web", etag(r)); a.Code != 202 {
		t.Fatalf("adopt: %d %s", a.Code, a.Body)
	}
	h.startReconciler(config.Reconcile{})
	a := h.appCreated("c1-web")
	if autoSync(a) {
		t.Errorf("first write has auto-sync: %+v", a.Spec.SyncPolicy)
	}
	if a.Spec.Source.Helm == nil || a.Spec.Source.Helm.ReleaseName != "legacy" {
		t.Errorf("source = %+v", a.Spec.Source)
	}
	// The sync options stay; only automated is gone.
	if a.Spec.SyncPolicy == nil || len(a.Spec.SyncPolicy.SyncOptions) == 0 || a.Spec.SyncPolicy.SyncOptions[0] != "CreateNamespace=true" {
		t.Errorf("sync policy = %+v", a.Spec.SyncPolicy)
	}
}

func TestAdoptWaitsForComparison(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdopt(h, "legacy", map[string]any{"replicas": 1})
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	// No status yet.
	h.passes(3)
	if o := h.op(op.ID); o.State != store.OpRunning || o.Message != "waiting for ArgoCD to compare" {
		t.Errorf("operation = %+v", o)
	}
	// A comparison with an older source does not count, even Synced.
	old := h.argo.Apps()["c1-legacy"].Spec.Source
	old.TargetRevision = "0.9.0"
	h.argo.SetStatus("c1-legacy", argoapi.ApplicationStatus{Sync: argoapi.SyncStatus{Status: "Synced", ComparedTo: argoapi.ComparedTo{Source: old}}})
	h.passes(3)
	// Unknown does not count either.
	h.compared("c1-legacy", "Unknown")
	h.passes(3)
	if o := h.op(op.ID); o.State != store.OpRunning || o.Message != "waiting for ArgoCD to compare" {
		t.Errorf("operation = %+v", o)
	}
	if autoSync(h.argo.Apps()["c1-legacy"]) || h.instance("legacy").ManagementMode != "IMPORTED" {
		t.Error("auto-sync turned on before a current comparison")
	}
	h.compared("c1-legacy", "Synced")
	h.waitOp(op.ID, store.OpSucceeded)
}

func TestAdoptTrackingOnlyDiffIsClean(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdopt(h, "legacy", map[string]any{"replicas": 1})
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.argo.SetManagedResources("c1-legacy", deployDiff(
		deployState("1", "old-app:apps/Deployment:demo/legacy", "old-app"),
		deployState("1", "c1-legacy:apps/Deployment:demo/legacy", "")))
	h.compared("c1-legacy", "OutOfSync")
	h.waitOp(op.ID, store.OpSucceeded)
	if !autoSync(h.argo.Apps()["c1-legacy"]) || h.instance("legacy").ManagementMode != "MANAGED" {
		t.Error("not adopted")
	}
}

func TestAdoptValuesDiffStops(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdopt(h, "legacy", map[string]any{"replicas": 2})
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.argo.SetManagedResources("c1-legacy", deployDiff(deployState("1", "", ""), deployState("2", "", "")))
	h.compared("c1-legacy", "OutOfSync")
	h.stopped(op, "c1-legacy", "adopt stopped: Deployment/demo/legacy: spec.replicas")
}

func TestAdoptMissingObjectStops(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdopt(h, "legacy", map[string]any{"replicas": 1})
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.argo.SetManagedResources("c1-legacy", deployDiff("null", deployState("1", "", "")))
	h.compared("c1-legacy", "OutOfSync")
	h.stopped(op, "c1-legacy", "adopt stopped: Deployment/demo/legacy: missing")
}

func TestAdoptSharedResourceStops(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdopt(h, "legacy", map[string]any{"replicas": 1})
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	msg := "Deployment/legacy is part of applications argocd/c1-legacy and other-app"
	h.argo.SetConditions("c1-legacy", []argoapi.Condition{{Type: "SharedResourceWarning", Message: msg}})
	h.compared("c1-legacy", "Synced")
	h.stopped(op, "c1-legacy", "adopt stopped: "+msg)
}

func TestAdoptNotImported409(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := put(h, "a", map[string]any{"addon": "a"})
	ops := opsCount(h)
	if a := adopt(h, "a", etag(r)); a.Code != 409 || !strings.Contains(a.Body.String(), "instance is not imported") {
		t.Errorf("adopt managed: %d %s", a.Code, a.Body)
	}
	if a := adopt(h, "nope", `"1"`); a.Code != 404 {
		t.Errorf("adopt missing: %d %s", a.Code, a.Body)
	}
	// If-Match is required and checked.
	imp := adoptImport(h, "legacy", nil)
	if a := h.as("ops-token", "POST", "/v1/clusters/c1/instances/legacy:adopt", nil); a.Code != 428 {
		t.Errorf("no If-Match: %d %s", a.Code, a.Body)
	}
	if a := adopt(h, "legacy", `"999"`); a.Code != 412 {
		t.Errorf("stale If-Match: %d %s", a.Code, a.Body)
	}
	// A viewer may not adopt.
	if a := h.as("viewer-token", "POST", "/v1/clusters/c1/instances/legacy:adopt", nil, "If-Match", etag(imp)); a.Code != 403 {
		t.Errorf("viewer: %d %s", a.Code, a.Body)
	}
	if n := opsCount(h); n != ops {
		t.Errorf("operations = %d, want %d", n, ops)
	}
}

func TestAdoptMissingVersion422(t *testing.T) {
	h := newHarness(t)
	h.ready()
	ops := opsCount(h)
	if r := h.do("POST", "/v1/addons/a/versions", map[string]any{"version": "0.5.0", "status": "missing",
		"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "a", "target_revision": "0.5.0"}}); r.Code != 201 {
		t.Fatalf("seed: %d %s", r.Code, r.Body)
	}
	for _, v := range []string{"0.5.0", "9.9.9"} {
		r := importInst(h, "admin-token", "legacy-"+strings.ReplaceAll(v, ".", "-"), map[string]any{"addon": "a", "version": v, "namespace": "demo"})
		if r.Code != 201 {
			t.Fatalf("import %s: %d %s", v, r.Code, r.Body)
		}
		before := h.instance("legacy-" + strings.ReplaceAll(v, ".", "-"))
		if a := adopt(h, before.Instance, etag(r)); a.Code != 422 {
			t.Errorf("adopt version %s: %d %s", v, a.Code, a.Body)
		}
		if after := h.instance(before.Instance); after.RV != before.RV || after.Generation != before.Generation {
			t.Errorf("row changed: %+v", after)
		}
	}
	// A value the schema does not declare is free-form: an operator may not
	// adopt it, as for PUT.
	r := adoptImport(h, "legacy", map[string]any{"extra": true})
	if a := adopt(h, "legacy", etag(r)); a.Code != 422 || !strings.Contains(a.Body.String(), "outside the addon's schema") {
		t.Errorf("free-form: %d %s", a.Code, a.Body)
	}
	if n := opsCount(h); n != ops {
		t.Errorf("operations = %d, want %d", n, ops)
	}
}

func TestGatedAdoptWaits(t *testing.T) {
	h := gatedReady(t)
	r := importInst(h, "admin-token", "legacy", map[string]any{"addon": gatedAddon, "version": "1.0.0", "namespace": "demo"})
	before := h.instance("legacy")
	op := waiting(h, adopt(h, "legacy", etag(r)), "adopt")
	if reqs := h.gate.seen(); len(reqs) != 1 || reqs[0].Summary != "adopt gated 1.0.0 (instance legacy) on cluster c1" {
		t.Errorf("gate requests = %+v", reqs)
	}
	if acts := auditActions(h, "instance/c1/legacy"); len(acts) != 2 || acts[0] != "adopt-requested" {
		t.Errorf("audit = %v", acts)
	}
	h.startReconciler(config.Reconcile{})
	h.passes(3)
	if _, ok := h.argo.Apps()["c1-legacy"]; ok {
		t.Fatal("an Application exists before the approval")
	}
	if i := h.instance("legacy"); i.RV != before.RV || i.Generation != before.Generation || i.ManagementMode != "IMPORTED" {
		t.Errorf("row changed while waiting: %+v", i)
	}
	h.decide(adapter.ApprovalApproved, "")
	run := h.op(op.ID)
	i := h.instance("legacy")
	if run.State != store.OpRunning || i.Generation != before.Generation+1 || run.TargetGeneration != i.Generation {
		t.Fatalf("operation %+v, instance %+v", run, i)
	}
	a := h.appCreated("c1-legacy")
	if autoSync(a) {
		t.Error("auto-sync on before the comparison")
	}
	h.compared("c1-legacy", "Synced")
	h.waitOp(op.ID, store.OpSucceeded)
	if h.instance("legacy").ManagementMode != "MANAGED" {
		t.Error("not adopted")
	}
}

// A re-import ends an adopt that waits for approval.
func TestReimportSupersedesWaitingAdopt(t *testing.T) {
	h := gatedReady(t)
	body := map[string]any{"addon": gatedAddon, "version": "1.0.0", "namespace": "demo"}
	r := importInst(h, "admin-token", "legacy", body)
	op := waiting(h, adopt(h, "legacy", etag(r)), "adopt")
	// A re-import ends the waiting adopt.
	if r2 := importInst(h, "admin-token", "legacy", body, "If-Match", etag(r)); r2.Code != 200 {
		t.Fatalf("re-import: %d %s", r2.Code, r2.Body)
	}
	if o := h.op(op.ID); o.State != store.OpSuperseded {
		t.Errorf("waiting adopt = %+v", o)
	}
}

func TestReimportThenAdoptAgain(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdopt(h, "legacy", map[string]any{"replicas": 2})
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.argo.SetManagedResources("c1-legacy", deployDiff(deployState("1", "", ""), deployState("2", "", "")))
	h.compared("c1-legacy", "OutOfSync")
	h.stopped(op, "c1-legacy", "adopt stopped: Deployment/demo/legacy: spec.replicas")

	// Fix the values by a new import, then adopt again.
	g := h.do("GET", "/v1/clusters/c1/instances/legacy", nil)
	r := adoptImport(h, "legacy", map[string]any{"replicas": 1}, "If-Match", etag(g))
	a := adopt(h, "legacy", etag(r))
	if a.Code != 202 {
		t.Fatalf("adopt again: %d %s", a.Code, a.Body)
	}
	op2 := h.op(a.json(t)["operation"].(map[string]any)["id"].(string))
	// The Application gets the new values, still with auto-sync off, and
	// the old comparison does not count.
	eventually(t, 5*time.Second, "new values", func() bool {
		app := h.argo.Apps()["c1-legacy"]
		return app.Spec.Source.Helm != nil && app.Spec.Source.Helm.ValuesObject["replicas"] == float64(1)
	})
	h.passes(2)
	if o := h.op(op2.ID); o.State != store.OpRunning || autoSync(h.argo.Apps()["c1-legacy"]) {
		t.Fatalf("operation %+v", o)
	}
	h.argo.SetManagedResources("c1-legacy", deployDiff(deployState("1", "", ""), deployState("1", "", "")))
	h.compared("c1-legacy", "OutOfSync")
	h.waitOp(op2.ID, store.OpSucceeded)
	if !autoSync(h.argo.Apps()["c1-legacy"]) || h.instance("legacy").ManagementMode != "MANAGED" {
		t.Error("not adopted")
	}
	if d := h.argo.Deletes(); len(d) != 0 {
		t.Errorf("deletes = %v", d)
	}
}

// A re-import while an adopt runs ends it, and the reconciler stops working
// on it: auto-sync is never turned on for the old spec.
func TestReimportDuringRunningAdoptSupersedes(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdopt(h, "legacy", map[string]any{"replicas": 1})
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	h.passes(2)
	g := h.do("GET", "/v1/clusters/c1/instances/legacy", nil)
	adoptImport(h, "legacy", map[string]any{"replicas": 1}, "If-Match", etag(g))
	if o := h.op(op.ID); o.State != store.OpSuperseded {
		t.Fatalf("running adopt = %+v", o)
	}
	// ArgoCD now reports a clean comparison of the old spec.
	h.compared("c1-legacy", "Synced")
	h.passes(3)
	if autoSync(h.argo.Apps()["c1-legacy"]) || h.instance("legacy").ManagementMode != "IMPORTED" {
		t.Error("a superseded adopt turned auto-sync on")
	}
	if o := h.op(op.ID); o.State != store.OpSuperseded {
		t.Errorf("operation = %+v", o)
	}
}

// A comparison counts only for the destination the Application has now. A
// re-import that moves the namespace, with the same values, keeps the source
// the same: the old Synced comparison (for the old namespace) must not adopt
// it, not in the pass that writes the Application and not after.
func TestAdoptNamespaceChangeNeedsNewComparison(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdopt(h, "legacy", map[string]any{"replicas": 1})
	h.startReconciler(config.Reconcile{})
	h.appCreated("c1-legacy")
	// A re-import to another namespace ends the first adopt.
	g := h.do("GET", "/v1/clusters/c1/instances/legacy", nil)
	body := map[string]any{"addon": "a", "version": "1.0.0", "namespace": "other", "values": map[string]any{"replicas": 1}}
	r := importInst(h, "admin-token", "legacy", body, "If-Match", etag(g))
	if r.Code != 200 {
		t.Fatalf("re-import: %d %s", r.Code, r.Body)
	}
	if o := h.op(op.ID); o.State != store.OpSuperseded {
		t.Fatalf("first adopt = %+v", o)
	}
	// ArgoCD compared the old Application (namespace demo): Synced.
	h.passes(2)
	old := h.argo.Apps()["c1-legacy"]
	if old.Spec.Destination.Namespace != "demo" {
		t.Fatalf("destination = %+v", old.Spec.Destination)
	}
	h.compared("c1-legacy", "Synced")
	a := adopt(h, "legacy", etag(r))
	if a.Code != 202 {
		t.Fatalf("adopt: %d %s", a.Code, a.Body)
	}
	op2 := h.op(a.json(t)["operation"].(map[string]any)["id"].(string))
	eventually(t, 5*time.Second, "new destination", func() bool {
		return h.argo.Apps()["c1-legacy"].Spec.Destination.Namespace == "other"
	})
	h.passes(3)
	if o := h.op(op2.ID); o.State != store.OpRunning || autoSync(h.argo.Apps()["c1-legacy"]) || h.instance("legacy").ManagementMode != "IMPORTED" {
		t.Fatalf("adopted on a comparison of the old destination: %+v", o)
	}
	// Only a comparison of the new destination lets it go on.
	h.compared("c1-legacy", "Synced")
	h.waitOp(op2.ID, store.OpSucceeded)
}

// An IMPORTED row with no running adopt keeps its Application manual: when
// the Application has auto-sync on (an adopt whose last write took effect in
// ArgoCD but not in the database), the reconciler turns it off again. It
// deletes nothing.
func TestImportedAppAutoSyncTurnedOff(t *testing.T) {
	h := newHarness(t)
	h.ready()
	op := startAdopt(h, "legacy", map[string]any{"replicas": 1})
	h.startReconciler(config.Reconcile{})
	manual := h.appCreated("c1-legacy")
	g := h.do("GET", "/v1/clusters/c1/instances/legacy", nil)
	adoptImport(h, "legacy", map[string]any{"replicas": 1}, "If-Match", etag(g))
	if o := h.op(op.ID); o.State != store.OpSuperseded {
		t.Fatalf("adopt = %+v", o)
	}
	h.passes(2)
	on := h.argo.Apps()["c1-legacy"]
	policy := *on.Spec.SyncPolicy
	policy.Automated = &argoapi.Automated{Prune: true, SelfHeal: true}
	on.Spec.SyncPolicy = &policy
	h.argo.PutApp(on)
	eventually(t, 5*time.Second, "auto-sync off", func() bool { return !autoSync(h.argo.Apps()["c1-legacy"]) })
	got := h.argo.Apps()["c1-legacy"]
	if got.Spec.SyncPolicy == nil || len(got.Spec.SyncPolicy.SyncOptions) != len(manual.Spec.SyncPolicy.SyncOptions) ||
		got.Spec.Destination != manual.Spec.Destination || got.Spec.Source.Helm.ReleaseName != "legacy" {
		t.Errorf("application = %+v", got.Spec)
	}
	if d := h.argo.Deletes(); len(d) != 0 {
		t.Errorf("deletes = %v", d)
	}
	if h.instance("legacy").ManagementMode != "IMPORTED" {
		t.Error("mode changed")
	}
}
