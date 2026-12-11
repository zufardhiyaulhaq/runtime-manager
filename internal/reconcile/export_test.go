package reconcile

import (
	"context"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Refresh runs one refresh with the given row snapshot.
func (m *Manager) Refresh(ctx context.Context, c *argocd.Client, cl store.Cluster) error {
	return m.refresh(ctx, c, cl)
}

// Namespaces runs the namespaces step once.
func (m *Manager) Namespaces(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster) error {
	return m.namespaces(ctx, c, inst, cl)
}

// DeleteApp sends one Application delete through the breaker.
func (m *Manager) DeleteApp(ctx context.Context, c *argocd.Client, argocdName, name, appNS, project string, cascade bool) error {
	return m.deleteApp(ctx, c, argocdName, name, appNS, project, cascade)
}
