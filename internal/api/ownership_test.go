package api_test

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const foreignProject409 = "ArgoCD already has a project addons-c1 that runtime-manager did not make (no label runtime-manager.io/managed-by=runtime-manager); rename or delete it first, or add the label if it is runtime-manager's"

// teamProject is a project addons-c1 that a team made.
func teamProject() argoapi.AppProject {
	return argoapi.AppProject{Metadata: argoapi.ObjectMeta{Name: "addons-c1", Labels: map[string]string{"team": "x"}},
		Spec: argoapi.AppProjectSpec{Description: "a team's", SourceRepos: []string{"*"}, Destinations: []argoapi.Destination{{Name: "*", Namespace: "team"}}}}
}

func teamApp(name string) argoapi.Application {
	return argoapi.Application{Metadata: argoapi.ObjectMeta{Name: name, Namespace: "argocd"}, Spec: argoapi.ApplicationSpec{Project: "addons-c1"}}
}

// projectKept fails unless project addons-c1 is exactly p.
func (h *harness) projectKept(p argoapi.AppProject) {
	h.t.Helper()
	if got := h.argo.Projects()["addons-c1"]; !reflect.DeepEqual(got, p) {
		h.t.Errorf("project = %+v, want it unchanged", got)
	}
}

// setAppLabel adds or removes runtime-manager's label on an Application.
func (h *harness) setAppLabel(name string, on bool) {
	a := h.argo.Apps()[name]
	a.Metadata.Labels = maps.Clone(a.Metadata.Labels)
	if a.Metadata.Labels == nil {
		a.Metadata.Labels = map[string]string{}
	}
	delete(a.Metadata.Labels, onboard.LabelManagedBy)
	if on {
		a.Metadata.Labels[onboard.LabelManagedBy] = onboard.ManagedBy
	}
	h.argo.PutApp(a)
}

// Onboard refuses a project it did not make before it stores or makes
// anything: no row, no ArgoCD record, no ServiceAccount.
func TestOnboardForeignProject409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.putProject(teamProject())
	for range 2 {
		wantError(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")), 409, foreignProject409)
	}
	h.projectKept(teamProject())
	h.nothingStored("c1")
	h.noClusterWrite()
	if _, err := h.kube.CoreV1().ServiceAccounts("kube-system").Get(t.Context(), "argocd-manager", metav1.GetOptions{}); err == nil {
		t.Error("a ServiceAccount was made on the cluster")
	}
	h.argo.RemoveProject("addons-c1")
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Errorf("after the project is gone: %d %s", r.Code, r.Body)
	}
}

// A project that cannot be read is not a missing one.
func TestOnboardProjectLookupFails502(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	for _, code := range []int{403, 404, 503} {
		h.argo.FailNext("GET /api/v1/projects/", code)
		wantError(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")), 502, "ArgoCD project")
	}
	h.nothingStored("c1")
	h.noClusterWrite()
	if len(h.argo.Projects()) != 0 {
		t.Error("a project was made")
	}
}

// A project that a team makes while the call runs is not replaced either. The
// same call finishes the onboarding when the project is gone.
func TestOnboardForeignProjectDuringTheCall(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	*h.beforeLogin = func() { h.putProject(teamProject()) }
	wantError(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")), 409, foreignProject409)
	h.projectKept(teamProject())
	if c := h.cluster("c1"); c.State != store.ClusterOnboarding {
		t.Errorf("cluster = %s", c.State)
	}
	*h.beforeLogin = nil
	wantError(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")), 409, foreignProject409)
	h.projectKept(teamProject())
	h.argo.RemoveProject("addons-c1")
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("retry: %d %s", r.Code, r.Body)
	}
	h.ours(argoServer)
}

// The same for an adopt: a project made after its first check is not changed.
func TestAdoptForeignProjectDuringTheCall(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	h.argo.PutProjectAfterRead(teamProject())
	for range 2 {
		wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 409, foreignProject409)
		h.projectKept(teamProject())
	}
	if c := h.cluster("c1"); c.State != store.ClusterOnboarding || c.Origin != store.OriginAdopted {
		t.Errorf("cluster = %s %s", c.State, c.Origin)
	}
	h.argo.RemoveProject("addons-c1")
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 || r.json(t)["state"] != "READY" {
		t.Fatalf("retry: %d %s", r.Code, r.Body)
	}
	if p := h.argo.Projects()["addons-c1"]; !onboard.ManagedByUs(p.Metadata) {
		t.Errorf("project = %+v", p)
	}
	h.noClusterWrite()
	h.recordKept("c1", ownerServer)
}

// A retry of an onboarding that stopped after it made the project goes on
// with that project.
func TestOnboardResumesWithOwnProject(t *testing.T) {
	h := newHarness(t)
	h.ready()
	storetest.Exec(t, h.store, `UPDATE clusters SET state = 'ONBOARDING', record_servers = ARRAY[$1] WHERE name = 'c1'`, argoServer)
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("retry: %d %s", r.Code, r.Body)
	}
	if p := h.argo.Projects()["addons-c1"]; !onboard.ManagedByUs(p.Metadata) {
		t.Errorf("project = %+v", p)
	}
}

