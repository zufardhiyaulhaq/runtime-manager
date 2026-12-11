package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// seedGated adds addon "gated" (1.0.0 default, 2.0.0 available). The harness
// policy gates every write of it. selector is its install_selector.
func (h *harness) seedGated(selector string) {
	h.t.Helper()
	art := func(v string) map[string]any {
		return map[string]any{"repo_url": "https://charts.example.com", "chart": "gated", "target_revision": v}
	}
	addon := map[string]any{"name": gatedAddon, "target_namespace": "gated-ns"}
	if selector != "" {
		addon["install_selector"] = selector
	}
	for _, req := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/addons", addon},
		{"/v1/addons/gated/versions", map[string]any{"version": "1.0.0", "artifact": art("1.0.0"), "status": "default"}},
		{"/v1/addons/gated/versions", map[string]any{"version": "2.0.0", "artifact": art("2.0.0"), "status": "available"}},
	} {
		if r := h.do("POST", req.path, req.body); r.Code != 201 {
			h.t.Fatalf("seed %s: %d %s", req.path, r.Code, r.Body)
		}
	}
}

// gatedReady is a READY cluster c1 with the normal catalog plus addon gated.
func gatedReady(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.ready()
	h.seedGated("")
	return h
}

// waiting checks a 202 gated answer and returns the waiting Operation.
func waiting(h *harness, r resp, kind string) store.Operation {
	h.t.Helper()
	if r.Code != http.StatusAccepted {
		h.t.Fatalf("gated write: %d %s", r.Code, r.Body)
	}
	op := r.json(h.t)["operation"].(map[string]any)
	got := h.op(op["id"].(string))
	if got.State != store.OpWaitingApproval || got.Kind != kind || got.Gate != testGateName || got.GateRef == "" || got.StartedAt != nil {
		h.t.Fatalf("operation = %+v", got)
	}
	return got
}

// passes waits for n more reconciler passes over cluster c1.
func (h *harness) passes(n int) {
	h.t.Helper()
	path := "GET /api/v1/projects/" + onboard.ProjectName("c1")
	start := h.argo.Calls(path)
	eventually(h.t, 10*time.Second, "reconciler passes", func() bool { return h.argo.Calls(path) >= start+n })
}

// healthy marks an Application synced and healthy at its current source.
func (h *harness) healthy(app string) {
	h.t.Helper()
	eventually(h.t, 5*time.Second, "application "+app, func() bool { _, ok := h.argo.Apps()[app]; return ok })
	a := h.argo.Apps()[app]
	h.argo.SetStatus(app, argoapi.ApplicationStatus{
		Sync:   argoapi.SyncStatus{Status: "Synced", ComparedTo: argoapi.ComparedTo{Source: a.Spec.Source}},
		Health: argoapi.HealthStatus{Status: "Healthy"},
	})
}

func (h *harness) auditActions(object string) []string {
	h.t.Helper()
	var out []string
	for _, it := range h.do("GET", "/v1/audit?object="+object, nil).json(h.t)["items"].([]any) {
		out = append(out, it.(map[string]any)["action"].(string))
	}
	return out
}

// installGated installs gated 1.0.0 as instance g through the gate and waits
// until it is SUCCEEDED. The reconciler must run.
func (h *harness) installGated() {
	h.t.Helper()
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon}), "install")
	h.decide(adapter.ApprovalApproved, "")
	h.healthy("c1-g")
	h.waitOp(op.ID, store.OpSucceeded)
	h.gate.mu.Lock()
	h.gate.decision = adapter.ApprovalDecision{}
	h.gate.mu.Unlock()
}

