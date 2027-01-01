// Package inventory reads clusters from outside inventories (D3, D4). An
// inventory only returns data; this package checks it and decides what to
// write. Onboarding looks one cluster up. The leader re-reads each inventory
// on its interval and writes what changed for the clusters it owns. A re-read
// never onboards or offboards a cluster.
package inventory

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// ErrUnknown means no inventory has the name.
var ErrUnknown = errors.New("no such inventory")

// Service checks and applies what the configured inventories report.
type Service struct {
	Store *store.Store
	// Inventories are the configured inventories by name.
	Inventories map[string]adapter.ClusterInventory
	// Types gives the configured type of each inventory, for
	// GET /v1/inventories.
	Types map[string]string
	// Now is time.Now when nil.
	Now func() time.Time
}

// Status is one row of GET /v1/inventories.
type Status struct {
	Type string `json:"type"`
	store.SyncStatus
}

// Actor is the audit actor of the changes a re-read of inventory name writes.
func Actor(name string) string { return "inventory:" + name }

// EndpointNote is the inventory_note of a cluster whose inventory reports
// another endpoint than the one it uses. A re-read does not change the
// endpoint: a move needs a new login, so the caller decides when.
func EndpointNote(cluster, server string) string {
	return "inventory reports endpoint " + server + "; move it with PATCH /v1/clusters/" + cluster + "/argocd-endpoint"
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Service) inventory(name string) (adapter.ClusterInventory, error) {
	inv, ok := s.Inventories[name]
	if !ok {
		return nil, fmt.Errorf("inventory %q: %w", name, ErrUnknown)
	}
	return inv, nil
}

// check runs on every cluster an inventory returns. The labels get the same
// check as the labels of a request. The URLs of the endpoint are checked only
// where they are new: in the onboarding after Lookup, and in Resync.
func check(c adapter.InventoryCluster) error {
	if clusterlogin.TrimServer(c.Endpoint.Server) == "" {
		return errors.New("it has no endpoint.server")
	}
	return validate.Labels(c.Labels)
}

// checkListed is check for the entry c of cluster cl in a re-read. The URLs of
// an endpoint that cl does not use are checked too, because the note about them
// shows the server. The one that cl uses is not: an older build may have stored
// it, and the labels of cl must still follow the inventory.
func checkListed(cl store.Cluster, c adapter.InventoryCluster) error {
	if err := check(c); err != nil || SameEndpoint(cl.Endpoint, c.Endpoint) {
		return err
	}
	if err := validate.Endpoint(clusterlogin.TrimServer(c.Endpoint.Server), c.Endpoint.ProxyURL); err != nil {
		return fmt.Errorf("endpoint.%w", err)
	}
	return nil
}

// Lookup reads one cluster from inventory inv. An unknown inventory is
// ErrUnknown; a cluster the inventory does not know is adapter.ErrNotFound.
// The caller checks the URLs of the endpoint (validate.Endpoint).
// Any other error means the inventory is down or gave a bad answer, and it
// names the inventory.
func (s *Service) Lookup(ctx context.Context, inv, name string) (adapter.InventoryCluster, error) {
	i, err := s.inventory(inv)
	if err != nil {
		return adapter.InventoryCluster{}, err
	}
	c, err := i.Get(ctx, name)
	switch {
	case errors.Is(err, adapter.ErrNotFound):
		return adapter.InventoryCluster{}, fmt.Errorf("cluster %s is not in inventory %s: %w", name, inv, err)
	case err != nil:
		return adapter.InventoryCluster{}, fmt.Errorf("inventory %s: %w", inv, err)
	case c.Name != name:
		return adapter.InventoryCluster{}, fmt.Errorf("inventory %s answered cluster %q when asked for %q", inv, c.Name, name)
	}
	if err := check(c); err != nil {
		return adapter.InventoryCluster{}, fmt.Errorf("inventory %s: cluster %s: %w", inv, name, err)
	}
	return c, nil
}