// The same call on a READY cluster does not read the project.
func TestOnboardReadyIgnoresProject(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.putProject(teamProject())
	calls := h.argo.Calls("GET /api/v1/projects/addons-c1")
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 200 {
		t.Errorf("same call on a READY cluster: %d %s", r.Code, r.Body)
	}
	if n := h.argo.Calls("GET /api/v1/projects/addons-c1") - calls; n != 0 {
		t.Errorf("%d project reads, want none", n)
	}
	h.projectKept(teamProject())
}

// An offboard keeps a project without our label, and every Application in it
// without our label, also one with the name of an instance. It says so.
func TestOffboardKeepsForeignProject(t *testing.T) {
	for _, mode := range []string{"orphan", "uninstall"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			h.ready()
			h.startReconciler(config.Reconcile{})
			h.install("a", true)
			h.install("b", false)
			h.putProject(teamProject())
			h.argo.PutApp(teamApp("c1-b")) // the team's own, with the name of an instance
			h.argo.PutApp(teamApp("other"))
			eventually(t, 10*time.Second, "the project error", func() bool { return strings.HasPrefix(h.cluster("c1").LastError, "project: ") })
			op := h.waitOp(h.offboardOp(h.offboard("c1", mode)), store.OpSucceeded)
			if !strings.HasPrefix(op.Message, "offboarded; the AppProject addons-c1 was kept: it has no runtime-manager label; ServiceAccount kept: ") {
				t.Errorf("message = %q", op.Message)
			}
			h.projectKept(teamProject())
			if got := slices.Sorted(maps.Keys(h.argo.Apps())); !reflect.DeepEqual(got, []string{"c1-b", "other"}) {
				t.Errorf("applications = %v, want the team's 2", got)
			}
			if d := h.argo.Deletes(); !reflect.DeepEqual(d, []argocdfake.Delete{{Name: "c1-a", Cascade: mode == "uninstall"}}) {
				t.Errorf("deletes = %v", d)
			}
			if c := h.cluster("c1"); c.State != store.ClusterOffboarded || len(h.argo.ClustersNamed("c1")) != 0 {
				t.Errorf("cluster %s, records %v", c.State, h.argo.ClustersNamed("c1"))
			} else if c.LastError != "" {
				t.Errorf("last_error of the OFFBOARDED cluster = %q", c.LastError)
			}
		})
	}
}

// onboardedAndAdopted runs f on a READY c1 of each origin.
func onboardedAndAdopted(t *testing.T, f func(t *testing.T, h *harness)) {
	t.Run("onboarded", func(t *testing.T) {
		h := newHarness(t)
		h.ready()
		f(t, h)
	})
	t.Run("adopted", func(t *testing.T) { f(t, adopted(t, map[string]string{"env": "prod"})) })
}