func TestGatedInstallWaits(t *testing.T) {
	h := gatedReady(t)
	// A bad request is refused at once, with no Operation.
	if r := put(h, "g", map[string]any{"addon": gatedAddon, "version": "9.9.9"}); r.Code != 422 {
		t.Fatalf("bad version: %d %s", r.Code, r.Body)
	}
	if n := opsCount(h); n != 0 {
		t.Fatalf("operations after a refused write = %d", n)
	}
	r := put(h, "g", map[string]any{"addon": gatedAddon, "approval_ref": "CHG-1"})
	op := waiting(h, r, "install")
	if _, ok := r.json(t)["instance"]; ok {
		t.Errorf("a new install has no instance yet: %s", r.Body)
	}
	if op.ApprovalRef != "CHG-1" || op.Actor != "token:ops" || op.GateRef != "ref-1" {
		t.Errorf("operation = %+v", op)
	}
	var prm struct {
		RV      *int64 `json:"rv"`
		Request struct {
			Addon, Version, Namespace string
		} `json:"request"`
	}
	if err := json.Unmarshal(op.Params, &prm); err != nil || prm.RV == nil || *prm.RV != 0 ||
		prm.Request.Addon != gatedAddon || prm.Request.Version != "1.0.0" || prm.Request.Namespace != "gated-ns" {
		t.Errorf("params = %s (%v)", op.Params, err)
	}
	reqs := h.gate.seen()
	if len(reqs) != 1 || reqs[0].OperationID != op.ID || reqs[0].Summary != "install gated 1.0.0 (instance g) on cluster c1" || reqs[0].ApprovalRef != "CHG-1" {
		t.Errorf("gate requests = %+v", reqs)
	}
	if g := h.do("GET", "/v1/clusters/c1/instances/g", nil); g.Code != 404 {
		t.Errorf("GET instance: %d %s", g.Code, g.Body)
	}
	if got := h.auditActions("instance/c1/g"); !reflect.DeepEqual(got, []string{"install-requested"}) {
		t.Errorf("audit = %v", got)
	}
	h.startReconciler(config.Reconcile{})
	h.passes(3)
	if _, ok := h.argo.Apps()["c1-g"]; ok {
		t.Error("an Application exists for a waiting install")
	}
	if got := h.op(op.ID); got.State != store.OpWaitingApproval {
		t.Errorf("state after passes = %s", got.State)
	}
}

func TestGatedUpdateKeepsRow(t *testing.T) {
	h := gatedReady(t)
	h.startReconciler(config.Reconcile{})
	h.installGated()
	before := h.instance("g")
	app := h.argo.Apps()["c1-g"]
	r := put(h, "g", map[string]any{"addon": gatedAddon, "version": "2.0.0"}, "If-Match", `"`+itoa(before.RV)+`"`)
	op := waiting(h, r, "update")
	if inst := r.json(t)["instance"].(map[string]any); inst["version"] != "1.0.0" || inst["generation"] != float64(1) {
		t.Errorf("body instance = %v", inst)
	}
	if etag(r) != `"`+itoa(before.RV)+`"` {
		t.Errorf("ETag = %s, want the current row's", etag(r))
	}
	h.passes(3)
	after := h.instance("g")
	if after.RV != before.RV || after.Generation != before.Generation || after.Version != "1.0.0" || !after.Desired {
		t.Errorf("row changed while waiting: before %+v after %+v", before, after)
	}
	if got := h.argo.Apps()["c1-g"]; !reflect.DeepEqual(got.Spec, app.Spec) {
		t.Errorf("Application changed while waiting:\n%+v\n%+v", app.Spec, got.Spec)
	}
	if got := h.op(op.ID); got.State != store.OpWaitingApproval {
		t.Errorf("state = %s", got.State)
	}
}

