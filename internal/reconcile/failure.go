package reconcile

import (
	"errors"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
)

// A call to ArgoCD can fail in 3 ways, and each one stops as little as it can:
//
//   - The whole ArgoCD (workerWide): there is no answer from ArgoCD, or it
//     refuses the token. No answer in time on a call in which ArgoCD can wait
//     for a cluster is only this when ArgoCD also does not answer the next read
//     (see targetCall). The pass ends, every instance is UNKNOWN, and the
//     worker backs off.
//   - One cluster (clusterError): ArgoCD itself failed (argocd.ErrServer) on a
//     call about a cluster as a whole. Only the instances of that cluster are
//     UNKNOWN. Their Operations do not time out on it. Only an offboard does,
//     and only while ArgoCD works for another cluster.
//   - One object (every other error): ArgoCD refused or failed on one
//     Application, for example because it cannot reach the cluster. It shows on
//     that instance, and its Operation times out.

// clusterError is a failure of ArgoCD itself on a call about one cluster as a
// whole: its project, its Application list or its cluster record.
type clusterError struct{ err error }

func (e clusterError) Error() string { return e.err.Error() }
func (e clusterError) Unwrap() error { return e.err }

// aboutCluster marks the error of a call about a cluster as a whole.
func aboutCluster(err error) error {
	if errors.Is(err, argocd.ErrServer) {
		return clusterError{err}
	}
	return err
}

func isClusterError(err error) bool {
	var e clusterError
	return errors.As(err, &e)
}

// errEveryCluster is a pass in which every cluster ended with a clusterError.
// Then the problem is ArgoCD, not the clusters.
var errEveryCluster = errors.New("ArgoCD failed for every cluster")

// workerWide reports an error that stops the whole worker: ArgoCD cannot be
// reached, it refuses the token itself (401), or it failed for every cluster.
// A 403 or 400, and ArgoCD's own 5xx, are about one cluster or object.
func workerWide(err error) bool {
	if errors.Is(err, errEveryCluster) {
		return true
	}
	if errors.Is(err, argocd.ErrServer) { // it is an ErrUnavailable too
		return false
	}
	if errors.Is(err, argocd.ErrUnavailable) {
		return true
	}
	var ae *argocd.Error
	return errors.As(err, &ae) && ae.Status == http.StatusUnauthorized
}

// steadyError returns the last_error to store for err, where old is the one that
// is stored. ArgoCD's text about a cluster that it cannot reach can be different
// each time (a source port, for example), and a write of a new text wakes the
// worker. So a new text of an ArgoCD failure replaces the old one at most once
// per interval. Else one such cluster would make passes run without a pause. key
// names the row.
func (m *Manager) steadyError(key, old string, err error, text string) string {
	if text == old || !(errors.Is(err, argocd.ErrServer) || errors.Is(err, errNoAnswer)) {
		return text
	}
	now := m.d.Now()
	m.errMu.Lock()
	defer m.errMu.Unlock()
	if at, ok := m.errTimes[key]; ok && old != "" && now.Sub(at) < m.d.Config.Interval {
		return old
	}
	m.errTimes[key] = now
	return text
}
