package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// The harness policy gates offboard, update-endpoint and namespace-delete on
// a cluster with this label.
var gatedLabels = map[string]string{"env": "prod", "approval": "required"}

// gatedCluster is a READY cluster c1, with the normal catalog, that the
// harness policy gates. It logs in with provided-token from ref db://t1.
func gatedCluster(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.catalog()
	if err := h.creds.Put(context.Background(), "db://t1", []byte("tok-1")); err != nil {
		t.Fatal(err)
	}
	body := providedTokenBody("c1", map[string]any{"strategy": "provided-token", "config": map[string]any{"token_ref": "db://t1"}})
	body["labels"] = gatedLabels
	if r := h.do("POST", "/v1/clusters", body); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	return h
}

// waitingOp reads a waiting cluster Operation by id and checks it.
func (h *harness) waitingOp(id, kind string) store.Operation {
	h.t.Helper()
	op := h.op(id)
	if op.State != store.OpWaitingApproval || op.Kind != kind || op.Gate != testGateName || op.GateRef == "" || op.StartedAt != nil || op.Instance != "" {
		h.t.Fatalf("operation = %+v", op)
	}
	return op
}

func TestGatedOffboardKeepsReady(t *testing.T) {
	h := gatedCluster(t)
	h.startReconciler(config.Reconcile{})
	h.install("a", true)
	// An Application that no instance owns holds the offboard at its wait
	// step, so the test can see it RUNNING.
	stray := argoapi.Application{Metadata: argoapi.ObjectMeta{Name: "c1-stray", Namespace: "argocd"}, Spec: argoapi.ApplicationSpec{Project: "addons-c1"}}
	h.argo.PutApp(stray)
	before := h.cluster("c1")
	instBefore := h.instance("a")

	first := h.offboardOp(h.offboard("c1", "orphan"))
	r := h.offboard("c1", "uninstall")
	id := h.offboardOp(r)
	if id == first {
		t.Fatal("the second request returned the first Operation")
	}
	if o := h.op(first); o.State != store.OpSuperseded {
		t.Errorf("older waiting offboard = %+v", o)
	}
	op := h.waitingOp(id, "offboard")
	var prm struct {
		Request struct {
			Mode string `json:"mode"`
		} `json:"request"`
		RV *int64 `json:"rv"`
	}
	if err := json.Unmarshal(op.Params, &prm); err != nil || prm.Request.Mode != "uninstall" || prm.RV == nil || *prm.RV != before.RV {
		t.Errorf("params = %s (%v)", op.Params, err)
	}
	if reqs := h.gate.seen(); len(reqs) != 2 || reqs[1].OperationID != id || reqs[1].Summary != "offboard cluster c1 (mode uninstall)" {
		t.Errorf("gate requests = %+v", reqs)
	}

	// Nothing changes while it waits, and the reconciler does not see it.
	h.passes(2)
	if c := h.cluster("c1"); c.State != store.ClusterReady || c.RV != before.RV {
		t.Errorf("cluster while waiting = %s rv %d, want READY rv %d", c.State, c.RV, before.RV)
	}
	if i := h.instance("a"); !i.Desired || i.Generation != instBefore.Generation || i.RV != instBefore.RV {
		t.Errorf("instance while waiting = %+v", i)
	}
	if len(h.argo.Deletes()) != 0 {
		t.Errorf("deletes while waiting = %+v", h.argo.Deletes())
	}

	h.decide(adapter.ApprovalApproved, "ok")
	got := h.op(id)
	if got.State != store.OpRunning || got.StartedAt == nil {
		t.Fatalf("approved offboard = %+v", got)
	}
	if c := h.cluster("c1"); c.State != store.ClusterOffboarding {
		t.Errorf("cluster after approval = %s", c.State)
	}
	if i := h.instance("a"); i.Desired {
		t.Errorf("instance after approval = %+v", i)
	}
	eventually(t, 10*time.Second, "offboard waits on the stray Application", func() bool { return strings.Contains(h.op(id).Message, "c1-stray") })
	// The approved mode reached the reconciler: uninstall deletes with cascade.
	if dels := h.argo.Deletes(); len(dels) != 1 || dels[0].Name != "c1-a" || !dels[0].Cascade {
		t.Errorf("deletes = %+v, want c1-a with cascade", dels)
	}

	stray.Spec.Project = "default"
	h.argo.PutApp(stray)
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
	acts := h.auditActions("cluster/c1")
	if !slices.Contains(acts, "offboard-requested") || !slices.Contains(acts, "offboard-start") {
		t.Errorf("audit actions = %v", acts)
	}
	if !slices.Contains(h.auditActions("operation/"+id), "approve") {
		t.Errorf("no approve audit row for %s: %v", id, h.auditActions("operation/"+id))
	}
}

