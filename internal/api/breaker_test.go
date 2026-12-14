package api_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

const breakerMsg = "delete breaker tripped on ArgoCD instance a1; an admin must reset it"

func (h *harness) auditCount(action string) int {
	h.t.Helper()
	var n int
	if err := h.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = $1`, action).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func TestResetDeleteBreaker(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.startReconciler(config.Reconcile{MaxCascadeDeletesPerMinute: 3})
	h.install("a", true)
	if err := h.store.TripDeleteBreaker(context.Background(), "a1", "tripped by the test"); err != nil {
		t.Fatal(err)
	}
	g := h.do("GET", "/v1/clusters/c1/instances/a", nil)
	r := h.as("ops-token", "DELETE", "/v1/clusters/c1/instances/a", nil, "If-Match", etag(g))
	if r.Code != 202 {
		t.Fatalf("delete: %d %s", r.Code, r.Body)
	}
	id := r.json(t)["id"].(string)
	eventually(t, 5*time.Second, "breaker message", func() bool { return h.op(id).Message == breakerMsg })
	if _, ok := h.argo.Apps()["c1-a"]; !ok {
		t.Fatal("c1-a deleted while the breaker is tripped")
	}

	if r := h.as("ops-token", "POST", "/v1/argocd-instances/a1:reset-delete-breaker", nil); r.Code != 403 {
		t.Errorf("operator reset: %d %s", r.Code, r.Body)
	}
	if r := h.do("POST", "/v1/argocd-instances/nope:reset-delete-breaker", nil); r.Code != 404 {
		t.Errorf("unknown instance: %d %s", r.Code, r.Body)
	}
	if h.auditCount("reset-delete-breaker") != 0 {
		t.Error("audit row written by a refused reset")
	}
	r = h.do("POST", "/v1/argocd-instances/a1:reset-delete-breaker", nil)
	if r.Code != 200 {
		t.Fatalf("reset: %d %s", r.Code, r.Body)
	}
	b := r.json(t)
	if b["name"] != "a1" || b["delete_breaker_tripped_at"] != nil || b["delete_breaker_message"] != "" {
		t.Errorf("reset answer = %v", b)
	}
	if h.auditCount("reset-delete-breaker") != 1 {
		t.Error("no audit row for the reset")
	}
	h.waitOp(id, store.OpSucceeded)
	if _, ok := h.argo.Apps()["c1-a"]; ok {
		t.Error("c1-a not deleted after the reset")
	}
}

// cascadeAddons creates addons with one default version each.
func (h *harness) cascadeAddons(names ...string) {
	h.t.Helper()
	for _, n := range names {
		if r := h.do("POST", "/v1/addons", map[string]any{"name": n, "target_namespace": n}); r.Code != 201 {
			h.t.Fatalf("addon %s: %d %s", n, r.Code, r.Body)
		}
		art := map[string]any{"repo_url": "https://charts.example.com", "chart": n, "target_revision": "1.0.0"}
		if r := h.do("POST", "/v1/addons/"+n+"/versions", map[string]any{"version": "1.0.0", "artifact": art, "status": "default"}); r.Code != 201 {
			h.t.Fatalf("version %s: %d %s", n, r.Code, r.Body)
		}
	}
}

// tripWhilePaced waits until the offboard id, with a limit of 3, sent 2 cascade
// deletes and waits for the next minute. Then something else trips the breaker.
func (h *harness) tripWhilePaced(id string) {
	h.t.Helper()
	eventually(h.t, 5*time.Second, "the offboard is paced", func() bool {
		return strings.HasSuffix(h.op(id).Message, " Applications, at most 3 each minute")
	})
	if err := h.store.TripDeleteBreaker(context.Background(), "a1", "tripped by the test"); err != nil {
		h.t.Fatal(err)
	}
	eventually(h.t, 5*time.Second, "breaker message", func() bool { return h.op(id).Message == breakerMsg })
	time.Sleep(300 * time.Millisecond) // more passes send nothing
	if d := h.argo.Deletes(); len(d) != 2 {
		h.t.Fatalf("deletes before the reset = %+v, want 2", d)
	}
}

func TestBreakerTripsMidOffboardThenResumes(t *testing.T) {
	h := newHarness(t)
	h.ready()
	names := []string{"d1", "d2", "d3", "d4"}
	h.cascadeAddons(names...)
	h.startReconciler(config.Reconcile{MaxCascadeDeletesPerMinute: 3})
	for _, n := range names {
		h.install(n, true)
	}
	id := h.offboardOp(h.offboard("c1", "uninstall"))
	h.tripWhilePaced(id)
	if o := h.op(id); o.State != store.OpRunning {
		t.Fatalf("offboard = %s %q, want RUNNING", o.State, o.Message)
	}
	if r := h.do("POST", "/v1/argocd-instances/a1:reset-delete-breaker", nil); r.Code != 200 {
		t.Fatalf("reset: %d %s", r.Code, r.Body)
	}
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
	seen := map[string]int{}
	for _, d := range h.argo.Deletes() {
		seen[d.Name]++
		if d.Name != "c1-namespaces" && !d.Cascade {
			t.Errorf("%s deleted without cascade", d.Name)
		}
	}
	for _, n := range names {
		if seen["c1-"+n] != 1 {
			t.Errorf("c1-%s deleted %d times, want once", n, seen["c1-"+n])
		}
	}
	for name, n := range seen {
		if n != 1 {
			t.Errorf("%s deleted %d times", name, n)
		}
	}
}

// TestSlowDeleteNotCountedAgain: on ArgoCD a cascade delete keeps the
// Application, with a deletionTimestamp, until its finalizer is done. Such an
// Application gets no second delete, so a breaker reset does not count it
// again and the breaker does not trip a second time.
func TestSlowDeleteNotCountedAgain(t *testing.T) {
	h := newHarness(t)
	h.ready()
	names := []string{"d1", "d2", "d3", "d4"}
	h.cascadeAddons(names...)
	h.argo.SlowCascadeDelete()
	h.startReconciler(config.Reconcile{MaxCascadeDeletesPerMinute: 3})
	for _, n := range names {
		h.install(n, true)
	}
	id := h.offboardOp(h.offboard("c1", "uninstall"))
	h.tripWhilePaced(id)
	deleting := 0
	for _, a := range h.argo.Apps() {
		if a.Metadata.DeletionTimestamp != nil {
			deleting++
		}
	}
	if deleting != 2 {
		t.Fatalf("applications being deleted = %d, want 2", deleting)
	}
	if r := h.do("POST", "/v1/argocd-instances/a1:reset-delete-breaker", nil); r.Code != 200 {
		t.Fatalf("reset: %d %s", r.Code, r.Body)
	}
	eventually(t, 5*time.Second, "4 deletes", func() bool { return len(h.argo.Deletes()) >= 4 })
	time.Sleep(400 * time.Millisecond) // more passes send nothing
	if a, _ := h.store.GetArgoCDInstance(context.Background(), "a1"); a.DeleteBreakerTrippedAt != nil {
		t.Errorf("breaker tripped again: %s", a.DeleteBreakerMessage)
	}
	if o := h.op(id); o.State != store.OpRunning || o.Message == breakerMsg {
		t.Errorf("offboard = %s %q, want RUNNING and not tripped", o.State, o.Message)
	} else if !strings.Contains(o.Message, "waiting for ArgoCD to finish deleting") {
		t.Errorf("offboard message = %q, want a wait for the deletes", o.Message)
	}
	seen := map[string]int{}
	for _, d := range h.argo.Deletes() {
		seen[d.Name]++
	}
	for _, n := range names {
		if seen["c1-"+n] != 1 {
			t.Errorf("c1-%s deleted %d times, want once", n, seen["c1-"+n])
		}
	}
	h.argo.FinishDeletes()
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
}
