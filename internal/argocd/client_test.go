package argocd_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

var ctx = context.Background()

func client(t *testing.T, token string) (*argocd.Client, *argocdfake.Server) {
	t.Helper()
	f := argocdfake.New("fake-token")
	t.Cleanup(f.Close)
	return argocd.New(adapter.ArgoCDInstance{Name: "a1", URL: f.URL(), Namespace: "argocd", Token: token}, http.DefaultClient), f
}

func app() api.Application {
	return api.Application{
		Metadata: api.ObjectMeta{Name: "c1-x", Namespace: "argocd", Labels: map[string]string{"k": "v"}},
		Spec: api.ApplicationSpec{
			Project:     "addons-c1",
			Destination: api.Destination{Name: "c1", Namespace: "x"},
			Source:      api.Source{RepoURL: "https://charts.example.com", Chart: "x", TargetRevision: "1.0.0", Helm: &api.Helm{ReleaseName: "x", ValuesObject: map[string]any{"a": float64(1)}}},
			SyncPolicy:  &api.SyncPolicy{Automated: &api.Automated{Prune: true, SelfHeal: true}},
		},
	}
}

func TestUpsertApplicationRoundTrip(t *testing.T) {
	c, _ := client(t, "fake-token")
	if _, err := c.UpsertApplication(ctx, app()); err != nil {
		t.Fatal(err)
	}
	got, err := c.GetApplication(ctx, "c1-x", "argocd", "addons-c1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Spec, app().Spec) {
		t.Errorf("spec = %+v", got.Spec)
	}
}

