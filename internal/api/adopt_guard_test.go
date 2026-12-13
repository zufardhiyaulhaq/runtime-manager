package api_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const (
	adoptedMsg  = "cluster c1 is adopted: its ArgoCD login belongs to the record's owner"
	releasedMsg = "released; the ArgoCD cluster record and its login were left as they were"
)

// countingAccess counts the calls to an access provider.
type countingAccess struct {
	adapter.ClusterAccessProvider
	n atomic.Int64
}

func (c *countingAccess) AdminKubeconfig(ctx context.Context, cl adapter.ClusterInfo) ([]byte, error) {
	c.n.Add(1)
	return c.ClusterAccessProvider.AdminKubeconfig(ctx, cl)
}

// adopted is a harness with the normal catalog and the READY adopted cluster
// c1. labels are the labels of its record.
func adopted(t *testing.T, labels map[string]string) *harness {
	t.Helper()
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.catalog()
	h.argo.PutCluster(owned("c1", ownerServer, labels))
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	return h
}

// refusedLogin sends a login change to the adopted cluster c1, READY and
// ONBOARDING, gated or not. It must answer 409 and leave nothing behind.
func refusedLogin(t *testing.T, method, path string, bodies ...map[string]any) {
	for _, state := range []string{store.ClusterReady, store.ClusterOnboarding} {
		for _, labels := range []map[string]string{{"env": "prod"}, gatedLabels} {
			h := adopted(t, labels)
			h.setState("c1", state)
			before, audits := h.cluster("c1"), h.count(`SELECT count(*) FROM audit_log`)
			for _, body := range bodies {
				r := h.do(method, path, body, "If-Match", etag(h.do("GET", "/v1/clusters/c1", nil)))
				wantError(t, r, 409, adoptedMsg)
			}
			h.noClusterWrite()
			h.recordKept("c1", ownerServer)
			if n := opsCount(h); n != 0 || len(h.gate.seen()) != 0 {
				t.Errorf("%s %v: %d Operations and %d approval requests, want none", state, labels, n, len(h.gate.seen()))
			}
			if n := h.count(`SELECT count(*) FROM audit_log`); n != audits || h.cluster("c1").RV != before.RV {
				t.Errorf("%s %v: the refused call wrote an audit row or the cluster", state, labels)
			}
		}
	}
}

func TestAdoptedRotateToken409(t *testing.T) {
	refusedLogin(t, "POST", "/v1/clusters/c1:rotate-token", map[string]any{})
}

func TestAdoptedArgoCDAuth409(t *testing.T) {
	refusedLogin(t, "PUT", "/v1/clusters/c1/argocd-auth", map[string]any{},
		map[string]any{"config": map[string]any{"token_ref": "db://t1"}}, map[string]any{"material": map[string]any{"token": "t"}})
}

func TestAdoptedEndpoint409(t *testing.T) {
	refusedLogin(t, "PATCH", "/v1/clusters/c1/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{}},
		map[string]any{"argocd_endpoint": map[string]any{"server": newServer}})
}

// The origin decides, not the strategy name: a row with a strategy that works
// is refused too.
func TestAdoptedWithStrategy409(t *testing.T) {
	h := adopted(t, map[string]string{"env": "prod"})
	if err := h.creds.Put(t.Context(), "db://t1", []byte("tok-1")); err != nil {
		t.Fatal(err)
	}
	for strategy, calls := range map[string][][2]string{
		"provided-token":       {{"PUT", "/v1/clusters/c1/argocd-auth"}, {"PATCH", "/v1/clusters/c1/argocd-endpoint"}},
		"serviceaccount-token": {{"POST", "/v1/clusters/c1:rotate-token"}},
	} {
		storetest.Exec(t, h.store, `UPDATE clusters SET auth_strategy = $1, auth_config = '{"token_ref":"db://t1"}' WHERE name = 'c1'`, strategy)
		for _, c := range calls {
			body := map[string]any{}
			if c[0] == "PATCH" {
				body["argocd_endpoint"] = map[string]any{}
			}
			wantError(t, h.do(c[0], c[1], body, "If-Match", etag(h.do("GET", "/v1/clusters/c1", nil))), 409, adoptedMsg)
		}
	}
	h.noClusterWrite()
	h.recordKept("c1", ownerServer)
}

