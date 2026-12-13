package reconcile

import (
	"context"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// orphans lists the Applications of the addons project of a READY cluster
// and stores the ones that no instance row owns. One without our label is
// never an instance's, whatever its name. It only reports: nothing is
// ever deleted here. It runs at most once per OrphanScanInterval for each
// cluster. The time of the last scan is kept in leader memory, so a new
// leader scans at once. A list error is returned to the caller to log, the
// stored rows stay as they were, and the scan time is not recorded, so the
// next pass tries again.
func (m *Manager) orphans(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster) error {
	now := m.d.Now()
	m.scanMu.Lock()
	last, seen := m.scans[cl.Name]
	m.scanMu.Unlock()
	if seen && now.Sub(last) < m.d.Config.OrphanScanInterval {
		return nil
	}
	project := onboard.ProjectName(cl.Name)
	apps, err := c.ListApplications(ctx, project)
	if err != nil {
		return err
	}
	// Read the rows after the list. A row is always written before its
	// Application, so an Application that is in the list is owned by a row
	// that is already stored.
	rows, err := m.d.Store.ClusterInstances(ctx, cl.Name)
	if err != nil {
		return err
	}
	owned := map[string]bool{cl.Name + "-" + instances.NamespacesInstance: true}
	for _, i := range rows {
		owned[cl.Name+"-"+i.Instance] = true
	}
	found := []store.Orphan{}
	for _, a := range apps {
		if a.Spec.Project != project || (owned[a.Metadata.Name] && onboard.ManagedByUs(a.Metadata)) {
			continue
		}
		found = append(found, store.Orphan{Project: project, Name: a.Metadata.Name})
	}
	if err := m.d.Store.ReplaceOrphans(ctx, inst.Name, cl.Name, found); err != nil {
		return err
	}
	m.scanMu.Lock()
	m.scans[cl.Name] = now
	m.scanMu.Unlock()
	return nil
}

// setOrphanGauge sets the orphan gauge of every known ArgoCD instance. An
// instance with no orphan reports 0.
func (m *Manager) setOrphanGauge(ctx context.Context) error {
	counts, err := m.d.Store.CountOrphans(ctx)
	if err != nil {
		return err
	}
	if list, _ := m.d.Registry.List(ctx); list != nil {
		for _, i := range list {
			if _, ok := counts[i.Name]; !ok {
				counts[i.Name] = 0
			}
		}
	}
	for name, n := range counts {
		m.d.Metrics.OrphanApplications.WithLabelValues(name).Set(float64(n))
	}
	return nil
}