func TestGetMissingIsNotFound(t *testing.T) {
	c, _ := client(t, "fake-token")
	_, err := c.GetApplication(ctx, "nope", "argocd", "addons-c1")
	if !errors.Is(err, argocd.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	// A missing cluster is an empty list, not an error.
	if recs, err := c.ListClusters(ctx, "nope", ""); err != nil || len(recs) != 0 {
		t.Fatalf("clusters %+v err = %v", recs, err)
	}
}

func TestDeleteCascadeFlag(t *testing.T) {
	c, f := client(t, "fake-token")
	_, _ = c.UpsertApplication(ctx, app())
	if err := c.DeleteApplication(ctx, "c1-x", "argocd", "addons-c1", false); err != nil {
		t.Fatal(err)
	}
	if d := f.Deletes(); len(d) != 1 || d[0] != (argocdfake.Delete{Name: "c1-x", Cascade: false}) {
		t.Errorf("deletes = %+v", d)
	}
	if _, err := c.GetApplication(ctx, "c1-x", "argocd", "addons-c1"); !errors.Is(err, argocd.ErrNotFound) {
		t.Errorf("after delete: %v", err)
	}
}

func TestBearerTokenSent(t *testing.T) {
	c, _ := client(t, "wrong")
	if _, err := c.Version(ctx); !errors.Is(err, argocd.ErrUnauthorized) {
		t.Fatalf("err = %v", err)
	}
}

func TestUnavailableOn503(t *testing.T) {
	c, f := client(t, "fake-token")
	f.FailNext("/api/v1/applications", 503)
	_, err := c.UpsertApplication(ctx, app())
	if !errors.Is(err, argocd.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if _, err := c.UpsertApplication(ctx, app()); err != nil {
		t.Fatalf("second call: %v", err)
	}
}

func TestClusterListCreateDelete(t *testing.T) {
	c, f := client(t, "fake-token")
	cl := api.Cluster{Name: "c1", Server: "https://10.0.0.10:6443", Config: api.ClusterConfig{BearerToken: "tok", TLSClientConfig: api.TLSClientConfig{CAData: []byte("ca")}}}
	if _, err := c.CreateCluster(ctx, cl, false); err != nil {
		t.Fatal(err)
	}
	f.SetClusterInfo("c1", api.ClusterInfo{ServerVersion: "1.31", ConnectionState: api.ConnectionState{Status: "Successful"}})
	got, err := c.ListClusters(ctx, "c1", "")
	if err != nil || len(got) != 1 {
		t.Fatalf("clusters %+v err %v", got, err)
	}
	if got[0].Server != cl.Server || got[0].Info.ServerVersion != "1.31" {
		t.Errorf("cluster = %+v", got[0])
	}
	if got[0].Config.BearerToken != "" || got[0].Config.TLSClientConfig.CAData != nil {
		t.Errorf("list did not redact the login: %+v", got[0].Config)
	}
	if f.Clusters()[cl.Server].Config.BearerToken != "tok" {
		t.Error("fake did not keep the token")
	}
	// ArgoCD's name filter stops at the first match, so the name is
	// filtered here, not sent.
	if q := f.LastQuery("/api/v1/clusters"); q.Has("name") || q.Has("server") {
		t.Errorf("list query = %v", q)
	}
	if got, _ := c.ListClusters(ctx, "", cl.Server); len(got) != 1 || got[0].Name != "c1" {
		t.Errorf("by server = %+v", got)
	}
	// A create over an existing server with another spec needs upsert.
	cl2 := cl
	cl2.Config.BearerToken = "tok-2"
	if _, err := c.CreateCluster(ctx, cl2, false); err == nil {
		t.Error("create without upsert replaced a different record")
	}
	if _, err := c.CreateCluster(ctx, cl2, true); err != nil || f.Clusters()[cl.Server].Config.BearerToken != "tok-2" {
		t.Errorf("upsert: err %v record %+v", err, f.Clusters()[cl.Server])
	}
	if err := c.DeleteClusterByServer(ctx, cl.Server); err != nil {
		t.Fatal(err)
	}
	calls := f.ClusterCalls()
	if last := calls[len(calls)-1]; last != "DELETE /api/v1/clusters/https%3A%2F%2F10.0.0.10%3A6443" {
		t.Errorf("delete call = %q", last)
	}
	if got, _ := c.ListClusters(ctx, "c1", ""); len(got) != 0 {
		t.Errorf("after delete: %+v", got)
	}
}

func TestProjectsAndList(t *testing.T) {
	c, _ := client(t, "fake-token")
	p := api.AppProject{Metadata: api.ObjectMeta{Name: "addons-c1"}, Spec: api.AppProjectSpec{SourceRepos: []string{"https://charts.example.com"}, Destinations: []api.Destination{{Name: "c1", Namespace: "*"}}}}
	if _, err := c.UpsertProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, err := c.GetProject(ctx, "addons-c1")
	if err != nil || got.Spec.Destinations[0].Name != "c1" {
		t.Fatalf("project = %+v err %v", got, err)
	}
	_, _ = c.UpsertApplication(ctx, app())
	apps, err := c.ListApplications(ctx, "addons-c1")
	if err != nil || len(apps) != 1 {
		t.Fatalf("apps = %d err %v", len(apps), err)
	}
	if err := c.DeleteProject(ctx, "addons-c1"); err != nil {
		t.Fatal(err)
	}
}

// Real ArgoCD returns only the first record for ?name=, so ListClusters must
// filter names itself to see every record with one name.
func TestListClustersByNameFindsAll(t *testing.T) {
	c, f := client(t, "fake-token")
	for _, cl := range []api.Cluster{
		{Name: "c1", Server: "https://10.0.0.10:6443"},
		{Name: "c1", Server: "https://10.0.0.11:6443"},
		{Name: "c2", Server: "https://10.0.0.12:6443"},
	} {
		f.PutCluster(cl)
	}
	got, err := c.ListClusters(ctx, "c1", "")
	if err != nil || len(got) != 2 || got[0].Name != "c1" || got[1].Name != "c1" {
		t.Fatalf("records named c1 = %+v err %v, want 2", got, err)
	}
	// The server filter stays on the ArgoCD side: one record per server.
	if got, err := c.ListClusters(ctx, "", "https://10.0.0.11:6443"); err != nil || len(got) != 1 {
		t.Fatalf("by server = %+v err %v", got, err)
	}
	if q := f.LastQuery("/api/v1/clusters"); q.Get("server") != "https://10.0.0.11:6443" {
		t.Errorf("server query = %v", q)
	}
}

// ArgoCD's gateway reads a raw ':' in the id as a custom verb and answers a
// plain 404 without deleting. The client must escape ':' too.
func TestDeleteClusterEscapesColon(t *testing.T) {
	c, f := client(t, "fake-token")
	server := "https://10.0.0.10:6443"
	f.PutCluster(api.Cluster{Name: "c1", Server: server})
	req, _ := http.NewRequest(http.MethodDelete, f.URL()+"/api/v1/clusters/https:%2F%2F10.0.0.10:6443", nil)
	req.Header.Set("Authorization", "Bearer fake-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || len(f.Clusters()) != 1 {
		t.Fatalf("raw-colon delete = %d, records %v; want 404 and the record kept", resp.StatusCode, f.Clusters())
	}
	if err := c.DeleteClusterByServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	if len(f.Clusters()) != 0 {
		t.Fatalf("record not deleted: %v", f.Clusters())
	}
}

// A 504 with ArgoCD's JSON body on a cluster create means ArgoCD could not
// reach the target, not that ArgoCD is down.
func TestCreateClusterUnreachableTarget(t *testing.T) {
	c, f := client(t, "fake-token")
	f.UnreachableServer("https://10.255.255.1:6443")
	_, err := c.CreateCluster(ctx, api.Cluster{Name: "c1", Server: "https://10.255.255.1:6443"}, false)
	if !errors.Is(err, argocd.ErrTargetUnreachable) || errors.Is(err, argocd.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrTargetUnreachable and not ErrUnavailable", err)
	}
	if len(f.Clusters()) != 0 {
		t.Fatalf("a record was saved: %v", f.Clusters())
	}
	// A 504 without ArgoCD's body comes from a proxy: ArgoCD itself is not
	// reachable.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream request timeout", http.StatusGatewayTimeout)
	}))
	t.Cleanup(proxy.Close)
	pc := argocd.New(adapter.ArgoCDInstance{Name: "a1", URL: proxy.URL, Token: "fake-token"}, http.DefaultClient)
	_, err = pc.CreateCluster(ctx, api.Cluster{Name: "c1", Server: "https://10.0.0.10:6443"}, false)
	if !errors.Is(err, argocd.ErrUnavailable) || errors.Is(err, argocd.ErrTargetUnreachable) {
		t.Fatalf("proxy 504: err = %v, want ErrUnavailable", err)
	}
}

