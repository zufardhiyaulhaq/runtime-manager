package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// tokenCluster is a READY cluster c1, with the normal catalog, that logs in with
// provided-token from ref db://t1.
func tokenCluster(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.catalog()
	if err := h.creds.Put(context.Background(), "db://t1", []byte("tok-1")); err != nil {
		t.Fatal(err)
	}
	body := providedTokenBody("c1", map[string]any{"strategy": "provided-token", "config": map[string]any{"token_ref": "db://t1"}})
	body["labels"] = map[string]string{"env": "prod"}
	if r := h.do("POST", "/v1/clusters", body); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	return h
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
	return auditActions(h, object)
}

func (h *harness) wantFailed(id, msg string) {
	h.t.Helper()
	if got := h.op(id); got.State != store.OpFailed || got.Message != msg {
		h.t.Errorf("operation = %+v, want FAILED %q", got, msg)
	}
}

// cutMoveMsg is the message of an endpoint change that a stopped server left RUNNING.
const cutMoveMsg = "this change did not finish, because runtime-manager stopped or lost its database while it ran; " +
	"it did not change the cluster in runtime-manager, but ArgoCD can have the new record: send the change again"

const offboardedMsg = "the cluster is being offboarded"
