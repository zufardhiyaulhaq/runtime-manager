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
	// EventDeliveriesPending counts the events each sink still has to
	// get. Set by every delivery pass.
	EventDeliveriesPending *prometheus.GaugeVec
	// EventDeliveriesDead counts the deliveries that ended DEAD.
	EventDeliveriesDead *prometheus.CounterVec
	// LoginsTotal counts the finished browser logins by result, "ok" or
	// "failed".
	LoginsTotal *prometheus.CounterVec
	// SessionsActive is the number of live login sessions. Only the leader
	// sets it, every minute.
	SessionsActive prometheus.Gauge
	// OIDCReady is 1 once discovery of the identity provider works on this
	// replica, else 0.
	OIDCReady prometheus.Gauge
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
		EventDeliveriesPending: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "runtime_manager_event_deliveries_pending", Help: "Events a sink still has to get.",
		}, []string{"sink"}),
		EventDeliveriesDead: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "runtime_manager_event_deliveries_dead_total", Help: "Event deliveries that ended DEAD after 24 hours of failures.",
		}, []string{"sink"}),
		LoginsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "runtime_manager_logins_total", Help: "Finished browser logins, by result.",
		}, []string{"result"}),
		SessionsActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "runtime_manager_sessions_active", Help: "Live login sessions. Only the leader reports a value.",
		}),
		OIDCReady: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "runtime_manager_oidc_ready", Help: "1 once discovery of the identity provider works on this replica.",
		}),
	}
	// Both results show from the start, at 0.
	m.LoginsTotal.WithLabelValues("ok")
	m.LoginsTotal.WithLabelValues("failed")
	reg.MustRegister(m.ReconcileDuration, m.Operations, m.ArgoCDErrors, m.DeleteBreakerTripped, m.ApplicationDeletes, m.OrphanApplications,
		m.EventDeliveriesPending, m.EventDeliveriesDead, m.LoginsTotal, m.SessionsActive, m.OIDCReady)
	return m
}

// Login counts a finished browser login (login.LoginMetrics).
func (m *M) Login(ok bool) {
	result := "failed"
	if ok {
		result = "ok"
	}
	m.LoginsTotal.WithLabelValues(result).Inc()
}