func TestApproveInstallRuns(t *testing.T) {
	h := gatedReady(t)
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon}), "install")
	h.decide(adapter.ApprovalApproved, "ok")
	got := h.op(op.ID)
	if got.State != store.OpRunning || got.TargetGeneration != 1 || got.StartedAt == nil {
		t.Fatalf("approved op = %+v", got)
	}
	inst := h.instance("g")
	if inst.Generation != 1 || inst.Version != "1.0.0" || inst.Namespace != "gated-ns" || !inst.Desired {
		t.Errorf("row = %+v", inst)
	}
	if got := h.auditActions("instance/c1/g"); !reflect.DeepEqual(got, []string{"install", "install-requested"}) {
		t.Errorf("instance audit = %v", got)
	}
	if got := h.auditActions("operation/" + op.ID); !reflect.DeepEqual(got, []string{"approve"}) {
		t.Errorf("operation audit = %v", got)
	}
	h.startReconciler(config.Reconcile{})
	h.healthy("c1-g")
	h.waitOp(op.ID, store.OpSucceeded)
}

func TestApprovedButVersionBlockedFails(t *testing.T) {
	h := gatedReady(t)
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon, "version": "2.0.0"}), "install")
	v := h.do("GET", "/v1/addons/gated/versions/2.0.0", nil)
	if r := h.do("PATCH", "/v1/addons/gated/versions/2.0.0", map[string]any{"status": "blocked"}, "If-Match", etag(v)); r.Code != 200 {
		t.Fatalf("block: %d %s", r.Code, r.Body)
	}
	h.decide(adapter.ApprovalApproved, "")
	got := h.op(op.ID)
	if got.State != store.OpFailed || !strings.Contains(got.Message, "blocked") {
		t.Errorf("op = %s %q", got.State, got.Message)
	}
	if g := h.do("GET", "/v1/clusters/c1/instances/g", nil); g.Code != 404 {
		t.Errorf("GET instance: %d %s", g.Code, g.Body)
	}
}

func TestApproveAfterRowChangedFails(t *testing.T) {
	h := gatedReady(t)
	h.startReconciler(config.Reconcile{})
	h.installGated()
	cur := h.instance("g")
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon, "version": "2.0.0"}, "If-Match", `"`+itoa(cur.RV)+`"`), "update")
	// A change that does not go through Put (so it supersedes nothing).
	if _, err := h.store.Pool().Exec(context.Background(), `UPDATE instances SET rv = rv + 1 WHERE cluster = 'c1' AND instance = 'g'`); err != nil {
		t.Fatal(err)
	}
	h.decide(adapter.ApprovalApproved, "")
	got := h.op(op.ID)
	if got.State != store.OpFailed || got.Message != "the instance changed while this Operation waited" {
		t.Errorf("op = %s %q", got.State, got.Message)
	}
	if after := h.instance("g"); after.Version != "1.0.0" || after.Generation != cur.Generation {
		t.Errorf("row = %+v", after)
	}
}

func TestGatedUninstall(t *testing.T) {
	h := gatedReady(t)
	h.startReconciler(config.Reconcile{})
	h.installGated()
	before := h.instance("g")
	r := h.as("ops-token", "DELETE", "/v1/clusters/c1/instances/g", nil, "If-Match", `"`+itoa(before.RV)+`"`)
	op := waiting(h, r, "uninstall")
	if inst := r.json(t)["instance"].(map[string]any); inst["desired"] != true || inst["generation"] != float64(1) {
		t.Errorf("body instance = %v", inst)
	}
	if reqs := h.gate.seen(); reqs[len(reqs)-1].Summary != "uninstall gated (instance g) on cluster c1" {
		t.Errorf("summary = %q", reqs[len(reqs)-1].Summary)
	}
	h.passes(3)
	if after := h.instance("g"); after.RV != before.RV || !after.Desired || after.Generation != before.Generation {
		t.Errorf("row changed while waiting: %+v", after)
	}
	if _, ok := h.argo.Apps()["c1-g"]; !ok || len(h.argo.Deletes()) != 0 {
		t.Errorf("Application touched while waiting: deletes %v", h.argo.Deletes())
	}
	h.decide(adapter.ApprovalApproved, "")
	if got := h.op(op.ID); got.State != store.OpRunning && got.State != store.OpSucceeded {
		t.Fatalf("approved op = %+v", got)
	}
	after := h.instance("g")
	if after.Desired || after.Generation != 2 {
		t.Errorf("row after approval = %+v", after)
	}
	if got := h.op(op.ID); got.TargetGeneration != 2 {
		t.Errorf("target_generation = %d", got.TargetGeneration)
	}
	h.waitOp(op.ID, store.OpSucceeded)
	if _, ok := h.argo.Apps()["c1-g"]; ok {
		t.Error("the Application is still there after the uninstall")
	}
}

