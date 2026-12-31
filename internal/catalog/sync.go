package catalog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// SyncPayloadPrefix starts the NOTIFY payload that asks the leader to sync a
// catalog source.
const SyncPayloadPrefix = "catalog-sync:"

// SyncPayload is the NOTIFY payload that asks the leader to sync catalog
// source name: 'catalog-sync:<name>'.
func SyncPayload(name string) string { return SyncPayloadPrefix + name }

// ErrUnknownSource means no catalog source has the name.
var ErrUnknownSource = errors.New("no such catalog source")

// errNoAddons is a source with files but no addon.
var errNoAddons = errors.New("no addons/<addon>/ folder under the source path")

// errSourceChanged means that a source of the API changed, or was deleted, while
// a sync read it.
var errSourceChanged = errors.New("the catalog source changed during the sync")

// Syncer reads the catalog sources and applies what they hold. A source is in the
// server config, or in the database (an admin added it through the API). The
// config wins when both have the name. The leader calls Sync; the API lists
// Statuses.
type Syncer struct {
	Store *store.Store
	// Sources are the catalog sources of the config by name.
	Sources map[string]adapter.CatalogSource
	// Types and Infos describe the sources of the config, for
	// GET /v1/catalog-sources.
	Types map[string]string
	Infos map[string]Info
	// Creds has the tokens of the sources in the database.
	Creds adapter.CredentialStore
	// Log is slog.Default when nil.
	Log *slog.Logger
	// testing is locked while Test runs.
	testing sync.Mutex
	// Now is time.Now when nil.
	Now func() time.Time
}

// Info is what GET /v1/catalog-sources shows of a source in the config.
type Info struct {
	URL, Branch, Path string
	Interval          time.Duration
	HasToken          bool
}

// Status is one row of GET /v1/catalog-sources.
type Status struct {
	Type string `json:"type"`
	// ManagedIn is config or api.
	ManagedIn       string `json:"managed_in"`
	URL             string `json:"url"`
	Branch          string `json:"branch"`
	Path            string `json:"path"`
	IntervalSeconds int    `json:"interval_seconds"`
	HasToken        bool   `json:"has_token"`
	// Hidden is a source of the API that does nothing, because the config has a
	// source with its name.
	Hidden bool `json:"hidden"`
	store.SyncStatus
}

func (s *Syncer) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Syncer) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

// InConfig reports whether the config has a catalog source of this name.
func (s *Syncer) InConfig(name string) bool {
	_, ok := s.Sources[name]
	return ok
}

