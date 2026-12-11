package argocdhelm

import (
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

func input() adapter.DriverInput {
	wave := 3
	return adapter.DriverInput{
		Cluster:      adapter.ClusterInfo{Name: "c1"},
		Instance:     "cm",
		Namespace:    "cert-manager",
		AppNamespace: "argocd",
		Version: adapter.AddonVersion{
			Addon: "cert-manager", Version: "1.0.0",
			Artifact: adapter.Artifact{RepoURL: "https://charts.example.com", Chart: "cert-manager", TargetRevision: "v1.0.0"},
			ArgoCD:   adapter.ArgoCDOptions{SyncOptions: []string{"ServerSideApply=true"}, IgnoreDifferences: []map[string]any{{"kind": "Secret"}}, SyncWave: &wave},
		},
		Values:     map[string]any{"replicas": 2},
		Generation: 7,
	}
}

func TestApplicationShape(t *testing.T) {
	d := New()
	if d.Type() != "argocd-helm" {
		t.Fatalf("type = %s", d.Type())
	}
	a, err := d.Application(input())
	if err != nil {
		t.Fatal(err)
	}
	m := a.Metadata
	if m.Name != "c1-cm" || m.Namespace != "argocd" {
		t.Errorf("meta = %+v", m)
	}
	for k, v := range map[string]string{"runtime-manager.io/managed-by": "runtime-manager", "runtime-manager.io/cluster": "c1", "runtime-manager.io/instance": "cm", "runtime-manager.io/addon": "cert-manager"} {
		if m.Labels[k] != v {
			t.Errorf("label %s = %q, want %q", k, m.Labels[k], v)
		}
	}
	if m.Annotations["runtime-manager.io/generation"] != "7" || m.Annotations["argocd.argoproj.io/sync-wave"] != "3" {
		t.Errorf("annotations = %v", m.Annotations)
	}
	s := a.Spec
	if s.Project != "addons-c1" || s.Destination.Name != "c1" || s.Destination.Server != "" || s.Destination.Namespace != "cert-manager" {
		t.Errorf("project/destination = %s %+v", s.Project, s.Destination)
	}
	if s.Source.RepoURL != "https://charts.example.com" || s.Source.Chart != "cert-manager" || s.Source.TargetRevision != "v1.0.0" {
		t.Errorf("source = %+v", s.Source)
	}
	if s.Source.Helm.ReleaseName != "cm" || s.Source.Helm.ValuesObject["replicas"] != 2 {
		t.Errorf("helm = %+v", s.Source.Helm)
	}
	if !s.SyncPolicy.Automated.Prune || !s.SyncPolicy.Automated.SelfHeal {
		t.Errorf("automated = %+v", s.SyncPolicy.Automated)
	}
	if strings.Join(s.SyncPolicy.SyncOptions, ",") != "ServerSideApply=true,CreateNamespace=true" {
		t.Errorf("syncOptions = %v", s.SyncPolicy.SyncOptions)
	}
}

func TestSyncOptionsNoDuplicate(t *testing.T) {
	in := input()
	in.Version.ArgoCD.SyncOptions = []string{"CreateNamespace=true"}
	a, _ := New().Application(in)
	if strings.Join(a.Spec.SyncPolicy.SyncOptions, ",") != "CreateNamespace=true" {
		t.Errorf("syncOptions = %v", a.Spec.SyncPolicy.SyncOptions)
	}
}

func TestNameTooLong(t *testing.T) {
	in := input()
	in.Cluster.Name = strings.Repeat("c", 40)
	in.Instance = strings.Repeat("i", 30)
	if _, err := New().Application(in); err == nil || !strings.Contains(err.Error(), "63") {
		t.Fatalf("err = %v", err)
	}
	if _, err := ApplicationName(strings.Repeat("c", 31), strings.Repeat("i", 31)); err != nil {
		t.Errorf("63 chars: %v", err)
	}
}

func TestIgnoreDifferencesKept(t *testing.T) {
	a, _ := New().Application(input())
	if len(a.Spec.IgnoreDifferences) != 1 || a.Spec.IgnoreDifferences[0]["kind"] != "Secret" {
		t.Errorf("ignoreDifferences = %v", a.Spec.IgnoreDifferences)
	}
}

func TestDriverReleaseName(t *testing.T) {
	in := input()
	in.ReleaseName = "legacy"
	a, err := New().Application(in)
	if err != nil {
		t.Fatal(err)
	}
	if a.Spec.Source.Helm.ReleaseName != "legacy" {
		t.Errorf("releaseName = %q, want legacy", a.Spec.Source.Helm.ReleaseName)
	}
	// The name and labels still use the instance name.
	if a.Metadata.Name != "c1-cm" || a.Metadata.Labels[LabelInstance] != "cm" {
		t.Errorf("meta = %+v", a.Metadata)
	}
	in.ReleaseName = ""
	if a, _ = New().Application(in); a.Spec.Source.Helm.ReleaseName != "cm" {
		t.Errorf("empty: releaseName = %q, want the instance name", a.Spec.Source.Helm.ReleaseName)
	}
}