// In a project of ours, an Application without our label holds up the offboard
// and is never deleted, also one with the name of an instance. In uninstall
// mode the addon it depends on stays too: b depends on a. The message names it
// and says how to go on. After that the offboard finishes in the right order.
func TestOffboardWaitsForUnlabelledApplication(t *testing.T) {
	del := func(name string, cascade bool) argocdfake.Delete {
		return argocdfake.Delete{Name: name, Cascade: cascade}
	}
	for _, tc := range []struct {
		name, mode     string
		solve          func(h *harness)
		waiting, after []argocdfake.Delete
	}{
		{"uninstall, labelled again", "uninstall", func(h *harness) { h.setAppLabel("c1-b", true) },
			nil, []argocdfake.Delete{del("c1-b", true), del("c1-a", true)}},
		{"uninstall, gone", "uninstall", func(h *harness) { h.argo.RemoveApp("c1-b") },
			nil, []argocdfake.Delete{del("c1-a", true)}},
		{"orphan, labelled again", "orphan", func(h *harness) { h.setAppLabel("c1-b", true) },
			[]argocdfake.Delete{del("c1-a", false)}, []argocdfake.Delete{del("c1-a", false), del("c1-b", false)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onboardedAndAdopted(t, func(t *testing.T, h *harness) {
				h.startReconciler(config.Reconcile{})
				h.install("a", true)
				h.install("b", false)
				h.setAppLabel("c1-b", false)
				h.argo.PutApp(teamApp("c1-namespaces"))
				id := h.offboardOp(h.offboard("c1", tc.mode))
				h.passes(3)
				if msg := h.op(id).Message; !strings.Contains(msg, "c1-b, c1-namespaces") || !strings.Contains(msg, "runtime-manager.io/managed-by=runtime-manager") {
					t.Errorf("message = %q, want the 2 Applications and the label", msg)
				}
				if d := h.argo.Deletes(); !reflect.DeepEqual(d, tc.waiting) {
					t.Errorf("deletes while waiting = %v, want %v", d, tc.waiting)
				}
				if _, ok := h.argo.Projects()["addons-c1"]; !ok || h.op(id).State != store.OpRunning {
					t.Errorf("project exists %v, operation %s", ok, h.op(id).State)
				}
				tc.solve(h)
				h.argo.RemoveApp("c1-namespaces")
				h.waitOp(id, store.OpSucceeded)
				if d := h.argo.Deletes(); !reflect.DeepEqual(d, tc.after) {
					t.Errorf("deletes = %v, want %v", d, tc.after)
				}
				if _, ok := h.argo.Projects()["addons-c1"]; ok || len(h.argo.Apps()) != 0 {
					t.Errorf("project exists %v, applications %v", ok, h.argo.Apps())
				}
			})
		})
	}
}

// mode=uninstall never removes the objects of an IMPORTED addon: another tool
// still owns them. Its Application goes without cascade.
func TestOffboardUninstallKeepsImported(t *testing.T) {
	onboardedAndAdopted(t, func(t *testing.T, h *harness) {
		op := startAdopt(h, "legacy", map[string]any{"replicas": 1})
		h.startReconciler(config.Reconcile{})
		h.appCreated("c1-legacy")
		h.install("a", true)
		if o := h.op(op.ID); o.State != store.OpRunning || h.instance("legacy").ManagementMode != "IMPORTED" {
			t.Fatalf("adopt = %+v", o)
		}
		h.waitOp(h.offboardOp(h.offboard("c1", "uninstall")), store.OpSucceeded)
		got := map[string]bool{}
		for _, d := range h.argo.Deletes() {
			got[d.Name] = d.Cascade
		}
		if want := map[string]bool{"c1-a": true, "c1-legacy": false}; !reflect.DeepEqual(got, want) {
			t.Errorf("cascade by Application = %v, want %v", got, want)
		}
	})
}
