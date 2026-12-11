package api_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	httpgate "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/http"
)

const unknownOpID = "00000000-0000-4000-8000-000000000000"

// callback posts body to the approval callback of id with no Authorization
// header. sign adds valid signature headers made at t.
func (h *harness) callback(id, body string, sign bool, t time.Time) resp {
	h.t.Helper()
	var hdr []string
	if sign {
		ts, sig := httpgate.Sign(testGateSecret, t, []byte(body))
		hdr = []string{httpgate.TimestampHeader, ts, httpgate.SignatureHeader, sig}
	}
	return h.as("", "POST", "/v1/operations/"+id+":approval-callback", body, hdr...)
}

func decisionBody(ref, state string) string {
	return `{"ref":"` + ref + `","state":"` + state + `"}`
}

func TestCancelEndpoint(t *testing.T) {
	h := gatedReady(t)
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon}), "install")
	path := "/v1/operations/" + op.ID + ":cancel"

	if r := h.as("", "POST", path, nil); r.Code != 401 {
		t.Fatalf("cancel with no login: %d %s", r.Code, r.Body)
	}
	if r := h.as("viewer-token", "POST", path, nil); r.Code != 403 {
		t.Fatalf("viewer cancel: %d %s", r.Code, r.Body)
	}
	if got := h.op(op.ID); got.State != store.OpWaitingApproval {
		t.Fatalf("state after viewer cancel = %s", got.State)
	}
	r := h.as("ops-token", "POST", path, nil)
	if r.Code != 200 {
		t.Fatalf("operator cancel: %d %s", r.Code, r.Body)
	}
	if b := r.json(t); b["id"] != op.ID || b["state"] != store.OpCancelled {
		t.Errorf("cancel body = %v", b)
	}
	if got := h.op(op.ID); got.State != store.OpCancelled {
		t.Errorf("state = %s, want CANCELLED", got.State)
	}
	if r := h.as("ops-token", "POST", path, nil); r.Code != 409 {
		t.Errorf("second cancel: %d %s", r.Code, r.Body)
	}
	if r := h.as("ops-token", "POST", "/v1/operations/"+unknownOpID+":cancel", nil); r.Code != 404 {
		t.Errorf("cancel unknown: %d %s", r.Code, r.Body)
	}
}

func TestCallbackNoBearerNeeded(t *testing.T) {
	h := gatedReady(t)
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon}), "install")
	approved := decisionBody(op.GateRef, "approved")

	for name, r := range map[string]resp{
		"unsigned":      h.callback(op.ID, approved, false, time.Now()),
		"old timestamp": h.callback(op.ID, approved, true, time.Now().Add(-time.Hour)),
		"wrong ref":     h.callback(op.ID, decisionBody("ref-999", "approved"), true, time.Now()),
	} {
		if r.Code != 401 {
			t.Errorf("%s: %d %s", name, r.Code, r.Body)
			continue
		}
		// The body is fixed text: it never says why the check failed.
		if d := r.json(t)["detail"]; d != "invalid callback signature" {
			t.Errorf("%s: detail = %q", name, d)
		}
	}
	if got := h.op(op.ID); got.State != store.OpWaitingApproval {
		t.Fatalf("state after bad callbacks = %s", got.State)
	}
	if r := h.callback(unknownOpID, approved, true, time.Now()); r.Code != 404 {
		t.Errorf("unknown operation: %d %s", r.Code, r.Body)
	}
	big := `{"ref":"` + op.GateRef + `","state":"approved","message":"` + strings.Repeat("x", 64<<10) + `"}`
	if r := h.callback(op.ID, big, true, time.Now()); r.Code != 413 {
		t.Errorf("64 KiB body: %d %s", r.Code, r.Body)
	}

	if r := h.callback(op.ID, approved, true, time.Now()); r.Code != 204 {
		t.Fatalf("signed callback: %d %s", r.Code, r.Body)
	}
	if got := h.op(op.ID); got.State != store.OpRunning {
		t.Errorf("state = %s, want RUNNING", got.State)
	}
	if r := h.callback(op.ID, approved, true, time.Now()); r.Code != 409 {
		t.Errorf("repeat callback: %d %s", r.Code, r.Body)
	}
}

func TestCallbackOnSupersededIs409(t *testing.T) {
	h := gatedReady(t)
	first := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon}), "install")
	waiting(h, put(h, "g", map[string]any{"addon": gatedAddon, "version": "2.0.0"}), "install")
	if got := h.op(first.ID); got.State != store.OpSuperseded {
		t.Fatalf("first op = %s, want SUPERSEDED", got.State)
	}
	if r := h.callback(first.ID, decisionBody(first.GateRef, "approved"), true, time.Now()); r.Code != 409 {
		t.Fatalf("callback on a superseded op: %d %s", r.Code, r.Body)
	}
	if got := h.op(first.ID); got.State != store.OpSuperseded {
		t.Errorf("first op after callback = %s", got.State)
	}
}