// endpointOp stores an update-endpoint Operation of c1, as a bug or an old
// version could have left it.
func (h *harness) endpointOp(state string) store.Operation {
	h.t.Helper()
	c := h.cluster("c1")
	var id string
	err := h.store.Pool().QueryRow(h.t.Context(), `INSERT INTO operations (kind, cluster, state, actor, gate, gate_ref, params)
		VALUES ('update-endpoint', 'c1', $1, 'token:admin', $2, 'ref-1',
			jsonb_build_object('rv', $3::bigint, 'request', jsonb_build_object('from', jsonb_build_object('server', $4::text), 'to', jsonb_build_object('server', $5::text))))
		RETURNING id::text`, state, testGateName, c.RV, c.Endpoint.Server, newServer).Scan(&id)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.op(id)
}

// An endpoint change that passes every other check still never runs on an
// adopted cluster: not when it is approved, and not when it is RUNNING.
func TestAdoptedEndpointOperationRefused(t *testing.T) {
	h := adopted(t, map[string]string{"env": "prod"})
	waits := h.endpointOp(store.OpWaitingApproval)
	h.decide(adapter.ApprovalApproved, "")
	h.wantFailed(waits.ID, adoptedMsg)
	runs := h.endpointOp(store.OpRunning)
	h.startReconciler(config.Reconcile{})
	h.waitOp(runs.ID, store.OpFailed)
	h.wantFailed(runs.ID, adoptedMsg)
	h.noClusterWrite()
	h.recordKept("c1", ownerServer)
}

// Changes of an earlier, onboarded life of the name never reach the record of
// the adopted cluster.
func TestAdoptedIgnoresEarlierLife(t *testing.T) {
	h := gatedCluster(t)
	waitingOff := h.offboardOp(h.offboard("c1", "uninstall"))
	h.waitingOp(waitingOff, "offboard")
	runningEP := h.requestEndpoint()
	waitingEP := h.endpointOp(store.OpWaitingApproval)
	storetest.Exec(t, h.store, `UPDATE operations SET state = 'RUNNING' WHERE id::text = $1`, runningEP.ID)
	// The approval rule no longer matches, so this offboard starts at once.
	storetest.Exec(t, h.store, `UPDATE clusters SET labels = '{"env":"prod"}' WHERE name = 'c1'`)
	off := h.offboardOp(h.offboard("c1", ""))
	h.startReconciler(config.Reconcile{})
	h.waitOp(off, store.OpSucceeded)

	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	writes := len(h.clusterCall("POST ")) + len(h.clusterCall("DELETE "))
	h.decide(adapter.ApprovalApproved, "")
	h.passes(3)
	for _, id := range []string{waitingOff, runningEP.ID, waitingEP.ID} {
		if o := h.op(id); o.State != store.OpFailed {
			t.Errorf("%s of the earlier life is %s (%s), want FAILED", o.Kind, o.State, o.Message)
		}
	}
	if c := h.cluster("c1"); c.State != store.ClusterReady {
		t.Errorf("cluster is %s, want READY", c.State)
	}
	if n := len(h.clusterCall("POST ")) + len(h.clusterCall("DELETE ")); n != writes {
		t.Errorf("%d record writes after the adopt: %v", n-writes, h.argo.ClusterCalls())
	}
	h.recordKept("c1", ownerServer)
}

// checkReleased checks what every finished release leaves behind. Nothing in
// it may say that the cluster was offboarded.
func (h *harness) checkReleased(id, message string) {
	h.t.Helper()
	if op := h.waitOp(id, store.OpSucceeded); op.Kind != "offboard" || op.Message != message {
		h.t.Errorf("operation = %s %q, want offboard %q", op.Kind, op.Message, message)
	}
	if c := h.cluster("c1"); c.State != store.ClusterOffboarded || c.Origin != store.OriginAdopted {
		h.t.Errorf("cluster = %s %s", c.State, c.Origin)
	}
	if ev := h.events("c1"); len(ev) == 0 || ev[len(ev)-1] != "cluster.released" {
		h.t.Errorf("events = %v, want cluster.released last", ev)
	}
	acts := h.auditActions("cluster/c1")
	if !slices.Contains(acts, "release-start") || !slices.Contains(acts, "release") ||
		slices.ContainsFunc(acts, func(a string) bool { return strings.HasPrefix(a, "offboard") }) {
		h.t.Errorf("audit actions = %v", acts)
	}
	h.noClusterWrite()
}

