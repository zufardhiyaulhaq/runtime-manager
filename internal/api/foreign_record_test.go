package api_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// teamServer has a record of another team that is also named c1.
const teamServer = "https://10.0.0.66:6443"

const foreignRecordMsg = "cluster record: another ArgoCD record named c1 is at " + teamServer + "; runtime-manager cannot prove that it made it, so it leaves it there; Applications that use the name can fail until one of them is gone; if nobody else uses that record, for example because an endpoint change that failed made it, delete it in ArgoCD by its server"

func (h *harness) wantRecordServers(want ...string) {
	h.t.Helper()
	if got := h.cluster("c1").RecordServers; !reflect.DeepEqual(got, want) {
		h.t.Errorf("record_servers = %v, want %v", got, want)
	}
}

// wantTeamRecord fails unless the team's record is as the team made it.
func (h *harness) wantTeamRecord(server string) {
	h.t.Helper()
	if got, want := h.argo.Clusters()[server], owned("c1", server, nil); !reflect.DeepEqual(got, want) {
		h.t.Errorf("the record at %s changed: there %v", server, got.Server != "")
	}
	if n := len(h.clusterCall(deleteCall(server))); n != 0 {
		h.t.Errorf("%d deletes sent for %s", n, server)
	}
}

// Every call that writes our record leaves the record of someone else with the
// same name, and says that it is there. The same call without that record
// clears the message.
func TestForeignRecordWithOurNameSurvives(t *testing.T) {
	for name, tc := range map[string]struct {
		onboard func(h *harness) resp
		call    func(h *harness, cur resp) resp
		server  string
	}{
		"rotate": {
			func(h *harness) resp {
				h.seedArgoCD("a1")
				return h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
			},
			func(h *harness, cur resp) resp {
				return h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(cur))
			}, argoServer},
		"auth change": {
			func(h *harness) resp { return endpointCluster(h.t, h, "c1") },
			func(h *harness, cur resp) resp {
				return h.put("/v1/clusters/c1/argocd-auth", map[string]any{"material": map[string]any{"token": "tok2"}}, cur)
			}, argoServer},
		"new CA": {
			func(h *harness) resp { return endpointCluster(h.t, h, "c1") },
			func(h *harness, cur resp) resp { return h.patchEndpoint("c1", map[string]any{"ca_data": caTwo}, cur) }, argoServer},
		"move": {
			func(h *harness) resp { return endpointCluster(h.t, h, "c1") },
			func(h *harness, cur resp) resp {
				return h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
			}, newServer},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			cur := tc.onboard(h)
			if cur.Code != 201 {
				t.Fatalf("onboard: %d %s", cur.Code, cur.Body)
			}
			h.wantRecordServers(argoServer)
			h.argo.PutCluster(owned("c1", teamServer, nil))
			r := tc.call(h, cur)
			if r.Code != 200 {
				t.Fatalf("call: %d %s", r.Code, r.Body)
			}
			h.wantTeamRecord(teamServer)
			if n := len(h.argo.ClustersNamed("c1")); n != 2 {
				t.Errorf("%d records of c1, want ours and the team's", n)
			}
			if got := h.cluster("c1").LastError; got != foreignRecordMsg {
				t.Errorf("last_error = %q", got)
			}
			h.wantRecordServers(tc.server)
			if n := h.count(`SELECT count(*) FROM operations WHERE state <> 'SUCCEEDED'`); n != 0 {
				t.Errorf("%d Operations are not SUCCEEDED", n)
			}

			if err := h.argoClient().DeleteClusterByServer(t.Context(), teamServer); err != nil {
				t.Fatal(err)
			}
			if r := tc.call(h, h.do("GET", "/v1/clusters/c1", nil)); r.Code != 200 {
				t.Fatalf("again: %d %s", r.Code, r.Body)
			}
			if got := h.cluster("c1").LastError; got != "" {
				t.Errorf("last_error after the team's record is gone = %q", got)
			}
		})
	}
}

// A record with our name at the target of a move is not replaced.
func TestEndpointForeignRecordAtTarget409(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.argo.PutCluster(owned("c1", newServer, nil))
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
	wantError(t, r, 409, newServer, "cannot prove", "delete it in ArgoCD")
	if strings.Contains(r.Body.String(), ":adopt") {
		t.Errorf("names :adopt, which answers 409 for an onboarded cluster: %s", r.Body)
	}
	if op := h.op(r.json(t)["operation_id"].(string)); op.State != store.OpFailed {
		t.Errorf("op = %+v", op)
	}
	h.wantTeamRecord(newServer)
	h.wantRecordServers(argoServer)
	if c := h.cluster("c1"); c.Endpoint.Server != argoServer || h.argo.Clusters()[argoServer].Config.BearerToken != "tok" {
		t.Errorf("the cluster moved to %s", c.Endpoint.Server)
	}
}

