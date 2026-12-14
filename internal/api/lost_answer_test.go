package api_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// behindRedirect returns an address that answers every request with a 301 to the
// same path at the ArgoCD of h.
func (h *harness) behindRedirect() string {
	srv := argocdfake.Redirect(301, h.argo.URL())
	h.t.Cleanup(srv.Close)
	return srv.URL
}

const redirectHelp = ": set the url of the ArgoCD instance to the address that answers"

// With a 301 in front of ArgoCD no write arrives, so nothing may be READY.
func TestOnboardBehindRedirect(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	storetest.Exec(t, h.store, `UPDATE argocd_instances SET url = $1`, h.behindRedirect())
	wantError(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")), 502, "a redirect to "+h.argo.URL()+"/api/v1/clusters"+redirectHelp)
	if n := h.count(`SELECT count(*) FROM clusters WHERE state = 'READY'`); n != 0 {
		t.Error("the cluster is READY, and ArgoCD has nothing")
	}
}

func TestCredentialsBehindRedirect(t *testing.T) {
	h := newHarness(t)
	if r := h.do("POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": h.behindRedirect()}); r.Code != 201 {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	wantError(t, h.putToken("a1", "argo-token"), 422, "a redirect to "+h.argo.URL()+"/api/version"+redirectHelp)
	h.wantToken("a1", false)
}

// wantOneRecord fails unless c1 and its only ArgoCD record are at server.
func (h *harness) wantOneRecord(server string) {
	h.t.Helper()
	if recs := h.argo.ClustersNamed("c1"); len(recs) != 1 || recs[0].Server != server {
		h.t.Errorf("%d records of c1, want one at %s", len(recs), server)
	}
	if c := h.cluster("c1"); c.Endpoint.Server != server || c.LastError != "" || !reflect.DeepEqual(c.RecordServers, []string{server}) {
		h.t.Errorf("cluster at %s, last_error %q, record_servers %v", c.Endpoint.Server, c.LastError, c.RecordServers)
	}
}

// ArgoCD saved the new record, and only its answer got lost: the move goes on.
func TestMoveAnswerLost(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.argo.LoseNextClusterCreateAnswer(502, "bad gateway")
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
	if r.Code != 200 {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	if op := opOf(t, r); op["state"] != "SUCCEEDED" {
		t.Errorf("op = %v", op)
	}
	h.wantOneRecord(newServer)
}

const twoRecordsMsg = "cluster record: there are 2 records named c1 in ArgoCD, at " + argoServer + " and " + newServer +
	"; ArgoCD can refuse Applications of the cluster until only one is left; send the endpoint change again (PATCH argocd-endpoint), or "

const (
	rotateStep = "rotate the token to stay at " + argoServer + ": each of them deletes the record that is not used"
	authStep   = "send the login again with PUT argocd-auth to stay at " + argoServer + ": each of them deletes the record that is not used"
)

func (h *harness) waitLastError(want string) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for h.cluster("c1").LastError != want {
		if time.Now().After(deadline) {
			h.t.Fatalf("last_error = %q, want %q", h.cluster("c1").LastError, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// When the list fails too, the call fails and 2 records stay. The next pass says
// so, and every step that the text names ends it.
func TestMoveAnswerAndListLost(t *testing.T) {
	kubeconfig := rotateKubeconfig["access"]
	saToken := func(h *harness) resp {
		h.seedArgoCD("a1")
		return h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	}
	material := func(h *harness) resp { return endpointCluster(h.t, h, "c1") }
	patch := func(h *harness, ep map[string]any) resp {
		body := map[string]any{"argocd_endpoint": ep, "material": map[string]any{"token": "tok"}, "access": kubeconfig}
		return h.do("PATCH", "/v1/clusters/c1/argocd-endpoint", body, "If-Match", etag(h.do("GET", "/v1/clusters/c1", nil)))
	}
	for name, tc := range map[string]struct {
		onboard func(h *harness) resp
		login   string
		step    func(h *harness) resp
		server  string
	}{
		"the change again": {saToken, rotateStep, func(h *harness) resp { return patch(h, map[string]any{"server": newServer}) }, newServer},
		"an empty change":  {saToken, rotateStep, func(h *harness) resp { return patch(h, map[string]any{}) }, argoServer},
		"rotate": {saToken, rotateStep, func(h *harness) resp {
			return h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(h.do("GET", "/v1/clusters/c1", nil)))
		}, argoServer},
		"the change again, other login": {material, authStep, func(h *harness) resp { return patch(h, map[string]any{"server": newServer}) }, newServer},
		"the login again": {material, authStep, func(h *harness) resp {
			return h.put("/v1/clusters/c1/argocd-auth", map[string]any{"material": map[string]any{"token": "tok2"}}, h.do("GET", "/v1/clusters/c1", nil))
		}, argoServer},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			if r := tc.onboard(h); r.Code != 201 {
				t.Fatalf("onboard: %d %s", r.Code, r.Body)
			}
			// The check ran already, and is due again in one hour.
			h.startReconciler(config.Reconcile{CredentialRefresh: time.Hour})
			h.passes(2)
			h.argo.LoseNextClusterCreateAnswerAndList(502, "bad gateway")
			if r := patch(h, map[string]any{"server": newServer}); r.Code != 502 {
				t.Fatalf("patch: %d %s", r.Code, r.Body)
			}
			h.waitLastError(twoRecordsMsg + tc.login)
			h.wantRecordServers(argoServer, newServer)
			if r := tc.step(h); r.Code != 200 {
				t.Fatalf("step: %d %s", r.Code, r.Body)
			}
			h.passes(3)
			h.wantOneRecord(tc.server)
		})
	}
}

// directMove stores the RUNNING Operation of a move to newServer that had no
// approval, as a crash leaves it.
func (h *harness) directMove() string {
	h.t.Helper()
	op := store.Operation{Kind: "update-endpoint", Cluster: "c1", Actor: "token:admin",
		Params: []byte(`{"from":{"server":"` + argoServer + `"},"to":{"server":"` + newServer + `"}}`)}
	err := h.store.InTx(context.Background(), func(tx *store.Tx) (err error) {
		op, err = tx.CreateOperation(op)
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return op.ID
}

// runtime-manager stopped between the create and the write of the row.
func TestCrashDuringMove(t *testing.T) {
	for name, tc := range map[string]struct {
		oldDeleted bool
		want       string
	}{
		"both records": {false, twoRecordsMsg + authStep},
		"the old one is deleted": {true, "cluster record: ArgoCD shows a record named c1 at " + newServer + " and none at " + argoServer +
			", the server of the cluster; send the endpoint change again (PATCH argocd-endpoint), or " + authStep},
	} {
		for step, server := range map[string]string{"again": newServer, "login": argoServer} {
			t.Run(name+", "+step, func(t *testing.T) {
				h := newHarness(t)
				endpointCluster(t, h, "c1")
				id := h.directMove()
				h.argo.PutCluster(owned("c1", newServer, nil))
				storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, newServer})
				if tc.oldDeleted {
					if err := h.argoClient().DeleteClusterByServer(t.Context(), argoServer); err != nil {
						t.Fatal(err)
					}
				}
				h.startReconciler(config.Reconcile{CredentialRefresh: time.Hour})
				op := h.waitOp(id, store.OpFailed)
				if !strings.HasPrefix(op.Message, "this change did not finish, because runtime-manager stopped") || !strings.Contains(op.Message, "send the change again") || strings.Contains(op.Message, "approval") {
					t.Errorf("message = %q", op.Message)
				}
				h.waitLastError(tc.want)

				cur := h.do("GET", "/v1/clusters/c1", nil)
				var r resp
				if step == "again" {
					r = h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
				} else {
					r = h.put("/v1/clusters/c1/argocd-auth", map[string]any{"material": map[string]any{"token": "tok2"}}, cur)
				}
				if r.Code != 200 {
					t.Fatalf("%s: %d %s", step, r.Code, r.Body)
				}
				h.passes(3)
				h.wantOneRecord(server)
			})
		}
	}
}

// A move has 2 records while it runs. That is not a leftover.
func TestRunningMoveIsNoLeftover(t *testing.T) {
	h := newHarness(t)
	endpointCluster(t, h, "c1")
	unlock, err := h.store.LockCluster(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	id := h.directMove()
	h.argo.PutCluster(owned("c1", newServer, nil))
	storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, newServer})
	h.startReconciler(config.Reconcile{CredentialRefresh: time.Hour})
	h.passes(4)
	if got := h.cluster("c1").LastError; got != "" || h.op(id).State != store.OpRunning {
		t.Errorf("while the move runs: last_error %q, Operation %s", got, h.op(id).State)
	}
	unlock()
	h.waitOp(id, store.OpFailed)
	h.waitLastError(twoRecordsMsg + authStep)
}