func TestReleaseAdoptedKeepsRecord(t *testing.T) {
	for _, mode := range []string{"orphan", "uninstall"} {
		t.Run(mode, func(t *testing.T) {
			h := adopted(t, map[string]string{"env": "prod"})
			access := &countingAccess{ClusterAccessProvider: h.access["inline"]}
			h.access["inline"] = access
			h.startReconciler(config.Reconcile{})
			h.install("a", true)
			// An adopted row has a strategy that can clean nothing up. With one
			// that can, the access provider shows if a cleanup ran.
			storetest.Exec(t, h.store, `UPDATE clusters SET auth_strategy = 'serviceaccount-token' WHERE name = 'c1'`)
			id := h.offboardOp(h.offboard("c1", mode))
			h.checkReleased(id, releasedMsg)
			h.recordKept("c1", ownerServer)
			if n := access.n.Load(); n != 0 {
				t.Errorf("%d access provider calls, want none: a release runs no cleanup", n)
			}
			if _, ok := h.argo.Projects()["addons-c1"]; ok {
				t.Error("the project is still there")
			}
			if d := h.argo.Deletes(); len(d) != 1 || d[0].Name != "c1-a" || d[0].Cascade != (mode == "uninstall") {
				t.Errorf("deletes = %+v", d)
			}
			if i := h.instance("a"); i.State != store.StateDisabled || i.Desired {
				t.Errorf("instance = %+v", i)
			}
			if ev := h.events("c1"); !reflect.DeepEqual(ev, []string{"cluster.adopted", "cluster.released"}) {
				t.Errorf("events = %v", ev)
			}
			wantError(t, h.offboard("c1", mode), 409, "cluster c1 is OFFBOARDED", "release")
		})
	}
}

// The owner may do anything with the records. A release never looks at them.
func TestReleaseWhateverTheRecords(t *testing.T) {
	const other = "https://10.0.0.77:6443"
	for name, change := range map[string]func(h *harness){
		"deleted": func(h *harness) {
			h.ownerDeletes(ownerServer)
		},
		"renamed": func(h *harness) {
			h.argo.PutCluster(owned("new-name", ownerServer, nil))
		},
		"second record with the name": func(h *harness) {
			h.argo.PutCluster(owned("c1", other, nil))
		},
		"moved to another server": func(h *harness) {
			h.ownerDeletes(ownerServer)
			h.argo.PutCluster(owned("c1", other, nil))
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := adopted(t, map[string]string{"env": "prod"})
			change(h)
			records, deletes := h.argo.Clusters(), len(h.clusterCall("DELETE "))
			h.startReconciler(config.Reconcile{})
			h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
			if got := h.argo.Clusters(); !reflect.DeepEqual(got, records) {
				t.Errorf("the records changed: %d, want the %d from before", len(got), len(records))
			}
			if n := len(h.clusterCall("DELETE ")) - deletes + len(h.clusterCall("POST ")); n != 0 {
				t.Errorf("%d record writes: %v", n, h.argo.ClusterCalls())
			}
		})
	}
}

// ownerDeletes deletes the record at server, as its owner does.
func (h *harness) ownerDeletes(server string) {
	h.t.Helper()
	if err := h.argoClient().DeleteClusterByServer(h.t.Context(), server); err != nil {
		h.t.Fatal(err)
	}
}

func TestReleaseThenOnboard409(t *testing.T) {
	h := adopted(t, map[string]string{"env": "prod"})
	h.startReconciler(config.Reconcile{})
	h.checkReleased(h.offboardOp(h.offboard("c1", "")), releasedMsg)
	for i := 0; i < 2; i++ {
		wantError(t, h.do("POST", "/v1/clusters", onboardAt(ownerServer)), 409, "/v1/clusters/c1:adopt")
	}
	h.noClusterWrite()
	h.recordKept("c1", ownerServer)
}

