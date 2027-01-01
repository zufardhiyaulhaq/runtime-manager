package reconcile

import (
	"context"
	"errors"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// endpoint ends the endpoint change that a crash left RUNNING on a READY cluster, if
// there is one. A change that runs holds the cluster lock and ends inside its request.
// When the lock is busy, the next pass tries again; once passes found it busy for
// longer than the operation timeout (see progress), the change ends FAILED.
func (m *Manager) endpoint(ctx context.Context, cl store.Cluster) error {
	if m.d.ClusterOps == nil {
		return nil
	}
	op, err := m.d.Store.RunningClusterOperation(ctx, cl.Name, store.KindUpdateEndpoint)
	if err != nil || op == nil {
		return err
	}
	err = m.d.ClusterOps.EndEndpoint(ctx, *op)
	if !errors.Is(err, store.ErrBusy) {
		return err
	}
	return m.progress(ctx, op, "another operation held the cluster", "")
}