// gatedPatch sends PATCH argocd-endpoint to c1 with the cluster's ETag.
func (h *harness) gatedPatch(body map[string]any) resp {
	h.t.Helper()
	cur := h.do("GET", "/v1/clusters/c1", nil)
	return h.do("PATCH", "/v1/clusters/c1/argocd-endpoint", body, "If-Match", etag(cur))
}

func TestGatedEndpointNeedsRefs(t *testing.T) {
	h := gatedCluster(t)
	before := h.cluster("c1")
	ops := opsCount(h)
	audit := len(h.auditActions("cluster/c1"))
	for _, body := range []map[string]any{
		{"argocd_endpoint": map[string]any{"server": newServer}, "material": map[string]any{"token": "tok-secret"}},
		{"argocd_endpoint": map[string]any{"server": newServer}, "access": map[string]any{"kubeconfig": "U0VOVElORUwtS1VCRUNPTkZJRw=="}},
	} {
		r := h.gatedPatch(body)
		if r.Code != http.StatusUnprocessableEntity || r.json(t)["detail"] != "a gated endpoint change needs a login built from refs" {
			t.Errorf("patch: %d %s", r.Code, r.Body)
		}
	}
	if n := opsCount(h); n != ops {
		t.Errorf("operations = %d, want %d", n, ops)
	}
	if n := len(h.auditActions("cluster/c1")); n != audit {
		t.Errorf("audit rows = %d, want %d", n, audit)
	}
	if c := h.cluster("c1"); c.RV != before.RV {
		t.Errorf("cluster rv = %d, want %d", c.RV, before.RV)
	}
	if strings.Contains(h.tableText(t, "operations"), "tok-secret") || len(h.gate.seen()) != 0 {
		t.Error("a refused request reached the store or the gate")
	}
	// The checks that need no network still come first.
	if r := h.gatedPatch(map[string]any{"argocd_endpoint": map[string]any{"server": ""}, "material": map[string]any{"token": "x"}}); r.Code != 422 ||
		!strings.Contains(r.json(t)["detail"].(string), "server is required") {
		t.Errorf("empty server: %d %s", r.Code, r.Body)
	}
}

