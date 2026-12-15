package api_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const (
	removedMsg = "the onboarding was removed; runtime-manager had made no ArgoCD record"
	leftMsg    = "; its login may have left ServiceAccount kube-system/argocd-manager, ClusterRoleBinding argocd-manager and a token Secret on the cluster: delete them there when no other login uses them"
	forgotMsg  = "; runtime-manager forgot the ArgoCD records of this onboarding when the url of ArgoCD instance a1 changed: look for a record c1 and a project addons-c1 in the old and in the new ArgoCD"
)

func notFoundMsg(server string) string {
	return "; found no ArgoCD record of c1 at " + server + ": check it, the ArgoCD token may not be allowed to read clusters"
}

// failedOnboard leaves c1 ONBOARDING on a1, with no ArgoCD record.
func failedOnboard(t *testing.T, strategy string) *harness {
	t.Helper()
	h := newHarness(t)
	h.seedArgoCD("a1")
	b := onboardAt(argoServer)
	b["labels"] = map[string]string{"env": "prod", "approval": "required"} // a gate for an offboard
	b["auth"] = map[string]any{"strategy": strategy}
	h.argo.RejectServer(argoServer)
	if r := h.do("POST", "/v1/clusters", b); r.Code != 502 && r.Code != 422 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.argo.AcceptServer(argoServer)
	if c := h.cluster("c1"); c.State != store.ClusterOnboarding {
		t.Fatalf("c1 is %s", c.State)
	}
	if c := h.cluster("c1"); !c.MadeNoRecord() {
		t.Fatalf("record_servers = %v, want none", c.RecordServers)
	}
	return h
}

// opEvents lists the event types of an Operation, oldest first.
func (h *harness) opEvents(id string) []string {
	h.t.Helper()
	var out string
	if err := h.store.Pool().QueryRow(h.t.Context(), `SELECT coalesce(string_agg(type, ' ' ORDER BY seq), '') FROM events WHERE subject_kind = 'operation' AND subject_key = $1`, id).Scan(&out); err != nil {
		h.t.Fatal(err)
	}
	return strings.Fields(out)
}

func (h *harness) deleteArgoCD(name string) resp {
	h.t.Helper()
	path := "/v1/argocd-instances/" + name
	return h.do("DELETE", path, nil, "If-Match", etag(h.do("GET", path, nil)))
}

// An onboarding that made no ArgoCD record ends in the DELETE itself. No
// reconciler runs here, and the state of ArgoCD does not matter.
func TestRemoveOnboardingWithoutRecord(t *testing.T) {
	for name, breakIt := range map[string]func(h *harness){
		"ArgoCD works":            func(*harness) {},
		"ArgoCD is down":          func(h *harness) { h.argo.Close() },
		"wrong url and no token":  func(h *harness) { h.moveArgoCD("a1", "https://argocd.example.com") },
		"the instance is drained": func(h *harness) { h.patchArgoCD("a1", map[string]any{"status": "draining"}) },
	} {
		for strategy, msg := range map[string]string{"serviceaccount-token": removedMsg + leftMsg, testMaterialStrategy: removedMsg} {
			t.Run(name+"/"+strategy, func(t *testing.T) {
				h := failedOnboard(t, strategy)
				breakIt(h)
				calls, _ := h.argo.Total()
				r := h.offboard("c1", "")
				id := h.offboardOp(r)
				if m := r.json(t); m["state"] != "SUCCEEDED" || m["kind"] != "offboard" || m["message"] != msg || m["finished_at"] == nil {
					t.Errorf("answer = %v, want SUCCEEDED %q", m, msg)
				}
				if op := h.op(id); op.State != store.OpSucceeded || op.Message != msg {
					t.Errorf("operation = %s %q", op.State, op.Message)
				}
				if c := h.cluster("c1"); c.State != store.ClusterOffboarded {
					t.Errorf("c1 is %s", c.State)
				}
				if n, _ := h.argo.Total(); n != calls {
					t.Errorf("%d requests to ArgoCD", n-calls)
				}
				if n := len(h.gate.seen()); n != 0 {
					t.Errorf("%d approval requests", n)
				}
				// The same rows as for an offboard that the reconciler ends.
				if ev := h.events("c1"); !slices.Equal(ev, []string{"cluster.offboarded"}) {
					t.Errorf("cluster events = %v", ev)
				}
				if ev := h.opEvents(id); !slices.Equal(ev, []string{"operation.running", "operation.succeeded"}) {
					t.Errorf("operation events = %v", ev)
				}
				if got := h.auditActions("cluster/c1"); !slices.Equal(got, []string{"offboard", "offboard-start", "onboard-start"}) {
					t.Errorf("audit = %v", got)
				}
				wantError(t, h.offboard("c1", ""), 409, "cluster c1 is OFFBOARDED; an offboard needs a READY or ONBOARDING cluster")
				if r := h.deleteArgoCD("a1"); r.Code != 204 {
					t.Errorf("delete a1: %d %s", r.Code, r.Body)
				}
			})
		}
	}
}

