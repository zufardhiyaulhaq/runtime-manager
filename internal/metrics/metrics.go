// Package metrics holds the Prometheus collectors.
package metrics

import "github.com/prometheus/client_golang/prometheus"

// M is the set of collectors.
type M struct {
	ReconcileDuration *prometheus.HistogramVec
	Operations        *prometheus.GaugeVec
	ArgoCDErrors      *prometheus.CounterVec
	// DeleteBreakerTripped is 1 while the delete breaker of an ArgoCD
	// instance is tripped, read from its row on each pass.
	DeleteBreakerTripped *prometheus.GaugeVec
	// ApplicationDeletes counts the Application deletes ArgoCD accepted.
	ApplicationDeletes *prometheus.CounterVec
	// OrphanApplications counts the Applications in addons projects that no
	// instance owns, by ArgoCD instance. Set in housekeeping.
	OrphanApplications *prometheus.GaugeVec
}

// New registers the collectors on reg.
func New(reg prometheus.Registerer) *M {
	m := &M{
		ReconcileDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "runtime_manager_reconcile_duration_seconds", Help: "Duration of one worker pass.",
			Buckets: prometheus.ExponentialBuckets(0.05, 2, 12),
		}, []string{"argocd"}),
		Operations: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "runtime_manager_operations", Help: "Operations by state.",
		}, []string{"state"}),
		ArgoCDErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "runtime_manager_argocd_errors_total", Help: "Failed ArgoCD API calls.",
		}, []string{"argocd"}),
		DeleteBreakerTripped: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "runtime_manager_delete_breaker_tripped", Help: "1 while the delete breaker of the ArgoCD instance is tripped.",
		}, []string{"argocd"}),
		ApplicationDeletes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "runtime_manager_application_deletes_total", Help: "Application deletes sent to ArgoCD, by cascade.",
		}, []string{"argocd", "cascade"}),
		OrphanApplications: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "runtime_manager_orphan_applications", Help: "Applications in addons projects that no instance owns.",
		}, []string{"argocd"}),
	}
	reg.MustRegister(m.ReconcileDuration, m.Operations, m.ArgoCDErrors, m.DeleteBreakerTripped, m.ApplicationDeletes, m.OrphanApplications)
	return m
}