// Kubeconfig reads the admin kubeconfig that inventory inv has for cluster name. It
// is nil, nil when the inventory has none, and when no inventory has that name: the
// server config may have lost it. An error names the inventory.
func (s *Service) Kubeconfig(ctx context.Context, inv, name string) ([]byte, error) {
	i, err := s.inventory(inv)
	if errors.Is(err, ErrUnknown) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	src, ok := i.(adapter.KubeconfigSource)
	if !ok {
		return nil, nil
	}
	kc, err := src.Kubeconfig(ctx, name)
	switch {
	case errors.Is(err, adapter.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("inventory %s: %w", inv, err)
	}
	return kc, nil
}

// CheckNames refuses a list with a cluster without a name or with one name
// twice: the core cannot tell which entry is the right one.
func CheckNames(list []adapter.InventoryCluster) error {
	seen := make(map[string]bool, len(list))
	for _, c := range list {
		if c.Name == "" {
			return errors.New("the list has a cluster with no name")
		}
		if seen[c.Name] {
			return fmt.Errorf("the list has cluster %q more than once", c.Name)
		}
		seen[c.Name] = true
	}
	return nil
}

// Resync lists inventory name and applies the list to the READY and
// ONBOARDING clusters it owns (D4):
//
//   - changed labels are written in one transaction with an
//     audit row (actor inventory:<name>); rv goes up, so the workers render
//     again;
//   - another endpoint is not applied: it sets inventory_note;
//   - a cluster not in the list gets inventory_missing (cleared when it is
//     back);
//   - a cluster whose entry fails the checks is left as it is, and the
//     reason goes into the errors of the sync status.
//
// A failed List, or a list with a cluster without a name or with one name
// twice, changes no cluster: only the sync status records the error.
// Clusters of other inventories and clusters that are OFFBOARDING or
// OFFBOARDED are never touched.
func (s *Service) Resync(ctx context.Context, name string) error {
	inv, err := s.inventory(name)
	if err != nil {
		return err
	}
	now := s.now()
	list, err := inv.List(ctx)
	if err == nil {
		err = CheckNames(list)
	}
	if err != nil {
		if ctx.Err() != nil {
			// The caller stopped (the leader lost its lock): the inventory
			// did not fail.
			return err
		}
		failed := fmt.Errorf("inventory %s: %w", name, err)
		if serr := s.Store.PutSyncStatus(ctx, store.SyncStatus{Kind: store.SyncInventory, Name: name, Error: err.Error(), LastAttemptAt: &now}); serr != nil {
			return errors.Join(failed, serr)
		}
		return failed
	}
	byName := make(map[string]adapter.InventoryCluster, len(list))
	for _, c := range list {
		byName[c.Name] = c
	}
	owned, err := s.Store.ClustersOfInventory(ctx, name)
	if err != nil {
		return err
	}
	bad := map[string]string{}
	for _, cl := range owned {
		if !live(cl, name) {
			continue
		}
		c, ok := byName[cl.Name]
		if !ok {
			if err := s.markMissing(ctx, name, cl.Name); err != nil {
				return err
			}
			continue
		}
		if err := checkListed(cl, c); err != nil {
			bad[cl.Name] = err.Error()
			continue
		}
		if err := s.apply(ctx, name, c); err != nil {
			return err
		}
	}
	return s.Store.PutSyncStatus(ctx, store.SyncStatus{Kind: store.SyncInventory, Name: name, Errors: bad, LastAttemptAt: &now, LastSuccessAt: &now})
}

// live reports whether a re-read of inventory inv may change cluster c.
func live(c store.Cluster, inv string) bool {
	return c.InventorySource == inv && (c.State == store.ClusterReady || c.State == store.ClusterOnboarding)
}

// locked runs fn on cluster name in a transaction, with its row locked and
// only while inventory inv may still change it: a cluster that started to
// offboard since it was listed is left alone.
func (s *Service) locked(ctx context.Context, inv, name string, fn func(tx *store.Tx, cur store.Cluster) error) error {
	return s.Store.InTx(ctx, func(tx *store.Tx) error {
		cur, err := tx.GetClusterForUpdate(name)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil || !live(cur, inv) {
			return err
		}
		return fn(tx, cur)
	})
}

// markMissing sets inventory_missing on a cluster the list does not have.
// Its note stays: it is about the endpoint, which did not change.
func (s *Service) markMissing(ctx context.Context, inv, name string) error {
	return s.locked(ctx, inv, name, func(tx *store.Tx, cur store.Cluster) error {
		return tx.SetInventoryFlags(name, true, cur.InventoryNote)
	})
}

// apply writes what inventory inv reports for one of its clusters.
func (s *Service) apply(ctx context.Context, inv string, c adapter.InventoryCluster) error {
	return s.locked(ctx, inv, c.Name, func(tx *store.Tx, cur store.Cluster) error {
		note := ""
		if !SameEndpoint(cur.Endpoint, c.Endpoint) {
			note = EndpointNote(c.Name, clusterlogin.TrimServer(c.Endpoint.Server))
		}
		if err := tx.SetInventoryFlags(c.Name, false, note); err != nil {
			return err
		}
		changed, err := tx.SetClusterInventoryData(c.Name, c.Labels)
		if err != nil || !changed {
			return err
		}
		after, err := tx.GetClusterForUpdate(c.Name)
		if err != nil {
			return err
		}
		return tx.Audit(store.AuditEntry{Actor: Actor(inv), Action: "inventory-update", ObjectKind: "cluster", ObjectKey: c.Name, Before: cur, After: after})
	})
}

// SameEndpoint compares the endpoint fields an inventory carries. A trailing
// "/" on the server is no difference: onboarding removes it, as ArgoCD does.
func SameEndpoint(used, reported adapter.Endpoint) bool {
	return clusterlogin.TrimServer(used.Server) == clusterlogin.TrimServer(reported.Server) &&
		used.CAData == reported.CAData && used.ServerName == reported.ServerName && used.ProxyURL == reported.ProxyURL
}

// Statuses lists every configured inventory by name with the result of its
// last re-read. An inventory not read yet has no times and no error.
func (s *Service) Statuses(ctx context.Context) ([]Status, error) {
	rows, err := s.Store.ListSyncStatus(ctx, store.SyncInventory)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]store.SyncStatus, len(rows))
	for _, r := range rows {
		byName[r.Name] = r
	}
	names := make([]string, 0, len(s.Inventories))
	for n := range s.Inventories {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]Status, 0, len(names))
	for _, n := range names {
		st, ok := byName[n]
		if !ok {
			st = store.SyncStatus{Kind: store.SyncInventory, Name: n}
		}
		if st.Errors == nil {
			st.Errors = map[string]string{}
		}
		out = append(out, Status{Type: s.Types[n], SyncStatus: st})
	}
	return out, nil
}