// The wrong instance or the wrong name blocks nothing: each 409 names the DELETE,
// and the name and the server are free after it.
func TestRemoveOnboardingFreesNameAndServer(t *testing.T) {
	const remove = "DELETE /v1/clusters/c1"
	for name, half := range map[string]func(*testing.T) *harness{"no record": func(t *testing.T) *harness { return failedOnboard(t, testMaterialStrategy) }, "a record": halfOnboard} {
		t.Run(name, func(t *testing.T) {
			h := half(t)
			h.seedArgoCD("a2")
			other := onboardAt(argoServer)
			other["argocd_instance"] = "a2"
			wantError(t, h.do("POST", "/v1/clusters", other), 409, "onboarding of cluster c1 on ArgoCD instance a1 is not finished", remove)
			wantError(t, h.deleteArgoCD("a1"), 409, "DELETE /v1/clusters/{c}", "not finished")
			if name == "a record" {
				c2 := onboardBodyAt("c2", argoServer)
				wantError(t, h.do("POST", "/v1/clusters", c2), 409, "already used by cluster c1", remove)
				wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 409, remove)
			}
			h.startReconciler(config.Reconcile{})
			h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
			h.checkOffboarded("c1")
			if r := h.deleteArgoCD("a1"); r.Code != 204 {
				t.Errorf("delete a1: %d %s", r.Code, r.Body)
			}
			if r := h.do("POST", "/v1/clusters", other); r.Code != 201 {
				t.Fatalf("onboard on a2: %d %s", r.Code, r.Body)
			}
			if c := h.cluster("c1"); c.State != store.ClusterReady || c.ArgoCDInstance != "a2" {
				t.Errorf("c1 is %s on %s", c.State, c.ArgoCDInstance)
			}
		})
	}
}

// With a record of ours, the reconciler removes it, our project, and what the
// login made on the cluster. No approval is asked.
func TestRemoveOnboardingWithRecord(t *testing.T) {
	for _, reach := range []bool{true, false} {
		t.Run(fmt.Sprintf("cluster reachable %v", reach), func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			b := onboardAt(argoServer)
			b["labels"] = map[string]string{"approval": "required"}
			if reach {
				if err := h.creds.Put(t.Context(), "db://kubeconfigs/c1", []byte("admin-kubeconfig")); err != nil {
					t.Fatal(err)
				}
				b["access"] = map[string]any{"kubeconfig_ref": "db://kubeconfigs/c1"}
			}
			h.argo.FailNext("POST /api/v1/projects", 500)
			wantError(t, h.do("POST", "/v1/clusters", b), 502, "project")
			h.wantRecordServers(argoServer)
			// The project of an earlier try.
			h.putProject(argoapi.AppProject{Metadata: argoapi.ObjectMeta{Name: "addons-c1", Labels: map[string]string{"runtime-manager.io/managed-by": "runtime-manager"}}})

			r := h.offboard("c1", "")
			id := h.offboardOp(r)
			if s := r.json(t)["state"]; s != "RUNNING" || h.cluster("c1").State != store.ClusterOffboarding {
				t.Errorf("operation %v, cluster %s, want RUNNING and OFFBOARDING", s, h.cluster("c1").State)
			}
			h.startReconciler(config.Reconcile{})
			op := h.waitOp(id, store.OpSucceeded)
			h.checkOffboarded("c1")
			want := "offboarded"
			if !reach {
				want += "; ServiceAccount kept: admin kubeconfig: inline access: send the kubeconfig in the request or set access.kubeconfig_ref; send access.kubeconfig"
			}
			if op.Message != want {
				t.Errorf("message = %q, want %q", op.Message, want)
			}
			if n := len(h.tokenSecrets(t)); (n == 0) != reach {
				t.Errorf("%d token Secrets on the cluster", n)
			}
			if n := len(h.gate.seen()); n != 0 {
				t.Errorf("%d approval requests", n)
			}
			if got := h.auditActions("cluster/c1"); !slices.Equal(got, []string{"offboard", "offboard-start", "onboard-start"}) {
				t.Errorf("audit = %v", got)
			}
		})
	}
}

