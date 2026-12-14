package api_test

import (
	"strings"
	"sync"
	"testing"

	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Two onboardings of one new name with different specs must not both run:
// each would delete the other's ArgoCD record. One wins, the other gets 409,
// and ArgoCD ends with the record the winner's row names.
func TestOnboardConcurrentDifferentSpecs(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	*h.beforeLogin = func() {
		first := false
		once.Do(func() { first = true })
		if first {
			close(entered)
			<-release
		}
	}
	a := onboardBody("c1", "a1")
	b := onboardBody("c1", "a1")
	b["argocd_endpoint"] = map[string]any{"server": newServer}
	var ra resp
	done := make(chan struct{})
	go func() { defer close(done); ra = h.do("POST", "/v1/clusters", a) }()
	<-entered
	rb := h.do("POST", "/v1/clusters", b)
	close(release)
	<-done

	ok := func(r resp) bool { return r.Code == 200 || r.Code == 201 }
	if ok(ra) == ok(rb) {
		t.Fatalf("want one success and one 409: a %d %s, b %d %s", ra.Code, ra.Body, rb.Code, rb.Body)
	}
	for _, r := range []resp{ra, rb} {
		if !ok(r) && r.Code != 409 {
			t.Errorf("loser: %d %s, want 409", r.Code, r.Body)
		}
	}
	row := h.do("GET", "/v1/clusters/c1", nil).json(t)
	server := row["argocd_endpoint"].(map[string]any)["server"]
	recs := h.argo.ClustersNamed("c1")
	if len(recs) != 1 || recs[0].Server != server || row["state"] != "READY" {
		t.Errorf("row server %v state %v, ArgoCD records %+v; want one record at the row's server", server, row["state"], recs)
	}
}

// A record with the cluster's name at another server, that this onboarding
// cannot prove is its own, is never deleted: 409 names it.
func TestOnboardForeignSameNameRecord409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	const foreign = "https://10.0.0.99:6443"
	h.argo.PutCluster(argoapi.Cluster{Name: "c1", Server: foreign})
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r.Code != 409 || !strings.Contains(r.Body.String(), "c1") || !strings.Contains(r.Body.String(), foreign) {
		t.Fatalf("onboard: %d %s, want 409 naming c1 and %s", r.Code, r.Body, foreign)
	}
	recs := h.argo.ClustersNamed("c1")
	if len(recs) != 1 || recs[0].Server != foreign {
		t.Errorf("records = %+v, want only the foreign one", recs)
	}
	for _, c := range h.argo.ClusterCalls() {
		if strings.HasPrefix(c, "DELETE ") || strings.HasPrefix(c, "POST ") {
			t.Errorf("onboarding sent %s", c)
		}
	}
}

// The record an earlier failed attempt of this onboarding left at server A
// is ours: a retry at server B deletes it.
func TestOnboardRetryDeletesEarlierAttempt(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.FailNext("POST /api/v1/projects", 500) // after the record at A was created
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 502 {
		t.Fatalf("first: %d %s", r.Code, r.Body)
	}
	if recs := h.argo.ClustersNamed("c1"); len(recs) != 1 || recs[0].Server != argoServer {
		t.Fatalf("after the failed attempt: %+v", recs)
	}
	b := onboardBody("c1", "a1")
	b["argocd_endpoint"] = map[string]any{"server": newServer}
	if r := h.do("POST", "/v1/clusters", b); r.Code != 201 {
		t.Fatalf("retry at B: %d %s", r.Code, r.Body)
	}
	if recs := h.argo.ClustersNamed("c1"); len(recs) != 1 || recs[0].Server != newServer {
		t.Errorf("records = %+v, want only %s", recs, newServer)
	}
}

// ArgoCD stores the server without a trailing '/'. Onboarding stores it the
// same way, so the cleanup never deletes the record it just wrote.
func TestOnboardTrailingSlash(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	b := onboardBody("c1", "a1")
	b["argocd_endpoint"] = map[string]any{"server": argoServer + "/"}
	r := h.do("POST", "/v1/clusters", b)
	if r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	if s := r.json(t)["argocd_endpoint"].(map[string]any)["server"]; s != argoServer {
		t.Errorf("row server = %v, want %s", s, argoServer)
	}
	if recs := h.argo.ClustersNamed("c1"); len(recs) != 1 || recs[0].Server != argoServer {
		t.Errorf("records = %+v", recs)
	}
	for _, c := range h.argo.ClusterCalls() {
		if strings.HasPrefix(c, "DELETE ") {
			t.Errorf("onboarding sent %s", c)
		}
	}
}

func TestEndpointTrailingSlash(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	r := h.patchEndpoint("c1", map[string]any{"server": newServer + "/"}, cur)
	if r.Code != 200 {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	if s := r.json(t)["cluster"].(map[string]any)["argocd_endpoint"].(map[string]any)["server"]; s != newServer {
		t.Errorf("row server = %v, want %s", s, newServer)
	}
	if recs := h.argo.ClustersNamed("c1"); len(recs) != 1 || recs[0].Server != newServer {
		t.Errorf("records = %+v, want only %s", recs, newServer)
	}
	for _, c := range h.argo.ClusterCalls() {
		if strings.HasPrefix(c, "DELETE ") && strings.Contains(c, "10.0.0.11") {
			t.Errorf("the new record was deleted: %s", c)
		}
	}
}
