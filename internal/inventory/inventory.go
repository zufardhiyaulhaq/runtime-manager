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
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// ErrUnknown means no inventory has the name.
var ErrUnknown = clusterlogin.ErrUnknownInventory

// errChanged means that an inventory of the API changed, or was deleted, while a
// re-read used it.
var errChanged = errors.New("the inventory changed during the re-read")

// Service checks and applies what the inventories report. An inventory is in the
// server config, or in the database (an admin added it through the API). The config
// wins when both have the name.
type Service struct {
	Store *store.Store
	// Inventories are the inventories of the config by name.
	Inventories map[string]adapter.ClusterInventory
	// Types and Infos describe the inventories of the config, for
	// GET /v1/inventories.
	Types map[string]string
	Infos map[string]Info
	// Creds has the tokens of the inventories in the database.
	Creds adapter.CredentialStore
	// Log is slog.Default when nil.
	Log *slog.Logger
	// testing is locked while Test runs.
	testing sync.Mutex
	// Now is time.Now when nil.
	Now func() time.Time
}

// Info is what GET /v1/inventories shows of an inventory in the config.
type Info struct {
	URL      string
	Interval time.Duration
	HasToken bool
}

// Status is one row of GET /v1/inventories.
type Status struct {
	Type string `json:"type"`
	// ManagedIn is config or api.
	ManagedIn       string `json:"managed_in"`
	URL             string `json:"url"`
	IntervalSeconds int    `json:"interval_seconds"`
	HasToken        bool   `json:"has_token"`
	// Hidden is an inventory of the API that does nothing, because the config has
	// one with its name.
	Hidden bool `json:"hidden"`
	// Clusters is how many clusters use it. An offboarded one does not count.
	Clusters int `json:"clusters"`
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

func (s *Service) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

// InConfig reports whether the config has an inventory of this name.
func (s *Service) InConfig(name string) bool {
	_, ok := s.Inventories[name]
	return ok
}

// guard runs first in each transaction that writes what an inventory said.
type guard func(*store.Tx) error

// lookup finds an inventory and its guard. The guard of one in the database fails
// with errChanged when its row is not the one that was read; one of the config cannot
// change. An inventory in the database that cannot be built gives a guard and an
// error. Every other error gives no guard.
func (s *Service) lookup(ctx context.Context, name string) (adapter.ClusterInventory, guard, error) {
	if inv, ok := s.Inventories[name]; ok {
		return inv, func(*store.Tx) error { return nil }, nil
	}
	unknown := fmt.Errorf("inventory %q: %w", name, ErrUnknown)
	if !validate.DNSLabel(name) {
		return nil, nil, unknown // the database refuses some of these with an error
	}
	row, err := s.Store.GetInventory(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, unknown
	}
	if err != nil {
		return nil, nil, err
	}
	g := func(tx *store.Tx) error {
		if err := tx.HoldInventory(row); errors.Is(err, store.ErrConflict) {
			return errChanged
		} else if err != nil {
			return err
		}
		return nil
	}
	spec := Spec{Name: row.Name, URL: row.URL}
	if row.TokenRef != "" {
		v, err := s.Creds.Get(ctx, row.TokenRef)
		if err != nil {
			s.log().Warn("inventory: cannot read the stored token", "inventory", name, "err", err)
			return nil, g, errors.New("cannot read the stored token") // the UI shows it, so no ref
		}
		spec.Token = string(v)
	}
	if err := spec.Check(); err != nil {
		return nil, g, err
	}
	inv, err := spec.Build()
	if err != nil {
		return nil, g, err
	}
	return inv, g, nil
}

// Hold checks that inventory name is still there and keeps it until tx ends, so a
// cluster that is written in tx never belongs to an inventory that is gone. An edit
// of the inventory in between is fine: the next re-read applies it. No inventory is
// ErrUnknown.
func (s *Service) Hold(tx *store.Tx, name string) error {
	if s.InConfig(name) {
		return nil
	}
	err := tx.ShareInventory(name)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("inventory %q: %w", name, ErrUnknown)
	}
	return err
}

// Loops returns every inventory that is re-read, by name. A hidden one is not.
func (s *Service) Loops(ctx context.Context) (map[string]store.SyncLoop, error) {
	rows, err := s.Store.ListInventories(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]store.SyncLoop, len(s.Inventories)+len(rows))
	for _, r := range rows {
		out[r.Name] = store.SyncLoop{Every: time.Duration(r.IntervalSeconds) * time.Second, Key: strconv.FormatInt(r.RV, 10)}
	}
	for n := range s.Inventories {
		out[n] = store.SyncLoop{Every: s.Infos[n].Interval, Key: "config"}
	}
	return out, nil
}