// A record and a project of someone else with the same names stay.
func TestRemoveOnboardingKeepsForeignObjects(t *testing.T) {
	h := halfOnboard(t)
	h.argo.PutCluster(owned("c1", otherServer, nil))
	p := argoapi.AppProject{Metadata: argoapi.ObjectMeta{Name: "addons-c1", Labels: map[string]string{"team": "x"}}}
	h.putProject(p)
	h.startReconciler(config.Reconcile{})
	op := h.waitOp(h.offboardOp(h.offboard("c1", "uninstall")), store.OpSucceeded)
	for _, s := range []string{"the AppProject addons-c1 was kept", "kept the ArgoCD record(s) named c1 at " + otherServer} {
		if !strings.Contains(op.Message, s) {
			t.Errorf("message = %q, want %q", op.Message, s)
		}
	}
	h.recordKept("c1", otherServer)
	if got := h.argo.Projects()["addons-c1"]; !reflect.DeepEqual(got, p) {
		t.Errorf("project = %+v", got)
	}
	if c := h.cluster("c1"); c.State != store.ClusterOffboarded {
		t.Errorf("c1 is %s", c.State)
	}
}

// A DELETE never runs next to an onboard call.
func TestRemoveOnboardingWhileItRuns(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	entered, release := h.argo.HoldNextClusterCreate()
	defer release()
	onboard := async(func() resp { return h.do("POST", "/v1/clusters", onboardAt(argoServer)) })
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the create never came")
	}
	wantError(t, h.offboard("c1", ""), 409, "another operation is running on this cluster")
	release()
	if r := <-onboard; r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.ours(argoServer)
	if n := opsCount(h); n != 0 {
		t.Errorf("%d Operations", n)
	}
}

// A half-done onboarding can be in the wrong ArgoCD. Its offboard waits there, and
// the url is corrected. The right ArgoCD has a record of a team with the same name
// and server: it proves nothing, and it stays. The token is taken without it too.
func TestRemoveOnboardingWhileURLChanges(t *testing.T) {
	for _, server := range []string{argoServer, otherServer} {
		t.Run("the team's record at "+server, func(t *testing.T) {
			h, _, right := wrongArgoCD(t, server)
			h.argo.FailNext("POST /api/v1/projects", 500)
			wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 502, "project")
			id := h.offboardOp(h.offboard("c1", ""))
			h.correctURL(right)
			h.startReconciler(config.Reconcile{})
			op := h.waitOp(id, store.OpSucceeded)
			if !strings.Contains(op.Message, "kept the ArgoCD record(s) named c1 at "+server) || !strings.HasSuffix(op.Message, forgotMsg) {
				t.Errorf("message = %q", op.Message)
			}
			want := map[string]argoapi.Cluster{server: owned("c1", server, map[string]string{"env": "prod"})}
			if got := right.Clusters(); !reflect.DeepEqual(got, want) {
				t.Errorf("the team's record changed: %d records", len(got))
			}
		})
	}
}

