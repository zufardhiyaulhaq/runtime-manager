package argocd_test

import (
	"context"
	"errors"
	"net/http"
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
	if _, err := c.GetCluster(ctx, "nope"); !errors.Is(err, argocd.ErrNotFound) {
		t.Fatalf("cluster err = %v", err)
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

func TestClusterByName(t *testing.T) {
	c, f := client(t, "fake-token")
	cl := api.Cluster{Name: "c1", Server: "https://10.0.0.10:6443", Config: api.ClusterConfig{BearerToken: "tok", TLSClientConfig: api.TLSClientConfig{CAData: []byte("ca")}}}
	if _, err := c.UpsertCluster(ctx, cl); err != nil {
		t.Fatal(err)
	}
	f.SetClusterInfo("c1", api.ClusterInfo{ServerVersion: "1.31", ConnectionState: api.ConnectionState{Status: "Successful"}})
	got, err := c.GetCluster(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Server != cl.Server || got.Info.ServerVersion != "1.31" {
		t.Errorf("cluster = %+v", got)
	}
	if f.Clusters()["c1"].Config.BearerToken != "tok" {
		t.Error("fake did not keep the token")
	}
	if f.LastQuery("/api/v1/clusters/c1").Get("id.type") != "name" {
		t.Error("GetCluster did not send id.type=name")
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