// An old record that cannot be deleted stays ours, so a later call deletes it.
// Until then no other cluster can have its server.
func TestMoveKeepsWhatItCouldNotDelete(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.argo.PutCluster(owned("c1", teamServer, nil))
	h.argo.FailClusterDelete(argoServer)
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
	wantError(t, r, 502, "old record at "+argoServer)
	h.wantRecordServers(newServer, argoServer)
	if got := h.cluster("c1").LastError; !strings.HasPrefix(got, "new endpoint is live") || !strings.Contains(got, "another ArgoCD record named c1 is at "+teamServer) {
		t.Errorf("last_error = %q, want both records", got)
	}
	other := onboardBody("c2", "a1")
	other["argocd_endpoint"] = map[string]any{"server": argoServer}
	wantError(t, h.do("POST", "/v1/clusters", other), 409, "already used by cluster c1")

	if r := h.patchEndpoint("c1", map[string]any{}, h.do("GET", "/v1/clusters/c1", nil)); r.Code != 200 {
		t.Fatalf("again: %d %s", r.Code, r.Body)
	}
	h.wantRecordServers(newServer)
	if _, ok := h.argo.Clusters()[argoServer]; ok {
		t.Error("our old record is still there")
	}
	h.wantTeamRecord(teamServer)
	if r := h.do("POST", "/v1/clusters", other); r.Code != 201 {
		t.Errorf("the old server after a clean move: %d %s", r.Code, r.Body)
	}
}

// The new server is saved before the create is sent. So after a crash, or an
// answer that got lost, the same call knows its own record.
func TestMoveAgainAfterACrash(t *testing.T) {
	for name, crash := range map[string]func(h *harness, cur resp){
		"before the create": func(h *harness, cur resp) {
			storetest.Exec(h.t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, newServer})
		},
		"after the create": func(h *harness, cur resp) {
			h.argo.LoseNextClusterCreateAnswerAndList(502, "bad gateway")
			wantError(h.t, h.patchEndpoint("c1", map[string]any{"server": newServer}, cur), 502)
			if n := len(h.argo.ClustersNamed("c1")); n != 2 {
				h.t.Fatalf("%d records, want 2", n)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			cur := endpointCluster(t, h, "c1")
			crash(h, cur)
			h.wantRecordServers(argoServer, newServer)
			if r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur); r.Code != 200 {
				t.Fatalf("again: %d %s", r.Code, r.Body)
			}
			h.wantRecordServers(newServer)
			if recs := h.argo.ClustersNamed("c1"); len(recs) != 1 || recs[0].Server != newServer {
				t.Errorf("%d records, want only the one at %s", len(recs), newServer)
			}
		})
	}
}

// ArgoCD is not asked to write when the new server cannot be saved, and the
// Operation ends.
func TestMoveSaveFailsSendsNothing(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	storetest.Exec(t, h.store, `CREATE FUNCTION rm_block_list() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'blocked by test'; END $$ LANGUAGE plpgsql`)
	storetest.Exec(t, h.store, `CREATE TRIGGER rm_block BEFORE UPDATE OF record_servers ON clusters FOR EACH ROW EXECUTE FUNCTION rm_block_list()`)
	before := h.upserts()
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
	if r.Code != 500 || h.upserts() != before {
		t.Errorf("%d %s, %d creates sent, want 500 and none", r.Code, r.Body, h.upserts()-before)
	}
	if n := h.count(`SELECT count(*) FROM operations WHERE state = 'RUNNING'`); n != 0 {
		t.Error("the Operation is still RUNNING")
	}
}

// An offboard deletes our records, also one that a move left, and no other.
func TestOffboardKeepsForeignRecord(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.argo.FailClusterDelete(argoServer)
	wantError(t, h.patchEndpoint("c1", map[string]any{"server": newServer}, cur), 502)
	h.argo.PutCluster(owned("c1", teamServer, nil))
	h.startReconciler(config.Reconcile{})
	op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	if want := "; kept the ArgoCD record(s) named c1 at " + teamServer + ": not made by runtime-manager"; !strings.Contains(op.Message, want) {
		t.Errorf("message = %q", op.Message)
	}
	h.wantTeamRecord(teamServer)
	if recs := h.argo.ClustersNamed("c1"); len(recs) != 1 {
		t.Errorf("%d records of c1, want only the team's", len(recs))
	}
	if c := h.cluster("c1"); strings.HasPrefix(c.LastError, "cluster record: ") {
		t.Errorf("last_error of the OFFBOARDED cluster = %q", c.LastError)
	}
}