// requestEndpoint sends a gated endpoint change to newServer and checks the
// 202. It returns the waiting Operation.
func (h *harness) requestEndpoint() store.Operation {
	h.t.Helper()
	before := h.do("GET", "/v1/clusters/c1", nil)
	r := h.do("PATCH", "/v1/clusters/c1/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{"server": newServer}}, "If-Match", etag(before))
	if r.Code != http.StatusAccepted {
		h.t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	if etag(r) != etag(before) {
		h.t.Errorf("etag %q, want the unchanged %q", etag(r), etag(before))
	}
	if c := r.json(h.t)["cluster"].(map[string]any)["argocd_endpoint"].(map[string]any); c["server"] != argoServer {
		h.t.Errorf("cluster in 202 = %v", c)
	}
	op := h.waitingOp(opOf(h.t, r)["id"].(string), "update-endpoint")
	var prm struct {
		Request struct {
			From, To adapter.Endpoint
		} `json:"request"`
	}
	if err := json.Unmarshal(op.Params, &prm); err != nil || prm.Request.From.Server != argoServer || prm.Request.To.Server != newServer {
		h.t.Errorf("params = %s (%v)", op.Params, err)
	}
	return op
}

func TestGatedEndpointRunsAfterApproval(t *testing.T) {
	h := gatedCluster(t)
	h.startReconciler(config.Reconcile{})
	before := h.cluster("c1")
	op := h.requestEndpoint()

	h.passes(2)
	if c := h.cluster("c1"); c.RV != before.RV || c.Endpoint.Server != argoServer {
		t.Errorf("cluster while waiting = %+v", c)
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Server != argoServer {
		t.Errorf("argocd while waiting = %+v", got)
	}

	h.decide(adapter.ApprovalApproved, "")
	done := h.waitOp(op.ID, store.OpSucceeded)
	if done.Message != "endpoint changed" {
		t.Errorf("operation = %+v", done)
	}
	got := h.argo.ClustersNamed("c1")
	if len(got) != 1 || got[0].Server != newServer || got[0].Config.BearerToken != "tok-1" {
		t.Errorf("argocd = %+v", got)
	}
	if c := h.cluster("c1"); c.Endpoint.Server != newServer || c.State != store.ClusterReady {
		t.Errorf("cluster = %+v", c)
	}
	acts := h.auditActions("cluster/c1")
	if !slices.Contains(acts, "update-endpoint-requested") || !slices.Contains(acts, "update-endpoint-applied") {
		t.Errorf("audit actions = %v", acts)
	}
}

func TestGatedEndpointLockBusyRetries(t *testing.T) {
	h := gatedCluster(t)
	h.startReconciler(config.Reconcile{})
	op := h.requestEndpoint()
	unlock, err := h.store.LockCluster(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	h.decide(adapter.ApprovalApproved, "")
	h.passes(3)
	if got := h.op(op.ID); got.State != store.OpRunning {
		t.Errorf("operation while the lock is held = %+v", got)
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Server != argoServer {
		t.Errorf("argocd while the lock is held = %+v", got)
	}
	unlock()
	h.waitOp(op.ID, store.OpSucceeded)
	if c := h.cluster("c1"); c.Endpoint.Server != newServer {
		t.Errorf("cluster = %+v", c)
	}
}

func TestGatedNamespaceDelete(t *testing.T) {
	h := gatedCluster(t)
	h.nsAddon()
	put := putNS(h, "team-a", map[string]any{})
	if put.Code != 201 {
		t.Fatalf("put: %d %s", put.Code, put.Body)
	}
	del := func() resp {
		cur := h.do("GET", "/v1/clusters/c1/namespaces/team-a", nil)
		return h.as("ops-token", "DELETE", "/v1/clusters/c1/namespaces/team-a", nil, "If-Match", etag(cur))
	}
	first := del()
	r := del()
	if r.Code != http.StatusAccepted || first.Code != http.StatusAccepted {
		t.Fatalf("delete: %d %s / %d %s", first.Code, first.Body, r.Code, r.Body)
	}
	if o := h.op(opOf(t, first)["id"].(string)); o.State != store.OpSuperseded {
		t.Errorf("older waiting delete = %+v", o)
	}
	op := h.waitingOp(opOf(t, r)["id"].(string), "namespace-delete")
	var prm struct {
		Request struct {
			Namespace string `json:"namespace"`
		} `json:"request"`
		RV *int64 `json:"rv"`
	}
	if err := json.Unmarshal(op.Params, &prm); err != nil || prm.Request.Namespace != "team-a" || prm.RV == nil || *prm.RV != etagRV(t, put) {
		t.Errorf("params = %s (%v)", op.Params, err)
	}
	g := h.do("GET", "/v1/clusters/c1/namespaces/team-a", nil)
	if g.json(t)["desired"] != true || etag(g) != etag(put) {
		t.Errorf("namespace while waiting: %s etag %s", g.Body, etag(g))
	}

	h.decide(adapter.ApprovalApproved, "")
	done := h.op(op.ID)
	if done.State != store.OpSucceeded || done.Message != "namespace removed from management" {
		t.Errorf("operation = %+v", done)
	}
	if g := h.do("GET", "/v1/clusters/c1/namespaces/team-a", nil); g.json(t)["desired"] != false {
		t.Errorf("namespace after approval: %s", g.Body)
	}
	if acts := h.auditActions("namespace/c1/team-a"); !slices.Contains(acts, "namespace-delete-requested") || !slices.Contains(acts, "delete") {
		t.Errorf("audit actions = %v", acts)
	}
}

// etagRV reads the resource version from a response's ETag.
func etagRV(t *testing.T, r resp) int64 {
	t.Helper()
	s, err := strconv.Unquote(etag(r))
	if err != nil {
		t.Fatalf("etag %q: %v", etag(r), err)
	}
	rv, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatalf("etag %q: %v", etag(r), err)
	}
	return rv
}

func TestCancelGatedOffboard(t *testing.T) {
	h := gatedCluster(t)
	before := h.cluster("c1")
	id := h.offboardOp(h.offboard("c1", ""))
	h.waitingOp(id, "offboard")
	op, err := h.approval.Cancel(context.Background(), adapter.Principal{Subject: "token:admin", Groups: []string{"admins"}}, id)
	if err != nil || op.State != store.OpCancelled {
		t.Fatalf("cancel = %+v, %v", op, err)
	}
	// A later approval changes nothing.
	h.decide(adapter.ApprovalApproved, "")
	if o := h.op(id); o.State != store.OpCancelled {
		t.Errorf("operation = %+v", o)
	}
	if c := h.cluster("c1"); c.State != store.ClusterReady || c.RV != before.RV {
		t.Errorf("cluster = %s rv %d, want READY rv %d", c.State, c.RV, before.RV)
	}
}

func TestApprovedEndpointAfterClusterChangedFails(t *testing.T) {
	h := gatedCluster(t)
	op := h.requestEndpoint()
	// The auth change is not gated, and it moves the cluster rv.
	if r := h.put("/v1/clusters/c1/argocd-auth", map[string]any{}, h.do("GET", "/v1/clusters/c1", nil)); r.Code != 200 {
		t.Fatalf("set auth: %d %s", r.Code, r.Body)
	}
	h.decide(adapter.ApprovalApproved, "")
	got := h.op(op.ID)
	if got.State != store.OpFailed || got.Message != "the cluster changed while this Operation waited" {
		t.Errorf("operation = %+v", got)
	}
	if recs := h.argo.ClustersNamed("c1"); len(recs) != 1 || recs[0].Server != argoServer {
		t.Errorf("argocd = %+v", recs)
	}
}

func TestApprovedOffboardWaitsForClusterLock(t *testing.T) {
	h := gatedCluster(t)
	id := h.offboardOp(h.offboard("c1", ""))
	unlock, err := h.store.LockCluster(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	h.decide(adapter.ApprovalApproved, "")
	if o := h.op(id); o.State != store.OpWaitingApproval {
		t.Errorf("operation while the lock is held = %+v", o)
	}
	if c := h.cluster("c1"); c.State != store.ClusterReady {
		t.Errorf("cluster while the lock is held = %s", c.State)
	}
	unlock()
	h.decide(adapter.ApprovalApproved, "")
	if o := h.op(id); o.State != store.OpRunning {
		t.Errorf("operation = %+v", o)
	}
	if c := h.cluster("c1"); c.State != store.ClusterOffboarding {
		t.Errorf("cluster = %s", c.State)
	}
}
