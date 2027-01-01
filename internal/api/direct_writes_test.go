package api_test

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// No write waits for anybody: each one answers in one way, and its Operation runs.
func TestWritesStartAtOnce(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := put(h, "a", map[string]any{"addon": "a"})
	if r.Code != 201 {
		t.Fatalf("install: %d %s", r.Code, r.Body)
	}
	op := r.json(t)["operation"].(map[string]any)
	if op["state"] != "RUNNING" || op["started_at"] == nil {
		t.Errorf("install op = %v", op)
	}
	for _, gone := range []string{"approval_ref", "gate", "gate_ref"} {
		if _, ok := op[gone]; ok {
			t.Errorf("the Operation still has %s", gone)
		}
	}
	r = put(h, "a", map[string]any{"addon": "a"}, "If-Match", etag(r))
	if r.Code != 200 || r.json(t)["operation"] != nil {
		t.Fatalf("same spec: %d %s", r.Code, r.Body)
	}
	r = put(h, "a", map[string]any{"addon": "a", "values": map[string]any{"replicas": 3}}, "If-Match", etag(r))
	if r.Code != 200 || r.json(t)["operation"].(map[string]any)["state"] != "RUNNING" {
		t.Fatalf("update: %d %s", r.Code, r.Body)
	}
	if got := h.op(op["id"].(string)); got.State != store.OpSuperseded {
		t.Errorf("the install after the update = %s", got.State)
	}
	d := h.do("DELETE", "/v1/clusters/c1/instances/a", nil, "If-Match", etag(r))
	if d.Code != 202 || d.json(t)["kind"] != "uninstall" || d.json(t)["state"] != "RUNNING" {
		t.Fatalf("delete: %d %s", d.Code, d.Body)
	}
	if inst := h.instance("a"); inst.Desired || inst.Generation != 3 {
		t.Errorf("row = %+v", inst)
	}
}

// The calls and the field of approval are gone, and a client that still sends
// them hears so.
func TestApprovalIsGone(t *testing.T) {
	h := newHarness(t)
	h.ready()
	if r := put(h, "a", map[string]any{"addon": "a", "approval_ref": "CHG-1"}); r.Code != 400 && r.Code != 422 || !strings.Contains(r.Body.String(), "approval_ref") {
		t.Errorf("approval_ref: %d %s", r.Code, r.Body)
	}
	id := put(h, "a", map[string]any{"addon": "a"}).json(t)["operation"].(map[string]any)["id"].(string)
	for _, call := range []string{":cancel", ":approval-callback"} {
		req := httptest.NewRequest("POST", "/v1/operations/"+id+call, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer admin-token")
		rec := httptest.NewRecorder()
		h.h.ServeHTTP(rec, req)
		if rec.Code != 404 && rec.Code != 405 {
			t.Errorf("POST %s = %d, want 404", call, rec.Code)
		}
	}
	if got := h.op(id); got.State != store.OpRunning {
		t.Errorf("the Operation = %s", got.State)
	}
}

func TestMalformedOperationID404(t *testing.T) {
	h := newHarness(t)
	if err := h.store.DropSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"x", "not-a-uuid", "00000000-0000-4000-8000-00000000000z", strings.Repeat("a", 64)} {
		if r := h.do("GET", "/v1/operations/"+id, nil); r.Code != 404 {
			t.Errorf("get %q: %d %s", id, r.Code, r.Body)
		}
	}
}

// An offboard ends the endpoint change that a stopped server left.
func TestOffboardEndsEndpointChange(t *testing.T) {
	h := tokenCluster(t)
	move := h.directMove()
	if id := h.offboardOp(h.offboard("c1", "")); h.op(id).State != store.OpRunning {
		t.Fatalf("offboard = %+v", h.op(id))
	}
	h.wantFailed(move, offboardedMsg)
}

// An endpoint change that a stopped server left never goes to ArgoCD. It ends after
// a long outage too, at the first pass that has the cluster lock.
func TestCutMoveEndsAfterLongOutage(t *testing.T) {
	h := tokenCluster(t)
	id := h.directMove()
	h.exec(`UPDATE operations SET started_at = now() - interval '1 hour' WHERE id = '` + id + `'`)
	n := h.upserts()
	h.startReconciler(config.Reconcile{})
	h.waitOp(id, store.OpFailed)
	h.wantFailed(id, cutMoveMsg)
	if h.upserts() != n || h.cluster("c1").Endpoint.Server != argoServer {
		t.Error("the cut change was sent to ArgoCD")
	}
}

func TestCutMoveTimesOutWhileLockBusy(t *testing.T) {
	h := tokenCluster(t)
	id := h.directMove()
	unlock, err := h.store.LockCluster(t.Context(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	h.startReconciler(config.Reconcile{OperationTimeout: 300 * time.Millisecond})
	got := h.waitOp(id, store.OpFailed)
	if !strings.Contains(got.Message, "timed out") || !strings.Contains(got.Message, "another operation held the cluster") {
		t.Errorf("message = %q", got.Message)
	}
}
