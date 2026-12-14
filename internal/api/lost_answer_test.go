package api_test

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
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

// approvalNote makes the texts true with an approval rule too.
const approvalNote = " (an endpoint change that needs an approval does it only after the approval)"

const (
	rotateStep = "rotate the token to stay at " + argoServer + ": each of them deletes the record that is not used" + approvalNote
	authStep   = "send the login again with PUT argocd-auth to stay at " + argoServer + ": each of them deletes the record that is not used" + approvalNote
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

// A move has 2 records while it runs, or none yet at the new server. Neither is a
// problem.
func TestRunningMoveIsNoLeftover(t *testing.T) {
	for name, want := range map[string]string{"created": twoRecordsMsg + authStep, "not created": reservedMsg("send the login again with PUT argocd-auth")} {
		t.Run(name, func(t *testing.T) { runningMove(t, name == "created", want) })
	}
}

func runningMove(t *testing.T, created bool, want string) {
	h := newHarness(t)
	endpointCluster(t, h, "c1")
	unlock, err := h.store.LockCluster(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	id := h.directMove()
	if created {
		h.argo.PutCluster(owned("c1", newServer, nil))
	}
	storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, newServer})
	h.startReconciler(config.Reconcile{CredentialRefresh: time.Hour})
	h.passes(4)
	if got := h.cluster("c1").LastError; got != "" || h.op(id).State != store.OpRunning {
		t.Errorf("while the move runs: last_error %q, Operation %s", got, h.op(id).State)
	}
	unlock()
	h.waitOp(id, store.OpFailed)
	h.waitLastError(want)
}

// A move whose create never reached ArgoCD makes no claim on the new server. What
// somebody else registers there later is theirs.
func TestRecordAfterLostRequestIsForeign(t *testing.T) {
	foreign := strings.ReplaceAll(foreignRecordMsg, teamServer, newServer)
	lost := func(h *harness, ep map[string]any) {
		h.t.Helper()
		h.argo.FailNext("POST /api/v1/clusters", 502)
		body := map[string]any{"argocd_endpoint": ep, "access": rotateKubeconfig["access"]}
		wantError(h.t, h.do("PATCH", "/v1/clusters/c1/argocd-endpoint", body, "If-Match", etag(h.do("GET", "/v1/clusters/c1", nil))), 502)
		h.wantRecordServers(argoServer)
		h.argo.PutCluster(owned("c1", newServer, nil))
	}
	t.Run("rotation", func(t *testing.T) {
		h := newHarness(t)
		h.seedArgoCD("a1")
		if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
			t.Fatalf("onboard: %d %s", r.Code, r.Body)
		}
		lost(h, map[string]any{"server": newServer})
		if r := h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(h.do("GET", "/v1/clusters/c1", nil))); r.Code != 200 {
			t.Fatalf("rotate: %d %s", r.Code, r.Body)
		}
		h.wantTeamRecord(newServer)
		if got := h.cluster("c1").LastError; got != foreign {
			t.Errorf("last_error = %q", got)
		}
	})
	t.Run("credential refresh", func(t *testing.T) {
		h := newHarness(t)
		h.seedArgoCD("a1")
		_ = h.creds.Put(t.Context(), "db://tok", []byte("tok-1"))
		if r := h.do("POST", "/v1/clusters", providedTokenBody("c1", map[string]any{"strategy": "provided-token", "config": map[string]any{"token_ref": "db://tok"}})); r.Code != 201 {
			t.Fatalf("onboard: %d %s", r.Code, r.Body)
		}
		lost(h, map[string]any{"server": newServer})
		_ = h.creds.Put(t.Context(), "db://tok", []byte("tok-2"))
		h.startReconciler(config.Reconcile{CredentialRefresh: time.Millisecond})
		eventually(t, 10*time.Second, "the new token in ArgoCD", func() bool { return h.argo.Clusters()[argoServer].Config.BearerToken == "tok-2" })
		h.waitLastError(foreign)
		h.wantTeamRecord(newServer)
	})
}