func TestCallbackTransientError503(t *testing.T) {
	h := gatedReady(t)
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon}), "install")
	h.approval.Appliers["install"] = func(context.Context, *store.Tx, store.Operation) error {
		return errors.New("the cluster is busy")
	}
	r := h.callback(op.ID, decisionBody(op.GateRef, "approved"), true, time.Now())
	if r.Code != 503 || r.Header().Get("Retry-After") != "30" {
		t.Fatalf("transient error: %d Retry-After %q %s", r.Code, r.Header().Get("Retry-After"), r.Body)
	}
	if strings.Contains(r.Body.String(), "busy") {
		t.Errorf("the answer shows the inner error: %s", r.Body)
	}
	if got := h.op(op.ID); got.State != store.OpWaitingApproval {
		t.Errorf("state = %s, want WAITING_APPROVAL", got.State)
	}
}

func TestCallbackNoFreeSlot503(t *testing.T) {
	h := gatedReady(t)
	h.approval.MaxConcurrentDecisions = 1
	h.approval.DecisionWait = 100 * time.Millisecond
	a := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon}), "install")
	b := waiting(h, put(h, "g2", map[string]any{"addon": gatedAddon}), "install")

	inner := h.approval.Appliers["install"]
	entered := make(chan struct{})
	release := make(chan struct{})
	h.approval.Appliers["install"] = func(ctx context.Context, tx *store.Tx, op store.Operation) error {
		if op.ID == a.ID {
			close(entered)
			<-release
		}
		return inner(ctx, tx, op)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	var first resp
	go func() {
		defer wg.Done()
		first = h.callback(a.ID, decisionBody(a.GateRef, "approved"), true, time.Now())
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(release)
		wg.Wait()
		t.Fatalf("the first callback never reached the applier: %d %s", first.Code, first.Body)
	}
	r := h.callback(b.ID, decisionBody(b.GateRef, "approved"), true, time.Now())
	close(release)
	wg.Wait()
	if r.Code != 503 || r.Header().Get("Retry-After") != "30" {
		t.Fatalf("no free slot: %d Retry-After %q %s", r.Code, r.Header().Get("Retry-After"), r.Body)
	}
	if first.Code != 204 {
		t.Errorf("first callback: %d %s", first.Code, first.Body)
	}
	if got := h.op(b.ID); got.State != store.OpWaitingApproval {
		t.Errorf("second op = %s, want WAITING_APPROVAL", got.State)
	}
}

func TestPollerRunsOnLeader(t *testing.T) {
	h := gatedReady(t)
	op := waiting(h, put(h, "g", map[string]any{"addon": gatedAddon}), "install")
	h.gate.mu.Lock()
	h.gate.decision = adapter.ApprovalDecision{State: adapter.ApprovalRejected, Message: "not now"}
	h.gate.mu.Unlock()

	h.rdeps.Approval = h.approval
	h.startReconciler(config.Reconcile{})
	got := h.waitOp(op.ID, store.OpFailed)
	if !strings.Contains(got.Message, "rejected") || !strings.Contains(got.Message, "not now") {
		t.Errorf("message = %q", got.Message)
	}
	if n := len(h.gate.seen()); n != 1 {
		t.Errorf("gate requests = %d, want 1", n)
	}
}

// TestMalformedOperationID404 checks that an operation id that is not a UUID
// is 404 on the callback, :cancel and GET, without any database query: the
// schema is dropped first, so a query would fail with 500 or 503.
func TestMalformedOperationID404(t *testing.T) {
	h := newHarness(t)
	if err := h.store.DropSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"x", "not-a-uuid", "00000000-0000-4000-8000-00000000000z", strings.Repeat("a", 64)} {
		if r := h.callback(id, decisionBody("ref-1", "approved"), true, time.Now()); r.Code != 404 {
			t.Errorf("callback %q: %d %s", id, r.Code, r.Body)
		}
		if r := h.as("ops-token", "POST", "/v1/operations/"+id+":cancel", nil); r.Code != 404 {
			t.Errorf("cancel %q: %d %s", id, r.Code, r.Body)
		}
		if r := h.do("GET", "/v1/operations/"+id, nil); r.Code != 404 {
			t.Errorf("get %q: %d %s", id, r.Code, r.Body)
		}
	}
}
