// Package metrics holds the Prometheus collectors.
package metrics

import "github.com/prometheus/client_golang/prometheus"

// M is the set of collectors.
type M struct {
	ReconcileDuration *prometheus.HistogramVec
	Operations        *prometheus.GaugeVec
	ArgoCDErrors      *prometheus.CounterVec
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
	}
	reg.MustRegister(m.ReconcileDuration, m.Operations, m.ArgoCDErrors)
	return m
}