// A change of the url empties the list of our records, also when it is only a new
// address of the same ArgoCD. So the DELETE does not say that there was no record.
func TestRemoveOnboardingAfterURLChange(t *testing.T) {
	removed := func(h *harness, want string) {
		h.t.Helper()
		if m := h.offboard("c1", "").json(h.t); m["state"] != "SUCCEEDED" || m["message"] != want {
			h.t.Errorf("answer = %v, want SUCCEEDED %q", m, want)
		}
	}
	// move gives a1 the url of another, empty ArgoCD.
	move := func(h *harness) *argocdfake.Server {
		h.t.Helper()
		right := argocdfake.New("argo-token")
		h.t.Cleanup(right.Close)
		right.RejectServer(otherServer)
		h.correctURL(right)
		return right
	}
	// failAgain sends the onboarding again, and it fails before it makes a record.
	failAgain := func(h *harness) {
		h.t.Helper()
		wantError(h.t, h.do("POST", "/v1/clusters", onboardAt(otherServer)), 502)
		if c := h.cluster("c1"); !c.MadeNoRecord() {
			h.t.Errorf("c1 is %s with record_servers %v", c.State, c.RecordServers)
		}
	}
	for name, again := range map[string]bool{"at once": false, "after one more try": true} {
		t.Run(name, func(t *testing.T) {
			h := halfOnboard(t)
			move(h)
			if again {
				failAgain(h)
			}
			removed(h, "the onboarding was removed"+leftMsg+forgotMsg)
			// The next onboarding with the name forgot nothing.
			failAgain(h)
			removed(h, removedMsg+leftMsg)
		})
	}
	t.Run("a new address of the same ArgoCD", func(t *testing.T) {
		h := halfOnboard(t)
		h.moveArgoCD("a1", newFront(t, h.argo.URL()).URL)
		removed(h, "the onboarding was removed"+leftMsg+forgotMsg)
	})
	// It made a record in the new ArgoCD after that. The one in the old ArgoCD can
	// still be there.
	t.Run("after a new record", func(t *testing.T) {
		h := halfOnboard(t)
		right := move(h)
		right.FailNext("POST /api/v1/projects", 500)
		wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 502, "project")
		h.startReconciler(config.Reconcile{})
		op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
		if !strings.HasSuffix(op.Message, forgotMsg) || len(right.Clusters()) != 0 {
			t.Errorf("message = %q, %d records", op.Message, len(right.Clusters()))
		}
	})
	t.Run("not after READY", func(t *testing.T) {
		h := halfOnboard(t)
		move(h)
		if r := h.do("POST", "/v1/clusters", onboardAt(argoServer)); r.Code != 201 {
			t.Fatalf("onboard: %d %s", r.Code, r.Body)
		}
		h.startReconciler(config.Reconcile{})
		op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
		if strings.Contains(op.Message, "forgot") {
			t.Errorf("message = %q", op.Message)
		}
	})
}

// The offboard of a cluster that was READY keeps its proof when the url changes,
// also when the name had a half-done onboarding before.
func TestURLChangeKeepsRecordsOfOffboard(t *testing.T) {
	h := halfOnboard(t)
	h.startReconciler(config.Reconcile{})
	h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	if r := h.do("POST", "/v1/clusters", onboardAt(argoServer)); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.moveArgoCD("a1", newFront(t, h.argo.URL()).URL) // no token: nothing runs
	id := h.offboardOp(h.offboard("c1", ""))
	h.moveArgoCD("a1", newFront(t, h.argo.URL()).URL)
	h.wantRecordServers(argoServer)
	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		t.Fatalf("token: %d %s", r.Code, r.Body)
	}
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
}

