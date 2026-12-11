// Package argocdhelm is the argocd-helm Driver: one Helm chart from an HTTP or
// OCI repo, as one ArgoCD Application with auto-sync.
package argocdhelm

import (
	"fmt"
	"strconv"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Label and annotation keys on every Application.
const (
	LabelManagedBy       = "runtime-manager.io/managed-by"
	LabelCluster         = "runtime-manager.io/cluster"
	LabelInstance        = "runtime-manager.io/instance"
	LabelAddon           = "runtime-manager.io/addon"
	AnnotationGeneration = "runtime-manager.io/generation"
)

type driver struct{}

// New returns the driver.
func New() adapter.Driver { return driver{} }

func (driver) Type() string { return "argocd-helm" }

// ApplicationName is "<cluster>-<instance>"; ArgoCD label tracking limits it to 63.
func ApplicationName(cluster, instance string) (string, error) {
	n := cluster + "-" + instance
	if len(n) > 63 {
		return "", fmt.Errorf("application name %q is %d characters; the limit is 63", n, len(n))
	}
	return n, nil
}

// Application builds the Application. It always targets the cluster by name,
// so an endpoint change never touches an Application.
func (driver) Application(in adapter.DriverInput) (argocd.Application, error) {
	name, err := ApplicationName(in.Cluster.Name, in.Instance)
	if err != nil {
		return argocd.Application{}, err
	}
	ann := map[string]string{AnnotationGeneration: strconv.FormatInt(in.Generation, 10)}
	if w := in.Version.ArgoCD.SyncWave; w != nil {
		ann["argocd.argoproj.io/sync-wave"] = strconv.Itoa(*w)
	}
	release := in.ReleaseName
	if release == "" {
		release = in.Instance
	}
	opts := append([]string(nil), in.Version.ArgoCD.SyncOptions...)
	if !contains(opts, "CreateNamespace=true") {
		opts = append(opts, "CreateNamespace=true")
	}
	return argocd.Application{
		Metadata: argocd.ObjectMeta{
			Name:      name,
			Namespace: in.AppNamespace,
			Labels: map[string]string{
				LabelManagedBy: "runtime-manager", LabelCluster: in.Cluster.Name,
				LabelInstance: in.Instance, LabelAddon: in.Version.Addon,
			},
			Annotations: ann,
		},
		Spec: argocd.ApplicationSpec{
			Project:     "addons-" + in.Cluster.Name,
			Destination: argocd.Destination{Name: in.Cluster.Name, Namespace: in.Namespace},
			Source: argocd.Source{
				RepoURL: in.Version.Artifact.RepoURL, Chart: in.Version.Artifact.Chart, TargetRevision: in.Version.Artifact.TargetRevision,
				Helm: &argocd.Helm{ReleaseName: release, ValuesObject: in.Values},
			},
			SyncPolicy:        &argocd.SyncPolicy{Automated: &argocd.Automated{Prune: true, SelfHeal: true}, SyncOptions: opts},
			IgnoreDifferences: in.Version.ArgoCD.IgnoreDifferences,
		},
	}, nil
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