// Has reports whether a catalog source has the name. An error means that nobody
// knows: it is never the same as "no such source".
func (s *Syncer) Has(ctx context.Context, name string) (bool, error) {
	if s.InConfig(name) {
		return true, nil
	}
	_, err := s.Store.GetCatalogSource(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Loop is how the leader syncs a source: how often, and a key that changes with
// each change of the source.
type Loop struct {
	Every time.Duration
	Key   string
}

// Loops returns every source that syncs, by name. A hidden source does not.
func (s *Syncer) Loops(ctx context.Context) (map[string]Loop, error) {
	rows, err := s.Store.ListCatalogSources(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Loop, len(s.Sources)+len(rows))
	for _, r := range rows {
		out[r.Name] = Loop{Every: time.Duration(r.IntervalSeconds) * time.Second, Key: fmt.Sprintf("%d/%s", r.RV, r.CreatedAt.UTC().Format(time.RFC3339Nano))}
	}
	for n := range s.Sources {
		out[n] = Loop{Every: s.Infos[n].Interval, Key: "config"}
	}
	return out, nil
}

// Known reads the name of every source in tx and returns a lookup, for the owner
// checks (CheckOwner, Released, Apply). The caller must stop on an error: with an
// empty lookup, every addon of a source would look released.
func (s *Syncer) Known(tx *store.Tx) (func(string) bool, error) {
	names, err := tx.CatalogSourceNames()
	if err != nil {
		return nil, fmt.Errorf("read the catalog sources: %w", err)
	}
	return func(n string) bool { return s.InConfig(n) || slices.Contains(names, n) }, nil
}

// WarnHidden logs each source of the API that the config hides. It runs once at
// the start of the server.
func (s *Syncer) WarnHidden(ctx context.Context) {
	rows, err := s.Store.ListCatalogSources(ctx)
	if err != nil {
		s.log().Warn("catalog: cannot read the catalog sources", "err", err)
		return
	}
	for _, r := range rows {
		if s.InConfig(r.Name) {
			s.log().Warn("catalog: a source of the API is not used, because the server config has a source with the same name; delete one of them", "source", r.Name)
		}
	}
}

// lookup finds a source and its guard. The guard of a source in the database
// fails with errSourceChanged when its row is not the one that was read; a source
// of the config cannot change, so its guard is nil. A source in the database that
// cannot be built gives a guard and an error.
func (s *Syncer) lookup(ctx context.Context, name string) (adapter.CatalogSource, func(*store.Tx) error, error) {
	if src, ok := s.Sources[name]; ok {
		return src, nil, nil
	}
	row, err := s.Store.GetCatalogSource(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, fmt.Errorf("catalog source %q: %w", name, ErrUnknownSource)
	}
	if err != nil {
		return nil, nil, err
	}
	guard := func(tx *store.Tx) error {
		if err := tx.HoldCatalogSource(row); errors.Is(err, store.ErrConflict) {
			return errSourceChanged
		} else if err != nil {
			return err
		}
		return nil
	}
	token, err := s.token(ctx, row)
	if err != nil {
		return nil, guard, err
	}
	spec := Spec{Name: row.Name, Type: row.Type, URL: row.URL, Branch: row.Branch, Path: row.Path, Token: token}
	if err := spec.Check(); err != nil {
		return nil, guard, err
	}
	src, err := Build(spec)
	return src, guard, err
}

// token reads the stored token of a source, "" when it has none.
func (s *Syncer) token(ctx context.Context, row store.CatalogSource) (string, error) {
	if row.TokenRef == "" {
		return "", nil
	}
	v, err := s.Creds.Get(ctx, row.TokenRef)
	if err != nil {
		return "", fmt.Errorf("cannot read the stored token: %w", err)
	}
	return string(v), nil
}

// Sync fetches catalog source name and applies it (D9), then writes its sync
// status.
//
// A failed fetch changes no catalog row: the status gets the error and keeps
// the revision, the time of the last success and the addon errors of the
// last good sync. A snapshot with no addons/<addon>/ folder at all counts as
// a failed fetch. The source is read in full when full is true (the leader
// passes it for the first sync of each source in a leader term) or when the
// last sync had an error of any kind. A full read applies a change of the
// source config (a new path, or a mirror url with the same commits) or of
// the parse rules after an upgrade, and tries a skipped addon again; rows
// that did not change are not written. Otherwise the source is asked only
// for what changed since its revision. A good sync sets the errors to
// this sync's addon errors. A catalog.sync_failed event is written only when
// the error or the addon errors change and something fails.
//
// When a source of the API changes or goes away during its sync, the sync writes
// nothing more and returns nil: the leader starts again with the new source.
func (s *Syncer) Sync(ctx context.Context, name string, full bool) error {
	err := s.sync(ctx, name, full)
	if errors.Is(err, errSourceChanged) {
		return nil
	}
	return err
}

func (s *Syncer) sync(ctx context.Context, name string, full bool) error {
	src, guard, bad := s.lookup(ctx, name)
	if bad != nil && guard == nil {
		return bad
	}
	now := s.now()
	prev, err := s.Store.GetSyncStatus(ctx, store.SyncCatalog, name)
	if err != nil {
		return err
	}
	if bad != nil {
		if ctx.Err() != nil {
			return bad
		}
		return errors.Join(fmt.Errorf("catalog source %s: %w", name, bad),
			s.finish(ctx, guard, prev, store.SyncStatus{Error: bad.Error(), Errors: prev.Errors, LastAttemptAt: &now}))
	}
	since := prev.Revision
	if full || prev.Error != "" || len(prev.Errors) > 0 {
		since = ""
	}
	snap, changed, err := src.Fetch(ctx, since)
	if err != nil {
		if ctx.Err() != nil {
			// The caller stopped (the leader lost its lock): the source did
			// not fail.
			return err
		}
		failed := fmt.Errorf("catalog source %s: %w", name, err)
		return errors.Join(failed, s.finish(ctx, guard, prev, store.SyncStatus{Error: err.Error(), Errors: prev.Errors, LastAttemptAt: &now}))
	}
	if !changed {
		return s.finish(ctx, guard, prev, store.SyncStatus{Revision: snap.Revision, Errors: prev.Errors, LastAttemptAt: &now, LastSuccessAt: &now})
	}
	parsed, broken := Parse(snap)
	if len(parsed) == 0 && len(broken) == 0 {
		// Files but no addon folder: most likely a wrong path, or a commit
		// that moved the folder. Applying it would mark every version
		// missing and delete every overlay, so it counts as a failed fetch
		// and nothing changes.
		msg := errNoAddons.Error()
		failed := fmt.Errorf("catalog source %s: %s", name, msg)
		return errors.Join(failed, s.finish(ctx, guard, prev, store.SyncStatus{Error: msg, Errors: prev.Errors, LastAttemptAt: &now}))
	}
	for n, e := range broken {
		parsed[n] = AddonFiles{Err: e}
	}
	var known func(string) bool
	if err := s.Store.InTx(ctx, func(tx *store.Tx) (err error) { known, err = s.Known(tx); return err }); err != nil {
		return err
	}
	res, err := Apply(ctx, s.Store, name, parsed, snap.Revision, known, guard)
	if errors.Is(err, errSourceChanged) {
		return err
	}
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		failed := fmt.Errorf("catalog source %s: apply: %w", name, err)
		return errors.Join(failed, s.finish(ctx, guard, prev, store.SyncStatus{Error: "apply: " + err.Error(), Errors: prev.Errors, LastAttemptAt: &now}))
	}
	return s.finish(ctx, guard, prev, store.SyncStatus{Revision: snap.Revision, Errors: res.Errors, LastAttemptAt: &now, LastSuccessAt: &now})
}

// finish writes the new status of a source and, when its errors changed
// from prev and something fails, one catalog.sync_failed event. The guard runs
// first in the same transaction.
func (s *Syncer) finish(ctx context.Context, guard func(*store.Tx) error, prev, next store.SyncStatus) error {
	next.Kind, next.Name = store.SyncCatalog, prev.Name
	if next.Errors == nil {
		next.Errors = map[string]string{}
	}
	return s.Store.InTx(ctx, func(tx *store.Tx) error {
		if guard != nil {
			if err := guard(tx); err != nil {
				return err
			}
		}
		if err := tx.PutSyncStatus(next); err != nil {
			return err
		}
		failing := next.Error != "" || len(next.Errors) > 0
		if !failing || (next.Error == prev.Error && maps.Equal(next.Errors, prev.Errors)) {
			return nil
		}
		addons := slices.Sorted(maps.Keys(next.Errors))
		return tx.Event("catalog.sync_failed", "catalog_source", next.Name,
			map[string]any{"source": next.Name, "error": next.Error, "addons_with_errors": addons})
	})
}

// Statuses lists every catalog source by name with the result of its last sync.
// A source not synced yet has no times and no error. When the config and the API
// have the same name, both are there: the one of the config first, then the hidden
// one with no result.
func (s *Syncer) Statuses(ctx context.Context) ([]Status, error) {
	results, err := s.Store.ListSyncStatus(ctx, store.SyncCatalog)
	if err != nil {
		return nil, err
	}
	rows, err := s.Store.ListCatalogSources(ctx)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]store.SyncStatus, len(results))
	for _, r := range results {
		byName[r.Name] = r
	}
	out := make([]Status, 0, len(s.Sources)+len(rows))
	for n := range s.Sources {
		i := s.Infos[n]
		out = append(out, Status{Type: s.Types[n], ManagedIn: "config", URL: i.URL, Branch: i.Branch, Path: i.Path,
			IntervalSeconds: int(i.Interval / time.Second), HasToken: i.HasToken, SyncStatus: result(byName, n)})
	}
	for _, r := range rows {
		out = append(out, s.StatusOf(r, byName))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return !out[i].Hidden && out[j].Hidden
	})
	return out, nil
}

// StatusOf is the row of a source of the API. results are the sync results by
// name; nil means none.
func (s *Syncer) StatusOf(r store.CatalogSource, results map[string]store.SyncStatus) Status {
	hidden := s.InConfig(r.Name)
	if hidden {
		results = nil // they belong to the source of the config
	}
	return Status{Type: r.Type, ManagedIn: "api", URL: r.URL, Branch: r.Branch, Path: r.Path, IntervalSeconds: r.IntervalSeconds,
		HasToken: r.TokenRef != "", Hidden: hidden, SyncStatus: result(results, r.Name)}
}

func result(byName map[string]store.SyncStatus, name string) store.SyncStatus {
	st, ok := byName[name]
	if !ok {
		st = store.SyncStatus{Kind: store.SyncCatalog, Name: name}
	}
	if st.Errors == nil {
		st.Errors = map[string]string{}
	}
	return st
}