func TestReadoptAfterRelease(t *testing.T) {
	h := adopted(t, map[string]string{"env": "prod"})
	h.startReconciler(config.Reconcile{})
	h.checkReleased(h.offboardOp(h.offboard("c1", "")), releasedMsg)
	r := h.adopt("c1", map[string]any{"argocd_instance": "a1"})
	if m := r.json(t); r.Code != 201 || m["state"] != "READY" || m["origin"] != "adopted" {
		t.Fatalf("adopt again: %d %s", r.Code, r.Body)
	}
	h.passes(2)
	h.noClusterWrite()
	h.recordKept("c1", ownerServer)
}

// A release that failed is started again by the same call. While it runs or
// waits, every text says release.
func TestReleaseRetry(t *testing.T) {
	h := adopted(t, map[string]string{"env": "prod"})
	stray := argoapi.Application{Metadata: argoapi.ObjectMeta{Name: "c1-stray", Namespace: "argocd"}, Spec: argoapi.ApplicationSpec{Project: "addons-c1"}}
	h.argo.PutApp(stray)
	h.startReconciler(config.Reconcile{OperationTimeout: time.Second})
	first := h.offboardOp(h.offboard("c1", ""))
	wantError(t, h.offboard("c1", "uninstall"), 409, "a release with mode=orphan is running")
	if op := h.waitOp(first, store.OpFailed); !strings.Contains(op.Message, "c1-stray") {
		t.Errorf("message = %q", op.Message)
	}
	if c := h.cluster("c1"); c.State != store.ClusterOffboarding {
		t.Errorf("state = %s", c.State)
	}
	h.argo.RemoveApp("c1-stray")
	again := h.offboardOp(h.offboard("c1", ""))
	if again == first {
		t.Fatal("the failed Operation came back")
	}
	h.checkReleased(again, releasedMsg)
	h.recordKept("c1", ownerServer)
}

func TestReleaseGated(t *testing.T) {
	h := adopted(t, gatedLabels)
	h.startReconciler(config.Reconcile{})
	id := h.offboardOp(h.offboard("c1", "uninstall"))
	h.waitingOp(id, "offboard")
	if reqs := h.gate.seen(); len(reqs) != 1 || reqs[0].Summary != "release cluster c1 (mode uninstall); its ArgoCD cluster record and login stay" {
		t.Errorf("gate requests = %+v", reqs)
	}
	if acts := h.auditActions("cluster/c1"); !slices.Contains(acts, "release-requested") {
		t.Errorf("audit actions = %v", acts)
	}
	if c := h.cluster("c1"); c.State != store.ClusterReady {
		t.Errorf("cluster while waiting = %s", c.State)
	}
	// The gate lost the request: the poller asks again, also for a release.
	storetest.Exec(t, h.store, `UPDATE operations SET gate_ref = '', created_at = now() - interval '1 hour' WHERE id::text = $1`, id)
	if err := h.approval.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if reqs := h.gate.seen(); len(reqs) != 2 || reqs[1].Summary != "release of cluster c1; its ArgoCD cluster record and login stay" {
		t.Errorf("gate requests = %+v", reqs)
	}
	h.decide(adapter.ApprovalApproved, "")
	h.checkReleased(id, releasedMsg)
	h.recordKept("c1", ownerServer)
}

// A release ends the other changes of the cluster, and says why.
func TestReleaseEndsClusterChanges(t *testing.T) {
	h := adopted(t, map[string]string{"env": "prod"})
	r := put(h, "a", map[string]any{"addon": "a"})
	if r.Code != 201 {
		t.Fatalf("install: %d %s", r.Code, r.Body)
	}
	install := r.json(t)["operation"].(map[string]any)["id"].(string)
	ep := h.endpointOp(store.OpRunning)
	h.offboardOp(h.offboard("c1", ""))
	h.wantFailed(ep.ID, "the cluster is being released")
	if op := h.op(install); op.State != store.OpSuperseded || op.Message != "the cluster is being released" {
		t.Errorf("install = %s %q", op.State, op.Message)
	}
}

