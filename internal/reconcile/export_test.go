package reconcile

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Refresh runs one refresh with the given row snapshot.
func (m *Manager) Refresh(ctx context.Context, c *argocd.Client, cl store.Cluster) error {
	return m.refresh(ctx, c, cl, m.newPushSlots())
}

// DeleteRecords deletes the ArgoCD cluster records of a cluster.
func (m *Manager) DeleteRecords(ctx context.Context, c *argocd.Client, name string) ([]string, error) {
	kept, _, err := m.deleteRecords(ctx, c, name, "op")
	return kept, err
}

// work is the work of a cluster with no Application list.
func work(cl store.Cluster) *clusterWork {
	return &clusterWork{cluster: cl.Name, project: onboard.ProjectName(cl.Name)}
}

// SetLateAnswer changes how late an error of ArgoCD must be to stop the calls
// of its cluster.
func (m *Manager) SetLateAnswer(d time.Duration) { m.lateAnswer = d }

// Namespaces runs the namespaces step once.
func (m *Manager) Namespaces(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster) error {
	rows, err := m.d.Store.ClusterNamespaces(ctx, cl.Name)
	if err != nil {
		return err
	}
	return m.namespaces(ctx, c, inst, cl, rows, work(cl))
}

// DeleteApp sends one Application delete through the breaker.
func (m *Manager) DeleteApp(ctx context.Context, c *argocd.Client, argocdName, name, appNS, project string, cascade bool) error {
	return m.deleteApp(ctx, c, argocdName, source{}, name, appNS, project, cascade)
}

// ResourceDiffs lists the objects that differ, as an adopt reports them.
var ResourceDiffs = resourceDiffs

// AdoptStep runs one adopt step with the given row and Operation snapshots.
func (m *Manager) AdoptStep(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, i store.Instance, op *store.Operation) error {
	return m.adopt(ctx, c, inst, cl, i, op, work(cl))
}

// SharedAccounted reports whether the previous Applications account for a
// SharedResourceWarning, as an adopt decides it.
var SharedAccounted = sharedAccounted

// ArgoMessage builds the cause text of an Application status.
var ArgoMessage = argoMessage

// Pass runs one reconcile pass of an ArgoCD instance.
func (m *Manager) Pass(ctx context.Context, name string) error {
	return m.pass(ctx, name)
}

// CheckRecords runs the check for a record of someone else with the cluster's
// name, with the given row snapshot.
func (m *Manager) CheckRecords(ctx context.Context, list func() ([]api.Cluster, error), cl store.Cluster) error {
	return m.checkRecords(ctx, list, cl)
}

// ClusterLimit is how many clusters a pass works on at the same time when
// workers ArgoCD instances have a worker.
func (m *Manager) ClusterLimit(workers int) int {
	m.workers.Store(int32(workers))
	return m.clusterLimit()
}

// PushSlots is how many cluster locks a pass holds at the same time when workers
// ArgoCD instances have a worker.
func (m *Manager) PushSlots(workers int) int {
	m.workers.Store(int32(workers))
	return cap(m.newPushSlots().own)
}

// Listed picks the Applications of a list that can be used without a GET.
var Listed = listed

// HeldLocks is how many cluster locks the passes of workers ArgoCD instances hold
// at the same time, when each one takes all that it gets.
func (m *Manager) HeldLocks(workers int) int {
	m.workers.Store(int32(workers))
	held := 0
	for range workers {
		slots := m.newPushSlots()
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			_, err := slots.take(ctx)
			cancel()
			if err != nil {
				break
			}
			held++
		}
	}
	return held
}

// SetStopped stores the step at which the last pass of an ArgoCD instance stopped
// a cluster, and Stopped returns the clusters that have one.
func (m *Manager) SetStopped(argocd, cluster, step string) {
	m.stoppedAt[cluster] = stop{argocd, step}
}

func (m *Manager) Stopped() []string { return slices.Sorted(maps.Keys(m.stoppedAt)) }
