package reconcile_test

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

func TestStripTracking(t *testing.T) {
	obj := map[string]any{
		"metadata": map[string]any{
			"name":        "legacy",
			"annotations": map[string]any{"argocd.argoproj.io/tracking-id": "x:apps/Deployment:demo/legacy"},
			"labels":      map[string]any{"app.kubernetes.io/instance": "legacy", "app": "legacy"},
		},
		"spec": map[string]any{"replicas": 1.0},
	}
	reconcile.StripTracking(obj)
	want := map[string]any{
		"metadata": map[string]any{"name": "legacy", "labels": map[string]any{"app": "legacy"}},
		"spec":     map[string]any{"replicas": 1.0},
	}
	if !reflect.DeepEqual(obj, want) {
		t.Errorf("got %v\nwant %v", obj, want)
	}
	// An object with no metadata, or metadata of another shape, is left alone.
	for _, o := range []map[string]any{{"kind": "x"}, {"metadata": "x"}} {
		reconcile.StripTracking(o)
	}
}

// state builds a Deployment state as ArgoCD sends it: a JSON string.
func state(replicas int, tracking, instanceLabel string) string {
	s := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"legacy","namespace":"demo"`
	if tracking != "" {
		s += `,"annotations":{"argocd.argoproj.io/tracking-id":"` + tracking + `"}`
	}
	if instanceLabel != "" {
		s += `,"labels":{"app.kubernetes.io/instance":"` + instanceLabel + `"}`
	}
	return s + `},"spec":{"replicas":` + strconv.Itoa(replicas) + `,"template":{"spec":{"containers":[{"name":"c","image":"img:1"}]}}}}`
}

func deploy(live, predicted string) api.ResourceDiff {
	return api.ResourceDiff{Group: "apps", Kind: "Deployment", Namespace: "demo", Name: "legacy",
		LiveState: live, NormalizedLiveState: live, PredictedLiveState: predicted}
}

func TestResourceDiffs(t *testing.T) {
	img2 := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"legacy","namespace":"demo"},"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"c","image":"img:2"}]}}}}`
	labelKey := `{"metadata":{"name":"r","labels":{"app.kubernetes.io/name":"a"}}}`
	labelKey2 := `{"metadata":{"name":"r","labels":{"app.kubernetes.io/name":"b"}}}`
	for _, tc := range []struct {
		name  string
		items []api.ResourceDiff
		want  []string
	}{
		{"same", []api.ResourceDiff{deploy(state(1, "", ""), state(1, "", ""))}, nil},
		{"tracking only", []api.ResourceDiff{deploy(state(1, "old:apps/Deployment:demo/legacy", "old"), state(1, "c1-legacy:apps/Deployment:demo/legacy", ""))}, nil},
		{"replicas", []api.ResourceDiff{deploy(state(1, "", ""), state(2, "", ""))}, []string{"Deployment/demo/legacy: spec.replicas"}},
		{"array item", []api.ResourceDiff{deploy(state(1, "", ""), img2)}, []string{"Deployment/demo/legacy: spec.template.spec.containers[0].image"}},
		{"dotted key", []api.ResourceDiff{{Kind: "ClusterRole", Name: "r", LiveState: labelKey, NormalizedLiveState: labelKey, PredictedLiveState: labelKey2}},
			[]string{`ClusterRole/r: metadata.labels["app.kubernetes.io/name"]`}},
		{"missing live", []api.ResourceDiff{deploy("null", state(1, "", ""))}, []string{"Deployment/demo/legacy: missing"}},
		{"missing normalized", []api.ResourceDiff{{Kind: "Deployment", Namespace: "demo", Name: "legacy", LiveState: state(1, "", ""), NormalizedLiveState: "null", PredictedLiveState: state(1, "", "")}},
			[]string{"Deployment/demo/legacy: missing"}},
		{"not in chart", []api.ResourceDiff{deploy(state(1, "", ""), "null")}, []string{"Deployment/demo/legacy: not in the chart"}},
		{"unreadable", []api.ResourceDiff{deploy(state(1, "", ""), "{")}, []string{"Deployment/demo/legacy: cannot read the state"}},
		{"both absent", []api.ResourceDiff{deploy("null", "null")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reconcile.ResourceDiffs(tc.items); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The order is stable whatever order ArgoCD sends the items in.
func TestResourceDiffsSorted(t *testing.T) {
	a := deploy(state(1, "", ""), state(2, "", ""))
	b := a
	b.Name = "alpha"
	got := reconcile.ResourceDiffs([]api.ResourceDiff{a, b})
	want := []string{"Deployment/demo/alpha: spec.replicas", "Deployment/demo/legacy: spec.replicas"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A re-import that lands after a pass read the row and the Operation, and
// before the clean step, wins: the stale step turns no auto-sync on.
func TestAdoptStaleStepDoesNotTurnAutoSyncOn(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	req := instances.ImportRequest{Addon: "a", Version: "1.0.0", Namespace: "demo"}
	imp, _, err := e.svc.Import(bg, admin, "c1", "legacy", req, nil)
	if err != nil {
		t.Fatal(err)
	}
	op, err := e.svc.Adopt(bg, admin, "c1", "legacy", imp.RV, instances.AdoptRequest{})
	if err != nil {
		t.Fatal(err)
	}
	row, err := e.store.GetInstance(bg, "c1", "legacy")
	if err != nil {
		t.Fatal(err)
	}
	cl, err := e.store.GetCluster(bg, "c1")
	if err != nil {
		t.Fatal(err)
	}
	ai, err := e.deps.Registry.Get(bg, "a1")
	if err != nil {
		t.Fatal(err)
	}
	c := e.deps.NewArgoCD(ai)
	m := reconcile.New(e.deps)
	if err := m.AdoptStep(bg, c, ai, cl, row, op); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.app("c1-legacy"); !ok {
		t.Fatal("no Application after the first step")
	}
	e.healthy("c1-legacy")
	if _, _, err := e.svc.Import(bg, admin, "c1", "legacy", req, &row.RV); err != nil {
		t.Fatal(err)
	}
	if err := m.AdoptStep(bg, c, ai, cl, row, op); err != nil {
		t.Fatal(err)
	}
	a, _ := e.app("c1-legacy")
	if a.Spec.SyncPolicy != nil && a.Spec.SyncPolicy.Automated != nil {
		t.Error("a stale step turned auto-sync on")
	}
	if got, _ := e.store.GetInstance(bg, "c1", "legacy"); got.ManagementMode != "IMPORTED" {
		t.Errorf("mode = %s", got.ManagementMode)
	}
	if got := e.op(op.ID); got.State != store.OpSuperseded {
		t.Errorf("operation = %+v", got)
	}
}

// adoptEnv is a READY cluster with an IMPORTED instance legacy and a
// RUNNING adopt for it.
func adoptEnv(t *testing.T) (*env, *reconcile.Manager, *argocd.Client, adapter.ArgoCDInstance, store.Cluster, store.Instance, *store.Operation) {
	t.Helper()
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	imp, _, err := e.svc.Import(bg, admin, "c1", "legacy", instances.ImportRequest{Addon: "a", Version: "1.0.0", Namespace: "demo"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	op, err := e.svc.Adopt(bg, admin, "c1", "legacy", imp.RV, instances.AdoptRequest{})
	if err != nil {
		t.Fatal(err)
	}
	row, err := e.store.GetInstance(bg, "c1", "legacy")
	if err != nil {
		t.Fatal(err)
	}
	cl, err := e.store.GetCluster(bg, "c1")
	if err != nil {
		t.Fatal(err)
	}
	ai, err := e.deps.Registry.Get(bg, "a1")
	if err != nil {
		t.Fatal(err)
	}
	return e, reconcile.New(e.deps), e.deps.NewArgoCD(ai), ai, cl, row, op
}

// The pass that writes the Application never judges a status: ArgoCD has not
// compared what it just got.
func TestAdoptWritePassNeverAdopts(t *testing.T) {
	e, m, c, ai, cl, row, op := adoptEnv(t)
	if err := m.AdoptStep(bg, c, ai, cl, row, op); err != nil {
		t.Fatal(err)
	}
	// Someone changed the Application outside the source, and ArgoCD shows
	// a clean comparison of today's source and destination.
	a, _ := e.app("c1-legacy")
	a.Spec.SyncPolicy.SyncOptions = append(a.Spec.SyncPolicy.SyncOptions, "Replace=true")
	a.Status = api.ApplicationStatus{Sync: api.SyncStatus{Status: "Synced", ComparedTo: api.ComparedTo{Source: a.Spec.Source, Destination: a.Spec.Destination}}}
	e.argo.PutApp(a)
	if err := m.AdoptStep(bg, c, ai, cl, row, op); err != nil {
		t.Fatal(err)
	}
	got, _ := e.app("c1-legacy")
	if contains(got.Spec.SyncPolicy.SyncOptions, "Replace=true") {
		t.Fatal("the step did not write the Application back")
	}
	if got.Spec.SyncPolicy.Automated != nil || e.op(op.ID).State != store.OpRunning {
		t.Fatalf("adopted in the pass that wrote the Application: %+v", e.op(op.ID))
	}
	if msg := e.op(op.ID).Message; msg != "waiting for ArgoCD to compare" {
		t.Errorf("message = %q", msg)
	}
	// The next pass writes nothing and may judge the comparison.
	if err := m.AdoptStep(bg, c, ai, cl, row, op); err != nil {
		t.Fatal(err)
	}
	if got := e.op(op.ID); got.State != store.OpSucceeded {
		t.Errorf("operation = %+v", got)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// A SharedResourceWarning is accounted for only when every live object is
// tracked by our Application or by one the operator says they removed.
func TestSharedAccounted(t *testing.T) {
	own := []string{"c1-legacy", "argocd_c1-legacy"}
	tracked := func(app string) api.ResourceDiff {
		return deploy(state(1, app+":apps/Deployment:demo/legacy", ""), state(1, "c1-legacy:apps/Deployment:demo/legacy", ""))
	}
	svc := func(app string) api.ResourceDiff {
		s := `{"apiVersion":"v1","kind":"Service","metadata":{"name":"legacy","namespace":"demo","annotations":{"argocd.argoproj.io/tracking-id":"` + app + `:/Service:demo/legacy"}}}`
		return api.ResourceDiff{Kind: "Service", Namespace: "demo", Name: "legacy", LiveState: s, NormalizedLiveState: s, PredictedLiveState: s}
	}
	normalizedOnly := tracked("old")
	normalizedOnly.LiveState = ""
	for _, tc := range []struct {
		name  string
		items []api.ResourceDiff
		prev  []string
		want  bool
	}{
		{"every object by a previous app", []api.ResourceDiff{tracked("old"), svc("old")}, []string{"old"}, true},
		{"our app and a previous app", []api.ResourceDiff{tracked("c1-legacy"), svc("old")}, []string{"old"}, true},
		{"2 previous apps", []api.ResourceDiff{tracked("old"), svc("older")}, []string{"old", "older"}, true},
		{"namespaced app part", []api.ResourceDiff{tracked("apps_old")}, []string{"apps_old"}, true},
		{"our app in namespaced form", []api.ResourceDiff{tracked("argocd_c1-legacy"), svc("old")}, []string{"old"}, true},
		{"no live object is skipped", []api.ResourceDiff{tracked("old"), deploy("null", state(1, "", ""))}, []string{"old"}, true},
		{"normalized state when liveState is absent", []api.ResourceDiff{normalizedOnly}, []string{"old"}, true},
		{"an undeclared app", []api.ResourceDiff{tracked("old"), svc("other")}, []string{"old"}, false},
		{"name only matches with the namespace", []api.ResourceDiff{tracked("apps_old")}, []string{"old"}, false},
		{"no tracking-id", []api.ResourceDiff{tracked("old"), deploy(state(1, "", "old"), state(1, "", ""))}, []string{"old"}, false},
		{"unreadable live state", []api.ResourceDiff{deploy("{", state(1, "", ""))}, []string{"old"}, false},
		{"no live object at all", []api.ResourceDiff{deploy("null", state(1, "", ""))}, []string{"old"}, false},
		{"no items", nil, []string{"old"}, false},
		{"no previous list", []api.ResourceDiff{tracked("old")}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reconcile.SharedAccounted(tc.items, own, tc.prev); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