func TestNewerPutSupersedesWaiting(t *testing.T) {
	h := gatedReady(t)
	first := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon}), "install")
	second := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon, "version": "2.0.0"}), "install")
	if got := h.op(first.ID); got.State != store.OpSuperseded {
		t.Errorf("first = %s", got.State)
	}
	h.decide(adapter.ApprovalApproved, "")
	if got := h.op(second.ID); got.State != store.OpRunning {
		t.Errorf("second = %s %q", got.State, got.Message)
	}
	if got := h.op(first.ID); got.State != store.OpSuperseded {
		t.Errorf("first after approval = %s", got.State)
	}
	if inst := h.instance("g"); inst.Version != "2.0.0" {
		t.Errorf("version = %s", inst.Version)
	}
}

func TestAutoInstallNotGated(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.catalog()
	h.seedGated("env=prod")
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	ai := r.json(t)["auto_installs"].([]any)
	if len(ai) != 1 || ai[0].(map[string]any)["addon"] != gatedAddon || ai[0].(map[string]any)["operation_id"] == nil {
		t.Fatalf("auto_installs = %v", ai)
	}
	op := h.op(ai[0].(map[string]any)["operation_id"].(string))
	if op.State != store.OpRunning || op.Gate != "" {
		t.Errorf("auto install op = %+v", op)
	}
	if inst := h.instance(gatedAddon); inst.Generation != 1 {
		t.Errorf("row = %+v", inst)
	}
	if n := len(h.gate.seen()); n != 0 {
		t.Errorf("gate requests = %d", n)
	}
}

