package reconcile

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// lateAnswer is how long ArgoCD may take for its own error before a cluster
// counts as one that ArgoCD waits for.
const lateAnswer = 10 * time.Second

// errNoAnswer is a call about one Application that got no answer in time, while
// ArgoCD answers other calls. The text is always the same, so it wakes nothing.
var errNoAnswer = errors.New("ArgoCD did not answer in time; the cluster may not be reachable from ArgoCD")

// clusterWork is what the steps of one cluster share in one pass.
type clusterWork struct {
	cluster, project string
	// apps is what the Application list of the cluster gave (see listed).
	apps map[string]api.Application
	// step is the instance that is worked on now.
	step string
	// stopped is set after a call that ArgoCD kept waiting. The rest of the pass
	// sends no more calls like it to this cluster. stoppedAt is its step.
	stopped   error
	stoppedAt string
}

// targetCall runs call, which makes one call in which ArgoCD can wait for the
// target cluster: a create or upsert of an Application, or managed-resources.
// Every such call goes through it.
//
// A cluster that drops packets makes ArgoCD wait for a long time. That must not
// stop the other clusters, and must not keep the pass open once for each
// instance. So after a call with no answer in time, or with an error of ArgoCD
// that came late, every other targetCall of this cluster and pass gets the same
// error and sends nothing. No answer can also mean that ArgoCD is gone: one read
// of the project tells. That read is after call returned, so it holds no
// connection of the database.
func (m *Manager) targetCall(ctx context.Context, c *argocd.Client, w *clusterWork, call func() error) error {
	if w.stopped != nil {
		return w.stopped
	}
	start := time.Now()
	err := call()
	switch {
	case errors.Is(err, argocd.ErrTimeout):
		if _, _, perr := c.FindProject(ctx, w.project); workerWide(perr) {
			return perr
		}
		m.d.Logger.Warn("reconciler: no answer about one Application", "cluster", w.cluster, "instance", w.step, "err", err)
		w.stopped = errNoAnswer
	case errors.Is(err, argocd.ErrServer) && time.Since(start) > m.lateAnswer:
		w.stopped = err
	default:
		return err
	}
	w.stoppedAt = w.step
	return w.stopped
}

// stop is where the calls of a cluster stopped, and the ArgoCD instance of it.
type stop struct{ argocd, step string }

// setStopped remembers where the calls of the cluster stopped, or forgets it when
// step is "".
func (m *Manager) setStopped(cl store.Cluster, step string) {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()
	if step == "" {
		delete(m.stoppedAt, cl.Name)
		return
	}
	m.stoppedAt[cl.Name] = stop{cl.ArgoCDInstance, step}
}

// forgetStopped forgets the clusters of an ArgoCD instance that are not READY any
// more.
func (m *Manager) forgetStopped(argocd string, ready []string) {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()
	maps.DeleteFunc(m.stoppedAt, func(cluster string, s stop) bool {
		return s.argocd == argocd && !slices.Contains(ready, cluster)
	})
}

// firstStep returns the place in steps where the pass starts. It is the one after
// the step that stopped the last pass, so an Application that never gets an
// answer does not keep the others of its cluster from their turn.
func (m *Manager) firstStep(cluster string, steps []string) int {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()
	for n, s := range steps {
		if s == m.stoppedAt[cluster].step {
			return (n + 1) % len(steps)
		}
	}
	return 0
}