// DELETE is the way out of an adopt that cannot be finished because its record
// is gone. No approval is needed. Then the name is free for both calls.
func TestReleaseHalfAdopted(t *testing.T) {
	for next, again := range map[string]func(h *harness) resp{
		"adopt": func(h *harness) resp {
			h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
			return h.adopt("c1", map[string]any{"argocd_instance": "a1"})
		},
		"onboard": func(h *harness) resp { return h.do("POST", "/v1/clusters", onboardAt(argoServer)) },
	} {
		for _, project := range []bool{false, true} {
			name := next + " after it"
			if project {
				name += ", with a project"
			}
			t.Run(name, func(t *testing.T) {
				h := newHarness(t)
				h.seedArgoCD("a1")
				h.argo.PutCluster(owned("c1", ownerServer, gatedLabels))
				h.argo.FailNext("POST /api/v1/projects", 500)
				wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 502)
				if project {
					h.putProject(argoapi.AppProject{Metadata: argoapi.ObjectMeta{Name: "addons-c1", Labels: map[string]string{"runtime-manager.io/managed-by": "runtime-manager"}}})
				}
				h.ownerDeletes(ownerServer)
				wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 404, "DELETE /v1/clusters/c1")
				wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 409, "DELETE /v1/clusters/c1")

				calls := len(h.argo.ClusterCalls())
				h.startReconciler(config.Reconcile{})
				id := h.offboardOp(h.offboard("c1", ""))
				if op := h.waitOp(id, store.OpSucceeded); op.Message != releasedMsg {
					t.Errorf("message = %q", op.Message)
				}
				if got := h.argo.ClusterCalls()[calls:]; len(got) != 0 {
					t.Errorf("the release asked for records: %v", got)
				}
				if len(h.gate.seen()) != 0 || len(h.argo.Projects()) != 0 {
					t.Errorf("%d approval requests, %d projects, want none", len(h.gate.seen()), len(h.argo.Projects()))
				}
				if ev := h.events("c1"); !reflect.DeepEqual(ev, []string{"cluster.released"}) {
					t.Errorf("events = %v", ev)
				}
				if r := again(h); r.Code != 201 || r.json(t)["state"] != "READY" {
					t.Fatalf("%s: %d %s", next, r.Code, r.Body)
				}
			})
		}
	}
}

// An onboarding that is not finished has no release.
func TestOffboardOnboardingCluster409(t *testing.T) {
	h := halfOnboard(t)
	wantError(t, h.offboard("c1", ""), 409, "cluster c1 is ONBOARDING; offboarding needs a READY cluster")
	if n := opsCount(h); n != 0 || h.cluster("c1").State != store.ClusterOnboarding {
		t.Errorf("%d Operations, cluster %s", n, h.cluster("c1").State)
	}
}

// A project without our label is someone else's. The release keeps it and the
// Applications in it, also one with the name of an old instance.
func TestReleaseKeepsForeignProject(t *testing.T) {
	h := adopted(t, map[string]string{"env": "prod"})
	h.startReconciler(config.Reconcile{})
	h.install("a", true)
	h.checkReleased(h.offboardOp(h.offboard("c1", "")), releasedMsg)
	h.argo.FailNext("POST /api/v1/projects", 500)
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 502)
	p := argoapi.AppProject{Metadata: argoapi.ObjectMeta{Name: "addons-c1", Labels: map[string]string{"team": "x"}}}
	h.putProject(p)
	for _, name := range []string{"c1-a", "c1-namespaces", "other"} {
		h.argo.PutApp(argoapi.Application{Metadata: argoapi.ObjectMeta{Name: name, Namespace: "argocd"}, Spec: argoapi.ApplicationSpec{Project: "addons-c1"}})
	}
	deletes := len(h.argo.Deletes())

	h.checkReleased(h.offboardOp(h.offboard("c1", "uninstall")), releasedMsg+"; the AppProject addons-c1 was kept: it has no runtime-manager label")
	if got := h.argo.Projects()["addons-c1"]; !reflect.DeepEqual(got, p) {
		t.Errorf("project = %+v, want it unchanged", got)
	}
	if n := len(h.argo.Deletes()) - deletes; n != 0 || len(h.argo.Apps()) != 3 {
		t.Errorf("%d deletes, %d Applications left, want the 3 of the owner", n, len(h.argo.Apps()))
	}
	h.recordKept("c1", ownerServer)
}