func TestUngatedUnchanged(t *testing.T) {
	h := gatedReady(t)
	r := put(h, "a", map[string]any{"addon": "a"})
	if r.Code != 201 {
		t.Fatalf("install: %d %s", r.Code, r.Body)
	}
	op := r.json(t)["operation"].(map[string]any)
	if op["state"] != "RUNNING" || op["gate"] != "" {
		t.Errorf("install op = %v", op)
	}
	r = put(h, "a", map[string]any{"addon": "a"}, "If-Match", etag(r))
	if r.Code != 200 || r.json(t)["operation"] != nil {
		t.Fatalf("same spec: %d %s", r.Code, r.Body)
	}
	r = put(h, "a", map[string]any{"addon": "a", "values": map[string]any{"replicas": 3}}, "If-Match", etag(r))
	if r.Code != 200 || r.json(t)["operation"].(map[string]any)["state"] != "RUNNING" {
		t.Fatalf("update: %d %s", r.Code, r.Body)
	}
	d := h.as("ops-token", "DELETE", "/v1/clusters/c1/instances/a", nil, "If-Match", etag(r))
	if d.Code != 202 || d.json(t)["kind"] != "uninstall" || d.json(t)["state"] != "RUNNING" {
		t.Fatalf("delete: %d %s", d.Code, d.Body)
	}
	if n := len(h.gate.seen()); n != 0 {
		t.Errorf("gate requests = %d", n)
	}
	if inst := h.instance("a"); inst.Desired || inst.Generation != 3 {
		t.Errorf("row = %+v", inst)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// freeGatedReady is a READY cluster c1 with addon gated whose only version
// 1.0.0 declares "replicas" and "extra". flag is allow_freeform_values.
func freeGatedReady(t *testing.T, flag bool) *harness {
	t.Helper()
	h := newHarness(t)
	h.ready()
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"replicas": map[string]any{"type": "integer"},
		"extra":    map[string]any{"type": "integer"},
	}}
	if r := h.do("POST", "/v1/addons", map[string]any{"name": gatedAddon, "target_namespace": "gated-ns", "allow_freeform_values": flag}); r.Code != 201 {
		t.Fatalf("seed addon: %d %s", r.Code, r.Body)
	}
	if r := h.do("POST", "/v1/addons/gated/versions", map[string]any{"version": "1.0.0", "status": "default", "values_schema": schema,
		"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "gated", "target_revision": "1.0.0"}}); r.Code != 201 {
		t.Fatalf("seed version: %d %s", r.Code, r.Body)
	}
	return h
}

func (h *harness) patchGated(path string, body map[string]any) {
	h.t.Helper()
	cur := h.do("GET", path, nil)
	if r := h.do("PATCH", path, body, "If-Match", etag(cur)); r.Code != 200 {
		h.t.Fatalf("patch %s: %d %s", path, r.Code, r.Body)
	}
}

const freeformMsg = "values other are outside the addon's schema; free-form values need the addon flag or an admin"

func TestApproveFreeformAfterFlagRevokedFails(t *testing.T) {
	h := freeGatedReady(t, true)
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon, "values": map[string]any{"other": 1}}), "install")
	h.patchGated("/v1/addons/gated", map[string]any{"allow_freeform_values": false})
	h.decide(adapter.ApprovalApproved, "")
	if got := h.op(op.ID); got.State != store.OpFailed || got.Message != freeformMsg {
		t.Errorf("op = %s %q", got.State, got.Message)
	}
	if g := h.do("GET", "/v1/clusters/c1/instances/g", nil); g.Code != 404 {
		t.Errorf("GET instance: %d %s", g.Code, g.Body)
	}
}

func TestApproveAfterSchemaNarrowedFails(t *testing.T) {
	h := freeGatedReady(t, false)
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon, "values": map[string]any{"extra": 1}}), "install")
	h.patchGated("/v1/addons/gated/versions/1.0.0", map[string]any{"values_schema": map[string]any{"type": "object",
		"properties": map[string]any{"replicas": map[string]any{"type": "integer"}}}})
	h.decide(adapter.ApprovalApproved, "")
	want := "values extra are outside the addon's schema; free-form values need the addon flag or an admin"
	if got := h.op(op.ID); got.State != store.OpFailed || got.Message != want {
		t.Errorf("op = %s %q", got.State, got.Message)
	}
	if g := h.do("GET", "/v1/clusters/c1/instances/g", nil); g.Code != 404 {
		t.Errorf("GET instance: %d %s", g.Code, g.Body)
	}
}

func TestApproveAdminFreeformAfterFlagRevoked(t *testing.T) {
	h := freeGatedReady(t, true)
	op := waiting(h, h.do("PUT", "/v1/clusters/c1/instances/g", map[string]any{"addon": gatedAddon, "values": map[string]any{"other": 1}}), "install")
	// The admin may write free-form values without the addon flag; the
	// request stored that role.
	h.patchGated("/v1/addons/gated", map[string]any{"allow_freeform_values": false})
	h.decide(adapter.ApprovalApproved, "")
	if got := h.op(op.ID); got.State != store.OpRunning {
		t.Fatalf("op = %s %q", got.State, got.Message)
	}
	if inst := h.instance("g"); !inst.Freeform || inst.Values["other"] != float64(1) {
		t.Errorf("row = %+v", inst)
	}
}

