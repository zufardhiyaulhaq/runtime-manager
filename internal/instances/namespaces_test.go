package instances_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/nschart"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// addVersion adds an addon with one version from repo.
func addVersion(t *testing.T, st *store.Store, name, repo string) {
	t.Helper()
	err := st.InTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.CreateAddon(store.Addon{Name: name, TargetNamespace: name}); err != nil {
			return err
		}
		_, err := tx.CreateAddonVersion(store.AddonVersion{Addon: name, Version: "1.0.0", Status: "default",
			Artifact: store.Artifact{RepoURL: repo, Chart: name, TargetRevision: "1.0.0"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The project repos are the catalog repos and the namespace chart repo, once
// each and sorted, so the AppProject compares equal from pass to pass.
func TestProjectReposDedupSorted(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	addVersion(t, st, "b", "https://b.example.com")
	addVersion(t, st, "c", "https://charts.example.com")
	svc := &instances.Service{Store: st, NamespaceChart: nschart.Chart{RepoURL: "https://charts.example.com", Chart: "system-namespaces", TargetRevision: "0.1.0"}}

	got, err := svc.ProjectRepos(ctx)
	want := []string{"https://b.example.com", "https://charts.example.com"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ProjectRepos = %v, %v, want %v", got, err, want)
	}
	again, err := svc.ProjectRepos(ctx)
	if err != nil || !reflect.DeepEqual(again, got) {
		t.Errorf("second call = %v, %v, want %v", again, err, got)
	}

	svc.NamespaceChart.RepoURL = "https://a.example.com"
	got, err = svc.ProjectRepos(ctx)
	want = []string{"https://a.example.com", "https://b.example.com", "https://charts.example.com"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ProjectRepos = %v, %v, want %v", got, err, want)
	}
}

// With no NamespaceChart set, the built-in chart repo is in the list, also
// with an empty catalog.
func TestProjectReposDefaultChart(t *testing.T) {
	svc := &instances.Service{Store: storetest.New(t)}
	got, err := svc.ProjectRepos(context.Background())
	if want := []string{nschart.DefaultRepoURL}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ProjectRepos = %v, %v, want %v", got, err, want)
	}
}