// WarnHidden logs each inventory of the API that the config hides. It runs once at
// the start of the server.
func (s *Service) WarnHidden(ctx context.Context) {
	rows, err := s.Store.ListInventories(ctx)
	if err != nil {
		s.log().Warn("inventory: cannot read the inventories", "err", err)
		return
	}
	for _, r := range rows {
		if s.InConfig(r.Name) {
			s.log().Warn("inventory: an inventory of the API is not used, because the server config has one with the same name; delete one of them", "inventory", r.Name)
		}
	}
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
	i, g, err := s.lookup(ctx, inv)
	if err != nil {
		if g != nil {
			err = fmt.Errorf("inventory %s: %w", inv, err)
		}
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
// is nil, nil when the inventory has none, and ErrUnknown when no inventory has that
// name: the server config may have lost it. An error names the inventory.
func (s *Service) Kubeconfig(ctx context.Context, inv, name string) ([]byte, error) {
	i, _, err := s.lookup(ctx, inv)
	if errors.Is(err, ErrUnknown) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("inventory %s: %w", inv, err)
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
//
// When an inventory of the API changes or goes away during its re-read, the re-read
// writes nothing more and returns nil: the leader starts again with the new one.
func (s *Service) Resync(ctx context.Context, name string) error {
	err := s.resync(ctx, name)
	if errors.Is(err, errChanged) {
		return nil
	}
	return err
}

func (s *Service) resync(ctx context.Context, name string) error {
	inv, g, err := s.lookup(ctx, name)
	if err != nil && g == nil {
		return err
	}
	now := s.now()
	var list []adapter.InventoryCluster
	if err == nil {
		list, err = inv.List(ctx)
	}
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
		if serr := s.finish(ctx, g, store.SyncStatus{Name: name, Error: err.Error(), LastAttemptAt: &now}); serr != nil {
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
			if err := s.markMissing(ctx, g, name, cl.Name); err != nil {
				return err
			}
			continue
		}
		if err := checkListed(cl, c); err != nil {
			bad[cl.Name] = err.Error()
			continue
		}
		if err := s.apply(ctx, g, name, c); err != nil {
			return err
		}
	}
	return s.finish(ctx, g, store.SyncStatus{Name: name, Errors: bad, LastAttemptAt: &now, LastSuccessAt: &now})
}

// finish writes the status of a re-read. The guard runs first in its transaction.
func (s *Service) finish(ctx context.Context, g guard, st store.SyncStatus) error {
	st.Kind = store.SyncInventory
	return s.Store.InTx(ctx, func(tx *store.Tx) error {
		if err := g(tx); err != nil {
			return err
		}
		return tx.PutSyncStatus(st)
	})
}

// live reports whether a re-read of inventory inv may change cluster c.
func live(c store.Cluster, inv string) bool {
	return c.InventorySource == inv && (c.State == store.ClusterReady || c.State == store.ClusterOnboarding)
}

// locked runs fn on cluster name in a transaction, with its row locked and
// only while inventory inv may still change it: a cluster that started to
// offboard since it was listed is left alone. The guard runs first.
func (s *Service) locked(ctx context.Context, g guard, inv, name string, fn func(tx *store.Tx, cur store.Cluster) error) error {
	return s.Store.InTx(ctx, func(tx *store.Tx) error {
		if err := g(tx); err != nil {
			return err
		}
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
func (s *Service) markMissing(ctx context.Context, g guard, inv, name string) error {
	return s.locked(ctx, g, inv, name, func(tx *store.Tx, cur store.Cluster) error {
		return tx.SetInventoryFlags(name, true, cur.InventoryNote)
	})
}

// apply writes what inventory inv reports for one of its clusters.
func (s *Service) apply(ctx context.Context, g guard, inv string, c adapter.InventoryCluster) error {
	return s.locked(ctx, g, inv, c.Name, func(tx *store.Tx, cur store.Cluster) error {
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

// Statuses lists every inventory by name with the result of its last re-read. An
// inventory not read yet has no times and no error. When the config and the API have
// the same name, both are there: the one of the config first, then the hidden one
// with no result.
func (s *Service) Statuses(ctx context.Context) ([]Status, error) {
	results, err := s.Store.ListSyncStatus(ctx, store.SyncInventory)
	if err != nil {
		return nil, err
	}
	rows, err := s.Store.ListInventories(ctx)
	if err != nil {
		return nil, err
	}
	use, err := s.Store.InventoryUse(ctx)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]store.SyncStatus, len(results))
	for _, r := range results {
		byName[r.Name] = r
	}
	out := make([]Status, 0, len(s.Inventories)+len(rows))
	for n := range s.Inventories {
		i := s.Infos[n]
		out = append(out, Status{Type: s.Types[n], ManagedIn: "config", URL: shownURL(i.URL), IntervalSeconds: int(i.Interval / time.Second),
			HasToken: i.HasToken, Clusters: use[n], SyncStatus: result(byName, n)})
	}
	for _, r := range rows {
		out = append(out, s.StatusOf(r, byName, use))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return !out[i].Hidden && out[j].Hidden
	})
	return out, nil
}

// StatusOf is the row of an inventory of the API. results are the results of the
// re-reads by name, and use is how many clusters use each inventory; nil means none.
func (s *Service) StatusOf(r store.Inventory, results map[string]store.SyncStatus, use map[string]int) Status {
	hidden := s.InConfig(r.Name)
	if hidden {
		results, use = nil, nil // they belong to the inventory of the config
	}
	return Status{Type: "http", ManagedIn: "api", URL: r.URL, IntervalSeconds: r.IntervalSeconds,
		HasToken: r.TokenRef != "", Hidden: hidden, Clusters: use[r.Name], SyncStatus: result(results, r.Name)}
}

func result(byName map[string]store.SyncStatus, name string) store.SyncStatus {
	st, ok := byName[name]
	if !ok {
		st = store.SyncStatus{Kind: store.SyncInventory, Name: name}
	}
	if st.Errors == nil {
		st.Errors = map[string]string{}
	}
	return st
}
