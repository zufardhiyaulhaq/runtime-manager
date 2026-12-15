package api_test

import (
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const inClusterServer = "https://kubernetes.default.svc"

// putRow inserts a runtime-manager cluster row without ArgoCD calls. An
// ONBOARDING row is one whose onboarding made its ArgoCD record.
func (h *harness) putRow(name, instance, server, state string) {
	h.t.Helper()
	err := h.store.InTx(h.t.Context(), func(tx *store.Tx) error {
		_, err := tx.UpsertCluster(store.Cluster{Name: name, ArgoCDInstance: instance, Endpoint: adapter.Endpoint{Server: server},
			AuthStrategy: "external", State: state})
		return err
	})
	if err == nil && state == store.ClusterOnboarding {
		err = h.store.SetRecordServers(h.t.Context(), h.cluster(name), []string{strings.TrimRight(server, "/")})
	}
	if err != nil {
		h.t.Fatal(err)
	}
}

// unmanaged lists the unmanaged records of an instance by name.
func (h *harness) unmanaged(instance string) map[string]map[string]any {
	h.t.Helper()
	r := h.as("viewer-token", "GET", "/v1/argocd-instances/"+instance+"/unmanaged-clusters", nil)
	if r.Code != 200 {
		h.t.Fatalf("unmanaged: %d %s", r.Code, r.Body)
	}
	out := map[string]map[string]any{}
	prev := ""
	for _, it := range r.json(h.t)["items"].([]any) {
		m := it.(map[string]any)
		name := m["name"].(string)
		if name < prev {
			h.t.Errorf("list is not sorted by name: %s after %s", name, prev)
		}
		prev = name
		out[name+"@"+m["server"].(string)] = m
	}
	return out
}

func rec(name, server string) argoapi.Cluster {
	return argoapi.Cluster{Name: name, Server: server,
		Info: argoapi.ClusterInfo{ServerVersion: "1.30", ConnectionState: argoapi.ConnectionState{Status: "Successful"}}}
}

func TestUnmanagedListsRecordsWithNoRow(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(rec("zeta", "https://10.0.0.2:6443"))
	h.argo.PutCluster(rec("alpha", "https://10.0.0.1:6443"))
	got := h.unmanaged("a1")
	a := got["alpha@https://10.0.0.1:6443"]
	if len(got) != 2 || a == nil {
		t.Fatalf("got %v", got)
	}
	if a["adoptable"] != true || a["reason"] != nil && a["reason"] != "" {
		t.Errorf("alpha = %v, want adoptable with no reason", a)
	}
	if a["server_version"] != "1.30" || a["connection_state"] != "Successful" {
		t.Errorf("alpha info = %v", a)
	}
}

func TestUnmanagedHidesLiveClusterOfThisInstance(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	for i, st := range []string{store.ClusterOnboarding, store.ClusterReady, store.ClusterOffboarding} {
		name := "live" + string(rune('a'+i))
		h.putRow(name, "a1", "https://10.0.1."+string(rune('1'+i))+":6443", st)
		h.argo.PutCluster(rec(name, "https://10.0.1."+string(rune('1'+i))+":6443"))
	}
	if got := h.unmanaged("a1"); len(got) != 0 {
		t.Errorf("live clusters listed: %v", got)
	}
}

func TestUnmanagedListsReleasedCluster(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.putRow("gone", "a1", "https://10.0.0.5:6443", store.ClusterOffboarded)
	h.argo.PutCluster(rec("gone", "https://10.0.0.5:6443"))
	got := h.unmanaged("a1")["gone@https://10.0.0.5:6443"]
	if got == nil || got["adoptable"] != true {
		t.Errorf("gone = %v, want listed and adoptable", got)
	}
}

func TestUnmanagedTwoRecordsOneName(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(rec("dup", "https://10.0.0.1:6443"))
	h.argo.PutCluster(rec("dup", "https://10.0.0.2:6443"))
	got := h.unmanaged("a1")
	if len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	for k, m := range got {
		if m["adoptable"] != false || m["reason"] != "ArgoCD has 2 records named dup" {
			t.Errorf("%s = %v", k, m)
		}
	}
}

func TestUnmanagedServerUsedByAnotherCluster(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.putRow("other", "a1", "https://10.0.0.9:6443", store.ClusterReady)
	// ArgoCD stores the server without a trailing slash; the row has one.
	h.putRow("slash", "a1", "https://10.0.0.8:6443/", store.ClusterOnboarding)
	h.argo.PutCluster(rec("fresh", "https://10.0.0.9:6443"))
	h.argo.PutCluster(rec("fresh2", "https://10.0.0.8:6443"))
	got := h.unmanaged("a1")
	for _, k := range []string{"fresh@https://10.0.0.9:6443", "fresh2@https://10.0.0.8:6443"} {
		if got[k]["adoptable"] != false {
			t.Errorf("%s = %v, want not adoptable", k, got[k])
		}
	}
	if r := got["fresh@https://10.0.0.9:6443"]["reason"].(string); !strings.Contains(r, "other") || !strings.Contains(r, "https://10.0.0.9:6443") {
		t.Errorf("reason %q does not name the cluster and server", r)
	}
	if r := got["fresh2@https://10.0.0.8:6443"]["reason"].(string); !strings.Contains(r, "slash") {
		t.Errorf("reason %q does not name the cluster", r)
	}
}

func TestUnmanagedServerUsedByOffboardedClusterIsFree(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.putRow("old", "a1", "https://10.0.0.9:6443", store.ClusterOffboarded)
	h.argo.PutCluster(rec("fresh", "https://10.0.0.9:6443"))
	if got := h.unmanaged("a1")["fresh@https://10.0.0.9:6443"]; got["adoptable"] != true {
		t.Errorf("fresh = %v, want adoptable", got)
	}
}

func TestUnmanagedNameUsedByAnotherInstance(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.seedArgoCD("a2")
	h.putRow("shared", "a2", "https://10.0.0.7:6443", store.ClusterReady)
	h.argo.PutCluster(rec("shared", "https://10.0.0.3:6443"))
	got := h.unmanaged("a1")["shared@https://10.0.0.3:6443"]
	if got == nil || got["adoptable"] != false {
		t.Fatalf("shared = %v, want listed and not adoptable", got)
	}
	if r := got["reason"].(string); !strings.Contains(r, "a2") {
		t.Errorf("reason %q does not name the other instance", r)
	}
}

func TestUnmanagedInClusterServerIsPerInstance(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.seedArgoCD("a2")
	h.putRow("a1-self", "a1", inClusterServer, store.ClusterReady)
	h.argo.PutCluster(rec("in-cluster", inClusterServer))
	if got := h.unmanaged("a2")["in-cluster@"+inClusterServer]; got == nil || got["adoptable"] != true {
		t.Errorf("a2 in-cluster = %v, want adoptable: the address means another cluster in each instance", got)
	}
	got := h.unmanaged("a1")["in-cluster@"+inClusterServer]
	if got == nil || got["adoptable"] != false || !strings.Contains(got["reason"].(string), "a1-self") {
		t.Errorf("a1 in-cluster = %v, want not adoptable, naming a1-self", got)
	}
}

func TestUnmanagedInClusterRecordIsAdoptable(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(rec("in-cluster", inClusterServer))
	if got := h.unmanaged("a1")["in-cluster@"+inClusterServer]; got == nil || got["adoptable"] != true {
		t.Errorf("in-cluster = %v, want adoptable", got)
	}
}

func TestUnmanagedBadName(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(rec("Bad_Name", "https://10.0.0.1:6443"))
	h.argo.PutCluster(rec(strings.Repeat("a", 64), "https://10.0.0.2:6443"))
	got := h.unmanaged("a1")
	if len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	for k, m := range got {
		if m["adoptable"] != false || !strings.Contains(m["reason"].(string), "DNS label") {
			t.Errorf("%s = %v, want not adoptable, reason about the name rules", k, m)
		}
	}
}

func TestUnmanagedNeverReturnsLoginOrLabels(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	c := rec("c1", "https://10.0.0.1:6443")
	c.Labels = map[string]string{"env": "prod", "team": "SENTINEL-LABEL"}
	c.Config.BearerToken = "SENTINEL-TOKEN"
	h.argo.PutCluster(c)
	r := h.as("viewer-token", "GET", "/v1/argocd-instances/a1/unmanaged-clusters", nil)
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	for _, s := range []string{"SENTINEL", "config", "labels", "bearer"} {
		if strings.Contains(strings.ToLower(r.Body.String()), strings.ToLower(s)) {
			t.Errorf("body holds %q: %s", s, r.Body)
		}
	}
}

func TestUnmanagedUnknownInstance404(t *testing.T) {
	h := newHarness(t)
	if r := h.as("viewer-token", "GET", "/v1/argocd-instances/nope/unmanaged-clusters", nil); r.Code != 404 {
		t.Errorf("code = %d %s, want 404", r.Code, r.Body)
	}
}

func TestUnmanagedArgoCDFailureIsBadGateway(t *testing.T) {
	for _, code := range []int{401, 503} {
		h := newHarness(t)
		h.seedArgoCD("a1")
		h.argo.PutCluster(rec("c1", "https://10.0.0.1:6443"))
		h.argo.FailNext("/api/v1/clusters", code)
		if r := h.as("viewer-token", "GET", "/v1/argocd-instances/a1/unmanaged-clusters", nil); r.Code != 502 {
			t.Errorf("ArgoCD %d: code = %d %s, want 502", code, r.Code, r.Body)
		}
	}
}

func TestUnmanagedNeedsAuth(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	if r := h.as("", "GET", "/v1/argocd-instances/a1/unmanaged-clusters", nil); r.Code != 401 {
		t.Errorf("no token: %d, want 401", r.Code)
	}
}

func TestUnmanagedReadsClustersOnce(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	for i := 0; i < 30; i++ {
		h.argo.PutCluster(rec("c"+string(rune('a'+i%26))+string(rune('a'+i/26)), "https://10.0.2."+string(rune('0'+i%10))+string(rune('0'+i/10))+":6443"))
	}
	before := len(h.argo.ClusterCalls())
	h.unmanaged("a1")
	if n := len(h.argo.ClusterCalls()) - before; n != 1 {
		t.Errorf("ArgoCD cluster calls = %d, want 1", n)
	}
}