// A project that cannot be read is not deleted, and not taken for a missing one.
func TestReleaseProjectLookupFails(t *testing.T) {
	h := adopted(t, map[string]string{"env": "prod"})
	id := h.offboardOp(h.offboard("c1", ""))
	h.argo.FailNext("GET /api/v1/projects/", 403)
	h.startReconciler(config.Reconcile{})
	h.checkReleased(id, releasedMsg)
	if logs := h.rlogs.String(); !strings.Contains(logs, "injected failure") {
		t.Errorf("the failed lookup did not stop the pass: %s", logs)
	}
	if _, ok := h.argo.Projects()["addons-c1"]; ok {
		t.Error("the project is still there")
	}
}

// The other origin: an offboard still deletes the record, and says offboard.
func TestOffboardOnboardedUnchanged(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.startReconciler(config.Reconcile{})
	h.install("a", true)
	op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	h.checkOffboarded("c1")
	if !strings.HasPrefix(op.Message, "offboarded; ServiceAccount kept: ") {
		t.Errorf("message = %q", op.Message)
	}
	if n := len(h.clusterCall(deleteCall(argoServer))); n != 1 {
		t.Errorf("%d deletes of the record, want 1", n)
	}
	if ev := h.events("c1"); !reflect.DeepEqual(ev, []string{"cluster.onboarded", "cluster.offboarded"}) {
		t.Errorf("events = %v", ev)
	}
	acts := h.auditActions("cluster/c1")
	if !slices.Contains(acts, "offboard-start") || !slices.Contains(acts, "offboard") || slices.Contains(acts, "release") {
		t.Errorf("audit actions = %v", acts)
	}
}

// The checks of an adopt saw that the failed onboarding made no record. When
// that changed before the write, the row is not taken over.
func TestAdoptRecordServersChangedDuringCall409(t *testing.T) {
	var beforeWrite func()
	h := newHarness(t, func(d *api.Deps) {
		next := d.Adopt.NewArgoCD
		calls := 0
		d.Adopt.NewArgoCD = func(i adapter.ArgoCDInstance) *argocd.Client {
			// The first client reads the records, the second one comes after
			// the checks on the row.
			if calls++; calls == 2 {
				beforeWrite()
			}
			return next(i)
		}
	})
	h.seedArgoCD("a1")
	b := onboardAt(argoServer)
	b["auth"] = map[string]any{"strategy": testMaterialStrategy} // no material
	wantError(t, h.do("POST", "/v1/clusters", b), 422, "material")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	beforeWrite = func() {
		if err := h.store.SetRecordServers(t.Context(), "c1", []string{argoServer}); err != nil {
			t.Error(err)
		}
	}
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 409, "changed during this call")
	if c := h.cluster("c1"); c.Origin != store.OriginOnboarded || !reflect.DeepEqual(c.RecordServers, []string{argoServer}) {
		t.Errorf("cluster = %s, record_servers %v, want the onboarding as it was", c.Origin, c.RecordServers)
	}
}

// Our record is gone, and the owner registers the same name and server while
// the same onboard runs again. ArgoCD refuses our create, so the record there
// is not ours: the next call must not take it.
func TestOnboardRefusedCreateIsNoProof(t *testing.T) {
	h := halfOnboard(t)
	h.ownerDeletes(argoServer)
	entered, release := h.argo.HoldNextClusterCreate()
	defer release()
	answer := make(chan resp, 1)
	go func() { answer <- h.do("POST", "/v1/clusters", onboardAt(argoServer)) }()
	<-entered
	h.argo.PutCluster(owned("c1", argoServer, map[string]string{"env": "prod"}))
	release()
	wantError(t, <-answer, 502, "existing cluster spec is different")
	if s := h.cluster("c1").RecordServers; len(s) != 0 {
		t.Errorf("record_servers = %v, want none", s)
	}
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 409, "/v1/clusters/c1:adopt")
	h.recordKept("c1", argoServer)
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Errorf("adopt: %d %s", r.Code, r.Body)
	}
}