// ArgoCD saves the record after our list. It is reported, not deleted, and the
// step that the text names ends it.
func TestLateSaveIsReported(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.startReconciler(config.Reconcile{CredentialRefresh: time.Millisecond})
	h.argo.FailNext("POST /api/v1/clusters", 504)
	wantError(t, h.patchEndpoint("c1", map[string]any{"server": newServer}, cur), 502)
	h.passes(2)
	h.argo.PutCluster(owned("c1", newServer, nil))
	h.waitLastError(strings.ReplaceAll(foreignRecordMsg, teamServer, newServer))
	h.passes(2)
	h.wantTeamRecord(newServer)
	if err := h.argoClient().DeleteClusterByServer(t.Context(), newServer); err != nil {
		t.Fatal(err)
	}
	h.waitLastError("")
}

func reservedMsg(login string) string {
	return "cluster record: an endpoint change to " + newServer + " did not finish, and ArgoCD shows no record there; the server stays reserved for this cluster, because ArgoCD can still save a record there; to free it, send PATCH argocd-endpoint (an empty argocd_endpoint is fine), or " + login + approvalNote
}

const (
	reservedHint = "; it is not the current server of c1, but c1 can have an ArgoCD record there: to free it, send PATCH /v1/clusters/c1/argocd-endpoint with an empty argocd_endpoint"
	repairHint   = "; it is not the current server of c1, but the list of servers of c1 (record_servers) has it and not the current one: docs/upgrading.md has the repair (record_servers)"
)

// A server that a cut move reserved is free again after each call that last_error
// names.
func TestReservedServer(t *testing.T) {
	material := func(h *harness) resp { return endpointCluster(h.t, h, "c1") }
	saToken := func(h *harness) resp {
		h.seedArgoCD("a1")
		return h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	}
	emptyPatch := func(h *harness, cur resp) resp {
		return h.do("PATCH", "/v1/clusters/c1/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{}, "material": map[string]any{"token": "tok"}, "access": rotateKubeconfig["access"]}, "If-Match", etag(cur))
	}
	const auth, rotate = "send the login again with PUT argocd-auth", "rotate the token"
	for name, tc := range map[string]struct {
		onboard func(h *harness) resp
		crash   bool
		login   string
		free    func(h *harness, cur resp) resp
	}{
		"empty change":              {material, false, auth, emptyPatch},
		"empty change, after crash": {material, true, auth, emptyPatch},
		"empty change, rotator":     {saToken, false, rotate, emptyPatch},
		"login again": {material, false, auth, func(h *harness, cur resp) resp {
			return h.put("/v1/clusters/c1/argocd-auth", map[string]any{"material": map[string]any{"token": "tok2"}}, cur)
		}},
		"rotation": {saToken, false, rotate, func(h *harness, cur resp) resp {
			return h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(cur))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			cur := tc.onboard(h)
			if cur.Code != 201 {
				t.Fatalf("onboard: %d %s", cur.Code, cur.Body)
			}
			if tc.crash {
				h.directMove()
				storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, newServer})
			} else {
				h.argo.LoseNextClusterCreateAndList(502)
				body := map[string]any{"argocd_endpoint": map[string]any{"server": newServer}, "material": map[string]any{"token": "tok"}, "access": rotateKubeconfig["access"]}
				wantError(t, h.do("PATCH", "/v1/clusters/c1/argocd-endpoint", body, "If-Match", etag(cur)), 502)
			}
			h.wantRecordServers(argoServer, newServer)
			h.startReconciler(config.Reconcile{CredentialRefresh: time.Hour})
			h.waitLastError(reservedMsg(tc.login))
			c2 := onboardOn("c2", "a1", newServer)
			wantError(t, h.do("POST", "/v1/clusters", c2), 409, usedBy(newServer, "c1", "a1")+reservedHint)
			// Another error of c1 can be in last_error, so the 409 does not need it.
			storetest.Exec(t, h.store, `UPDATE clusters SET last_error = 'project: x' WHERE name = 'c1'`)
			wantError(t, h.do("POST", "/v1/clusters", c2), 409, usedBy(newServer, "c1", "a1")+reservedHint)

			if r := tc.free(h, h.do("GET", "/v1/clusters/c1", nil)); r.Code != 200 {
				t.Fatalf("free: %d %s", r.Code, r.Body)
			}
			h.passes(3)
			h.wantOneRecord(argoServer)
			if r := h.do("POST", "/v1/clusters", c2); r.Code != 201 {
				t.Errorf("c2 at the free server: %d %s", r.Code, r.Body)
			}
		})
	}
}