func TestManagedResourcesDecode(t *testing.T) {
	c, f := client(t, "fake-token")
	if _, err := c.UpsertApplication(ctx, app()); err != nil {
		t.Fatal(err)
	}
	items := []api.ResourceDiff{
		{Group: "apps", Kind: "Deployment", Namespace: "x", Name: "x",
			NormalizedLiveState: `{"spec":{"replicas":1}}`, PredictedLiveState: `{"spec":{"replicas":2}}`,
			TargetState: `{"spec":{"replicas":2}}`, LiveState: `{"spec":{"replicas":1}}`, Modified: true},
		// A missing live object has the JSON text "null" as its live state.
		{Kind: "ConfigMap", Namespace: "x", Name: "x-config", TargetState: `{"data":{}}`, LiveState: "null", NormalizedLiveState: "null", PredictedLiveState: `{"data":{}}`, Modified: true},
	}
	f.SetManagedResources("c1-x", items)
	got, err := c.ManagedResources(ctx, "c1-x", "argocd", "addons-c1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, items) {
		t.Errorf("items = %+v", got)
	}
	q := f.LastQuery("/api/v1/applications/c1-x/managed-resources")
	if q.Get("appNamespace") != "argocd" || q.Get("project") != "addons-c1" {
		t.Errorf("query = %v", q)
	}
	// Empty appNamespace and project are left out.
	if _, err := c.ManagedResources(ctx, "c1-x", "", ""); err != nil {
		t.Fatal(err)
	}
	if q := f.LastQuery("/api/v1/applications/c1-x/managed-resources"); q.Has("appNamespace") || q.Has("project") {
		t.Errorf("empty params sent: %v", q)
	}
	if _, err := c.ManagedResources(ctx, "nope", "argocd", "addons-c1"); !errors.Is(err, argocd.ErrNotFound) {
		t.Errorf("missing app: err = %v, want ErrNotFound", err)
	}
	// An app in another project is not found, as with GetApplication.
	if _, err := c.ManagedResources(ctx, "c1-x", "argocd", "addons-c2"); !errors.Is(err, argocd.ErrNotFound) {
		t.Errorf("other project: err = %v, want ErrNotFound", err)
	}
}

func TestConditionsDecode(t *testing.T) {
	c, f := client(t, "fake-token")
	if _, err := c.UpsertApplication(ctx, app()); err != nil {
		t.Fatal(err)
	}
	cs := []api.Condition{{Type: "SharedResourceWarning", Message: "Deployment/x is part of applications argocd/c1-x and other"}}
	f.SetConditions("c1-x", cs)
	// SetStatus keeps the conditions.
	f.SetStatus("c1-x", api.ApplicationStatus{Sync: api.SyncStatus{Status: "OutOfSync"}})
	got, err := c.GetApplication(ctx, "c1-x", "argocd", "addons-c1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Status.Conditions, cs) || got.Status.Sync.Status != "OutOfSync" {
		t.Errorf("status = %+v", got.Status)
	}
}

// Only ArgoCD's own 404 means that the project does not exist.
func TestFindProject(t *testing.T) {
	c, _ := client(t, "fake-token")
	if _, found, err := c.FindProject(ctx, "addons-c1"); found || err != nil {
		t.Errorf("missing: found %v err %v", found, err)
	}
	if _, err := c.UpsertProject(ctx, api.AppProject{Metadata: api.ObjectMeta{Name: "addons-c1"}}); err != nil {
		t.Fatal(err)
	}
	if p, found, err := c.FindProject(ctx, "addons-c1"); !found || err != nil || p.Metadata.Name != "addons-c1" {
		t.Errorf("there: %+v found %v err %v", p, found, err)
	}
	for _, body := range []string{"404 page not found", `{"message":"no route"}`, `{"message":"no route","code":404}`} {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, body, http.StatusNotFound) }))
		if _, found, err := argocd.New(adapter.ArgoCDInstance{URL: proxy.URL}, nil).FindProject(ctx, "addons-c1"); found || err == nil {
			t.Errorf("a proxy's 404 %s: found %v err %v, want an error", body, found, err)
		}
		proxy.Close()
	}
}