// runningThenGated installs gated g through the gate with no reconciler, so
// its install Operation stays RUNNING, then sends a gated update.
func runningThenGated(t *testing.T) (h *harness, running, waitingOp store.Operation) {
	t.Helper()
	h = gatedReady(t)
	running = waiting(h, put(h, "g", map[string]any{"addon": gatedAddon}), "install")
	h.decide(adapter.ApprovalApproved, "")
	if got := h.op(running.ID); got.State != store.OpRunning {
		t.Fatalf("install op = %s %q", got.State, got.Message)
	}
	h.gate.mu.Lock()
	h.gate.decision = adapter.ApprovalDecision{}
	h.gate.mu.Unlock()
	cur := h.instance("g")
	waitingOp = waiting(h, put(h, "g", map[string]any{"addon": gatedAddon, "version": "2.0.0"}, "If-Match", `"`+itoa(cur.RV)+`"`), "update")
	if got := h.op(running.ID); got.State != store.OpRunning {
		t.Fatalf("a request that waits ended the running op: %s %q", got.State, got.Message)
	}
	return h, running, waitingOp
}

func TestGatedRequestKeepsRunningOpWhenRejected(t *testing.T) {
	h, running, w := runningThenGated(t)
	h.decide(adapter.ApprovalRejected, "no")
	if got := h.op(w.ID); got.State != store.OpFailed {
		t.Errorf("waiting op = %s", got.State)
	}
	if got := h.op(running.ID); got.State != store.OpRunning {
		t.Errorf("running op after reject = %s %q", got.State, got.Message)
	}
}

func TestGatedRequestSupersedesRunningOpWhenApproved(t *testing.T) {
	h, running, w := runningThenGated(t)
	h.decide(adapter.ApprovalApproved, "")
	if got := h.op(running.ID); got.State != store.OpSuperseded {
		t.Errorf("old op after approve = %s", got.State)
	}
	if got := h.op(w.ID); got.State != store.OpRunning || got.TargetGeneration != 2 {
		t.Errorf("new op = %+v", got)
	}
}

// TestSameSpecPutSupersedesWaiting: a PUT of the current spec while another
// change waits ends that change SUPERSEDED, so a later approval of it cannot
// apply it. The answer is the same 200 as before and the row stays.
func TestSameSpecPutSupersedesWaiting(t *testing.T) {
	h := gatedReady(t)
	h.startReconciler(config.Reconcile{})
	h.installGated()
	cur := h.instance("g")
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon, "version": "2.0.0"}, "If-Match", `"`+itoa(cur.RV)+`"`), "update")
	r := put(h, "g", map[string]any{"addon": gatedAddon, "version": "1.0.0"}, "If-Match", `"`+itoa(cur.RV)+`"`)
	if r.Code != 200 {
		t.Fatalf("same-spec put: %d %s", r.Code, r.Body)
	}
	if got := h.op(op.ID); got.State != store.OpSuperseded {
		t.Fatalf("waiting op after a same-spec put = %s %q, want SUPERSEDED", got.State, got.Message)
	}
	if got := h.auditActions("instance/c1/g"); len(got) == 0 || got[0] != "supersede" {
		t.Errorf("instance audit = %v, want a supersede row first", got)
	}
	if cb := h.callback(op.ID, decisionBody(op.GateRef, "approved"), true, time.Now()); cb.Code != 409 {
		t.Errorf("approve the superseded op: %d %s", cb.Code, cb.Body)
	}
	if after := h.instance("g"); after.Version != "1.0.0" || after.RV != cur.RV || after.Generation != cur.Generation {
		t.Errorf("row = %+v, want unchanged", after)
	}
	// With nothing waiting, a same-spec put still answers 200 and writes nothing.
	n := len(h.auditActions("instance/c1/g"))
	if r := put(h, "g", map[string]any{"addon": gatedAddon, "version": "1.0.0"}, "If-Match", `"`+itoa(cur.RV)+`"`); r.Code != 200 {
		t.Fatalf("second same-spec put: %d %s", r.Code, r.Body)
	}
	if got := len(h.auditActions("instance/c1/g")); got != n {
		t.Errorf("audit rows %d -> %d for a same-spec put with nothing waiting", n, got)
	}
}
