package reconcile

import (
	"context"
	"errors"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// endpoint runs the approved endpoint change of a READY cluster, if there is
// one. An endpoint change that was not gated ends inside its request. One that a
// crash left RUNNING ends FAILED here. When the cluster lock is busy, the
// next pass tries again; once passes found the lock busy for longer than the
// operation timeout (see progress), the change ends FAILED.
func (m *Manager) endpoint(ctx context.Context, cl store.Cluster, slots pushSlots) error {
	if m.d.ClusterOps == nil {
		return nil
	}
	op, err := m.d.Store.RunningClusterOperation(ctx, cl.Name, approval.KindUpdateEndpoint)
	if err != nil || op == nil {
		return err
	}
	release, err := slots.take(ctx)
	if err != nil {
		return err
	}
	err = m.d.ClusterOps.RunEndpoint(ctx, *op)
	release()
	if !errors.Is(err, store.ErrBusy) {
		return err
	}
	return m.progress(ctx, op, "another operation held the cluster", "")
}