// With an approval rule the change frees the server only after the approval, as the
// text says.
func TestReservedServerWithApproval(t *testing.T) {
	h := gatedCluster(t)
	h.startReconciler(config.Reconcile{CredentialRefresh: time.Hour})
	op := h.requestEndpoint()
	h.argo.LoseNextClusterCreateAndList(502)
	h.decide(adapter.ApprovalApproved, "")
	h.waitOp(op.ID, store.OpFailed)
	h.waitLastError(reservedMsg("send the login again with PUT argocd-auth"))

	r := h.do("PATCH", "/v1/clusters/c1/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{}}, "If-Match", etag(h.do("GET", "/v1/clusters/c1", nil)))
	if r.Code != 202 {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	h.passes(2)
	h.wantRecordServers(argoServer, newServer)
	h.decide(adapter.ApprovalApproved, "")
	h.waitOp(opOf(t, r)["id"].(string), store.OpSucceeded)
	h.passes(2)
	h.wantOneRecord(argoServer)
}

// repairSQL is the statement in docs/upgrading.md for a list of servers that an
// older build did not keep.
func repairSQL(t *testing.T) string {
	t.Helper()
	doc, err := os.ReadFile("../../docs/upgrading.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(doc), "```sql\n  UPDATE clusters SET record_servers = ")
	stmt, _, end := strings.Cut(rest, "```")
	if !ok || !end {
		t.Fatal("docs/upgrading.md has no repair of record_servers")
	}
	return "UPDATE clusters SET record_servers = " + stmt
}

// An older build moved c1 from newServer to its server now, and did not change
// record_servers. No change failed, and a call that keeps the server answers 409, so
// last_error names only the repair. The repair ends it.
func TestServersFromAnOlderBuild(t *testing.T) {
	const (
		list = "cluster record: the list of servers where runtime-manager made ArgoCD records of c1 (record_servers) has " + newServer + " and not " + argoServer +
			", the current server of the cluster, so runtime-manager cannot prove that it made the record there; an older build can cause this; no other cluster can use " + newServer + " until the list is correct"
		two    = "; ArgoCD also has a record named c1 at " + newServer + ", and it can refuse Applications of the cluster until only one is left"
		repair = "; docs/upgrading.md has the repair (record_servers)"
	)
	for name, tc := range map[string]struct {
		oldRecord bool
		want      string
	}{"one record": {false, list + repair}, "2 records": {true, list + two + repair}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			endpointCluster(t, h, "c1")
			storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1`, []string{newServer})
			if tc.oldRecord {
				h.argo.PutCluster(owned("c1", newServer, nil))
			}
			h.startReconciler(config.Reconcile{CredentialRefresh: time.Millisecond})
			h.waitLastError(tc.want)
			c2 := onboardOn("c2", "a1", newServer)
			wantError(t, h.do("POST", "/v1/clusters", c2), 409, usedBy(newServer, "c1", "a1")+repairHint)
			// Why the text names no call.
			wantError(t, h.patchEndpoint("c1", map[string]any{}, h.do("GET", "/v1/clusters/c1", nil)), 409, "cannot prove", "docs/upgrading.md")

			storetest.Exec(t, h.store, repairSQL(t))
			if tc.oldRecord {
				h.waitLastError(strings.ReplaceAll(foreignRecordMsg, teamServer, newServer))
				if err := h.argoClient().DeleteClusterByServer(t.Context(), newServer); err != nil {
					t.Fatal(err)
				}
			}
			h.waitLastError("")
			h.wantOneRecord(argoServer)
			if r := h.do("POST", "/v1/clusters", c2); r.Code != 201 {
				t.Errorf("c2 at the free server: %d %s", r.Code, r.Body)
			}
			if r := h.patchEndpoint("c1", map[string]any{}, h.do("GET", "/v1/clusters/c1", nil)); r.Code != 200 {
				t.Errorf("an empty change after the repair: %d %s", r.Code, r.Body)
			}
		})
	}
}
