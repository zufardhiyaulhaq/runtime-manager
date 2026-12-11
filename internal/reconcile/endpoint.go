package reconcile

import (
	"context"
	"fmt"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// endpoint runs the approved endpoint change of a READY cluster, if there is
// one. An endpoint change that was not gated ends inside its request, so
// only an approved one is RUNNING here. When the cluster lock stays busy
// past the operation timeout, the change ends FAILED.
func (m *Manager) endpoint(ctx context.Context, cl store.Cluster) error {
	if m.d.ClusterOps == nil {
		return nil
	}
	op, err := m.d.Store.RunningClusterOperation(ctx, cl.Name, "update-endpoint")
	if err != nil || op == nil {
		return err
	}
	if op.StartedAt != nil && m.d.Now().Sub(*op.StartedAt) > m.d.Config.OperationTimeout {
		msg := fmt.Sprintf("timed out after %s: another operation held the cluster", m.d.Config.OperationTimeout)
		return m.d.Store.FinishOperation(ctx, op.ID, store.OpFailed, msg)
	}
	return m.d.ClusterOps.RunEndpoint(ctx, *op)
}
