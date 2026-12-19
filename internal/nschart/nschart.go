// Package nschart holds the built-in reference to the system-namespaces Helm
// chart. The server writes one Application per cluster from this chart to
// create the namespaces it keeps. This package imports nothing from this
// repo, so config and catalog can both use it.
package nschart

const (
	// AddonName is the name of the chart and of the reserved addon.
	AddonName = "system-namespaces"
	// Version is the chart version this release ships. Bump it together
	// with charts/system-namespaces/Chart.yaml; a test checks that they match.
	Version = "0.1.0"
	// DefaultRepoURL is the public Helm repo of runtime-manager.
	DefaultRepoURL = "https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases"
)

// Chart is a Helm chart reference: a repo, a chart name and a version.
type Chart struct {
	RepoURL        string
	Chart          string
	TargetRevision string
}

// Default returns the built-in reference.
func Default() Chart {
	return Chart{RepoURL: DefaultRepoURL, Chart: AddonName, TargetRevision: Version}
}
