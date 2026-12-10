package reconcile

import (
	"context"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// Refresh runs one refresh with the given row snapshot.
func (m *Manager) Refresh(ctx context.Context, c *argocd.Client, cl store.Cluster) error {
	return m.refresh(ctx, c, cl)
}
