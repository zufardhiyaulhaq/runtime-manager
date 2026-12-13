package reconcile

import (
	"context"
	"errors"
	"fmt"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// endpoint runs the approved endpoint change of a READY cluster, if there is
// one. An endpoint change that was not gated ends inside its request, so
// only an approved one is RUNNING here. When the cluster lock is busy, the
// next pass tries again; once the lock was busy past the operation timeout
// (counted from the approval), the change ends FAILED.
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
	if op.StartedAt != nil && m.d.Now().Sub(*op.StartedAt) > m.d.Config.OperationTimeout {
		msg := fmt.Sprintf("timed out after %s: another operation held the cluster", m.d.Config.OperationTimeout)
		return m.d.Store.FinishOperation(ctx, op.ID, store.OpFailed, msg)
	}
	return nil
}
