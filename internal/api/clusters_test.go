package api_test

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestCredentialsNeverReturned(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	r := h.do("GET", "/v1/argocd-instances/a1", nil)
	if r.Code != 200 || strings.Contains(r.Body.String(), "argo-token") || r.json(t)["has_credentials"] != true {
		t.Fatalf("get: %d %s", r.Code, r.Body)
	}
	if strings.Contains(h.do("GET", "/v1/argocd-instances", nil).Body.String(), "argo-token") {
		t.Error("list holds the token")
	}
	if strings.Contains(h.do("GET", "/v1/audit", nil).Body.String(), "argo-token") {
		t.Error("audit holds the token")
	}
}

func TestCredentialsRejectedByArgoCD(t *testing.T) {
	h := newHarness(t)
	h.do("POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": h.argo.URL()})
	r := h.do("PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": "wrong"})
	if r.Code != 422 {
		t.Fatalf("code = %d %s", r.Code, r.Body)
	}
	var n int
	_ = h.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM credentials`).Scan(&n)
	if n != 0 {
		t.Errorf("credentials rows = %d, want 0", n)
	}
}

func TestOnboardHappyPath(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.do("POST", "/v1/addons", map[string]any{"name": "a", "target_namespace": "a"})
	h.do("POST", "/v1/addons/a/versions", map[string]any{"version": "1", "artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "a", "target_revision": "1"}})
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r.Code != 201 || r.json(t)["state"] != "READY" {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	recs := h.argo.ClustersNamed("c1")
	if len(recs) != 1 {
		t.Fatalf("argocd records = %+v", recs)
	}
	cl := recs[0]
	if cl.Server != "https://10.0.0.10:6443" || cl.Config.BearerToken != "jwt-1" || string(cl.Config.TLSClientConfig.CAData) != "cluster-ca" {
		t.Fatalf("argocd cluster = %+v", cl)
	}
	p, ok := h.argo.Projects()["addons-c1"]
	if !ok || len(p.Spec.Destinations) != 1 || p.Spec.Destinations[0].Name != "c1" || p.Spec.Destinations[0].Server != "" ||
		len(p.Spec.SourceRepos) != 1 || p.Spec.SourceRepos[0] != "https://charts.example.com" {
		t.Fatalf("project = %+v", p)
	}
	if r := h.do("GET", "/v1/clusters/c1", nil); r.Code != 200 || r.json(t)["argocd_instance"] != "a1" {
		t.Fatalf("get: %d %s", r.Code, r.Body)
	}
}

func TestOnboardIdempotent(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 200 {
		t.Fatalf("second onboard: %d %s", r.Code, r.Body)
	}
	secs, _ := h.kube.CoreV1().Secrets("kube-system").List(context.Background(), metav1.ListOptions{})
	if len(secs.Items) != 1 || len(h.argo.Clusters()) != 1 || len(h.argo.Projects()) != 1 {
		t.Errorf("secrets %d clusters %d projects %d", len(secs.Items), len(h.argo.Clusters()), len(h.argo.Projects()))
	}
	diff := onboardBody("c1", "a1")
	diff["labels"] = map[string]string{"env": "stg"}
	if r := h.do("POST", "/v1/clusters", diff); r.Code != 409 {
		t.Errorf("changed request on READY: %d, want 409", r.Code)
	}
}

func TestOnboardResumesAfterFailure(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.FailNext("POST /api/v1/clusters", 503)
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r.Code != 502 {
		t.Fatalf("first: %d %s", r.Code, r.Body)
	}
	if r := h.do("GET", "/v1/clusters/c1", nil); r.json(t)["state"] != "ONBOARDING" {
		t.Fatalf("after failure: %s", r.Body)
	}
	r = h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r.Code != 201 || r.json(t)["state"] != "READY" {
		t.Fatalf("retry: %d %s", r.Code, r.Body)
	}
	secs, _ := h.kube.CoreV1().Secrets("kube-system").List(context.Background(), metav1.ListOptions{})
	recs := h.argo.ClustersNamed("c1")
	if len(secs.Items) != 1 || len(recs) != 1 || recs[0].Config.BearerToken != "jwt-1" {
		t.Errorf("secrets %d records %+v", len(secs.Items), recs)
	}
}

func TestOnboardRefusesDraining409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.do("PATCH", "/v1/argocd-instances/a1", map[string]any{"status": "draining"}, "If-Match", etag(h.do("GET", "/v1/argocd-instances/a1", nil)))
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 409 {
		t.Fatalf("code = %d %s", r.Code, r.Body)
	}
}

func TestOnboardOtherArgoCD409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.seedArgoCD("a2")
	h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a2")); r.Code != 409 {
		t.Fatalf("code = %d %s", r.Code, r.Body)
	}
}

func TestOnboardUnknownStrategy422(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	b := onboardBody("c1", "a1")
	b["auth"] = map[string]any{"strategy": "client-cert"}
	if r := h.do("POST", "/v1/clusters", b); r.Code != 422 {
		t.Fatalf("code = %d %s", r.Code, r.Body)
	}
}

func TestOnboardNeverStoresKubeconfig(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	rows, err := h.store.Pool().Query(context.Background(), `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema()`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	for _, tbl := range tables {
		var dump string
		if err := h.store.Pool().QueryRow(context.Background(), `SELECT coalesce(string_agg(t::text, ' '), '') FROM `+tbl+` t`).Scan(&dump); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(dump, "SENTINEL-KUBECONFIG") || strings.Contains(dump, "U0VOVElORUwtS1VCRUNPTkZJRw") {
			t.Errorf("table %s holds the kubeconfig", tbl)
		}
	}
}

// With an empty catalog the project still accepts the namespace chart repo.
func TestOnboardProjectHasNamespaceChartRepo(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	p, ok := h.argo.Projects()["addons-c1"]
	if !ok || len(p.Spec.SourceRepos) != 1 || p.Spec.SourceRepos[0] != "https://charts.example.com" {
		t.Errorf("project = %+v, want the namespace chart repo", p)
	}
}