// The servers of an OFFBOARDED cluster prove nothing for its next life.
func TestOnboardAfterOffboardForeignRecord409(t *testing.T) {
	h := newHarness(t)
	endpointCluster(t, h, "c1")
	h.startReconciler(config.Reconcile{})
	h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	h.argo.PutCluster(owned("c1", argoServer, map[string]string{"env": "prod"}))
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 409, "/v1/clusters/c1:adopt")
	if c := h.cluster("c1"); c.State != store.ClusterOffboarded {
		t.Errorf("the refused call left the cluster %s", c.State)
	}
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	if got := h.cluster("c1").RecordServers; len(got) != 0 {
		t.Errorf("record_servers of the adopted cluster = %v", got)
	}
}

// The hourly check finds such a record without a push, and forgets it when it
// is gone. The message gives way to every other error, and comes back after.
func TestForeignRecordMessageComesAndGoes(t *testing.T) {
	h := newHarness(t)
	endpointCluster(t, h, "c1")
	h.startReconciler(config.Reconcile{CredentialRefresh: time.Millisecond})
	shows := func(what, want string) {
		t.Helper()
		eventually(t, 10*time.Second, what, func() bool {
			return strings.HasPrefix(h.cluster("c1").LastError, want) && (want != "" || h.cluster("c1").LastError == "")
		})
	}
	h.passes(2)
	shows("no message", "")
	posts := h.upserts()
	h.argo.PutCluster(owned("c1", teamServer, nil))
	shows("the record", foreignRecordMsg)
	ours := h.argo.Projects()["addons-c1"]
	h.argo.PutProject(teamProject())
	shows("the project error", "project: ")
	h.argo.PutProject(ours)
	shows("the record again", foreignRecordMsg)
	storetest.Exec(t, h.store, `UPDATE clusters SET argocd_endpoint = argocd_endpoint - 'ca_data' || '{"ca_ref": "db://gone"}' WHERE name = 'c1'`)
	shows("the refresh error", "credential refresh: ")
	storetest.Exec(t, h.store, `UPDATE clusters SET argocd_endpoint = argocd_endpoint - 'ca_ref' WHERE name = 'c1'`)
	shows("the record after the refresh error", foreignRecordMsg)
	if err := h.argoClient().DeleteClusterByServer(t.Context(), teamServer); err != nil {
		t.Fatal(err)
	}
	shows("no message after it is gone", "")
	if n := h.upserts(); n != posts {
		t.Errorf("%d pushes, want none", n-posts)
	}
}

// The token of the ArgoCD instance loses its cluster permissions for a while:
// the list is empty and a create answers 403. After that every call works as
// before.
func TestPermissionsLostForAWhile(t *testing.T) {
	for name, tc := range map[string]struct {
		onboard func(h *harness) resp
		call    func(h *harness, cur resp) resp
		server  string
	}{
		"rotate": {
			func(h *harness) resp {
				h.seedArgoCD("a1")
				return h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
			},
			func(h *harness, cur resp) resp {
				return h.do("POST", "/v1/clusters/c1:rotate-token", rotateKubeconfig, "If-Match", etag(cur))
			}, argoServer},
		"move": {
			func(h *harness) resp { return endpointCluster(h.t, h, "c1") },
			func(h *harness, cur resp) resp {
				return h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
			}, newServer},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			cur := tc.onboard(h)
			before := h.argo.Clusters()
			h.argo.HideClusters(true)
			h.argo.FailNextWith("POST /api/v1/clusters", 403, 7)
			wantError(t, tc.call(h, cur), 502)
			h.wantRecordServers(argoServer)
			if !reflect.DeepEqual(h.argo.Clusters(), before) {
				t.Error("the record changed")
			}
			h.argo.HideClusters(false)
			if r := tc.call(h, cur); r.Code != 200 {
				t.Fatalf("with the permissions back: %d %s", r.Code, r.Body)
			}
			h.wantRecordServers(tc.server)
			if n := len(h.argo.ClustersNamed("c1")); n != 1 {
				t.Errorf("%d records, want 1", n)
			}
		})
	}
}

// A gated move runs the same check after the approval.
func TestGatedMoveForeignRecordAtTarget(t *testing.T) {
	h := gatedCluster(t)
	h.startReconciler(config.Reconcile{})
	op := h.requestEndpoint()
	h.argo.PutCluster(owned("c1", newServer, nil))
	h.decide(adapter.ApprovalApproved, "")
	done := h.waitOp(op.ID, store.OpFailed)
	if !strings.Contains(done.Message, "name already registered") || !strings.Contains(done.Message, newServer) || !strings.Contains(done.Message, "cannot prove") {
		t.Errorf("message = %q", done.Message)
	}
	h.wantTeamRecord(newServer)
	h.wantRecordServers(argoServer)
	if c := h.cluster("c1"); c.Endpoint.Server != argoServer {
		t.Errorf("the cluster moved to %s", c.Endpoint.Server)
	}
}