// The cluster is gone, so its uninstall hangs: ArgoCD cannot finish the cascade
// deletes. mode=orphan is the way out. Every answer on the way names it.
func TestOrphanAfterHangingUninstall(t *testing.T) {
	for _, tripped := range []bool{false, true} {
		t.Run(fmt.Sprintf("breaker tripped %v", tripped), func(t *testing.T) {
			h := newHarness(t)
			h.ready()
			h.cops.OperationTimeout = time.Second
			h.cascadeAddons("d1", "d2")
			h.startReconciler(config.Reconcile{OperationTimeout: time.Second})
			h.install("d1", true)
			h.install("d2", true)
			h.argo.SlowCascadeDelete()
			id := h.offboardOp(h.offboard("c1", "uninstall"))
			wantError(t, h.offboard("c1", "orphan"), 409, "an offboard with mode=uninstall is running (operation "+id+")",
				"reconcile.operation_timeout (1s)", "DELETE /v1/clusters/c1?mode=orphan")
			op := h.waitOp(id, store.OpFailed)
			for _, s := range []string{"timed out after 1s: waiting for ArgoCD to finish deleting c1-d1, c1-d2", "if the cluster does not exist any more", "DELETE /v1/clusters/c1?mode=orphan"} {
				if !strings.Contains(op.Message, s) {
					t.Errorf("message = %q, want %q", op.Message, s)
				}
			}
			if tripped {
				if err := h.store.TripDeleteBreaker(t.Context(), "a1", "tripped by the test"); err != nil {
					t.Fatal(err)
				}
			}
			n := len(h.argo.Deletes())
			op = h.waitOp(h.offboardOp(h.offboard("c1", "orphan")), store.OpSucceeded)
			h.checkOffboarded("c1")
			got := map[string]int{}
			for _, d := range h.argo.Deletes()[n:] {
				if got[d.Name]++; d.Cascade {
					t.Errorf("%s got a cascade delete", d.Name)
				}
			}
			if !reflect.DeepEqual(got, map[string]int{"c1-d1": 1, "c1-d2": 1}) {
				t.Errorf("deletes = %v, want one for each", got)
			}
			if a, _ := h.store.GetArgoCDInstance(t.Context(), "a1"); (a.DeleteBreakerTrippedAt != nil) != tripped {
				t.Errorf("breaker tripped at %v", a.DeleteBreakerTrippedAt)
			}
		})
	}
}

// The namespaces Application can hang too, when someone deleted it by hand.
func TestOrphanWithHangingNamespaces(t *testing.T) {
	h := newHarness(t)
	h.ready()
	now := time.Now().UTC().Truncate(time.Second)
	a := teamApp("c1-namespaces")
	a.Metadata.DeletionTimestamp = &now
	a.Metadata.Labels = map[string]string{"runtime-manager.io/managed-by": "runtime-manager"}
	a.Spec.Project = "addons-c1"
	id := h.offboardOp(h.offboard("c1", ""))
	h.argo.PutApp(a)
	h.startReconciler(config.Reconcile{})
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
}

// A list that shows no record of ours is no proof that there was none.
func TestOffboardNamesMissingRecord(t *testing.T) {
	t.Run("the token may not read clusters", func(t *testing.T) {
		h := newHarness(t)
		h.ready()
		storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, otherServer})
		h.argo.HideClusters(true)
		h.startReconciler(config.Reconcile{})
		op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
		if !strings.Contains(op.Message, notFoundMsg(argoServer)+notFoundMsg(otherServer)) {
			t.Errorf("message = %q", op.Message)
		}
	})
	t.Run("the create of the onboarding got lost", func(t *testing.T) {
		h := newHarness(t)
		h.seedArgoCD("a1")
		h.argo.LoseNextClusterCreateAndList(502)
		wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 502)
		h.wantRecordServers(argoServer)
		h.startReconciler(config.Reconcile{})
		op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
		if !strings.Contains(op.Message, notFoundMsg(argoServer)) {
			t.Errorf("message = %q", op.Message)
		}
	})
	// The delete worked, but the pass could not see it.
	t.Run("not when a list showed it before", func(t *testing.T) {
		h := newHarness(t)
		h.ready()
		h.argo.ForbidMissingClusterDelete()
		h.argo.RemoveBeforeDelete(argoServer)
		h.argo.Break("GET", "record:"+argoServer, 500, 13)
		h.startReconciler(config.Reconcile{})
		id := h.offboardOp(h.offboard("c1", ""))
		eventually(t, 5*time.Second, "the delete", func() bool { return len(h.clusterCall(deleteCall(argoServer))) > 0 })
		op := h.waitOp(id, store.OpSucceeded)
		h.checkOffboarded("c1")
		if strings.Contains(op.Message, "found no ArgoCD record") {
			t.Errorf("message = %q", op.Message)
		}
	})
}
