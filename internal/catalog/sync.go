package catalog

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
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

// Syncer reads the configured catalog sources and applies what they hold.
// The leader calls Sync; the API lists Statuses.
type Syncer struct {
	Store *store.Store
	// Sources are the configured catalog sources by name.
	Sources map[string]adapter.CatalogSource
	// Types gives the configured type of each source, for
	// GET /v1/catalog-sources.
	Types map[string]string
	// Now is time.Now when nil.
	Now func() time.Time
}

// Status is one row of GET /v1/catalog-sources.
type Status struct {
	Type string `json:"type"`
	store.SyncStatus
}

func (s *Syncer) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// Has reports whether a catalog source has the name.
func (s *Syncer) Has(name string) bool {
	_, ok := s.Sources[name]
	return ok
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
func (s *Syncer) Sync(ctx context.Context, name string, full bool) error {
	src, ok := s.Sources[name]
	if !ok {
		return fmt.Errorf("catalog source %q: %w", name, ErrUnknownSource)
	}
	now := s.now()
	prev, err := s.Store.GetSyncStatus(ctx, store.SyncCatalog, name)
	if err != nil {
		return err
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
		return errors.Join(failed, s.finish(ctx, prev, store.SyncStatus{Error: err.Error(), Errors: prev.Errors, LastAttemptAt: &now}))
	}
	if !changed {
		return s.finish(ctx, prev, store.SyncStatus{Revision: snap.Revision, Errors: prev.Errors, LastAttemptAt: &now, LastSuccessAt: &now})
	}
	parsed, bad := Parse(snap)
	if len(parsed) == 0 && len(bad) == 0 {
		// Files but no addon folder: most likely a wrong path, or a commit
		// that moved the folder. Applying it would mark every version
		// missing and delete every overlay, so it counts as a failed fetch
		// and nothing changes.
		msg := "no addons/<addon>/ folder under the source path"
		failed := fmt.Errorf("catalog source %s: %s", name, msg)
		return errors.Join(failed, s.finish(ctx, prev, store.SyncStatus{Error: msg, Errors: prev.Errors, LastAttemptAt: &now}))
	}
	for n, e := range bad {
		parsed[n] = AddonFiles{Err: e}
	}
	res, err := Apply(ctx, s.Store, name, parsed, snap.Revision, s.Has)
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		failed := fmt.Errorf("catalog source %s: apply: %w", name, err)
		return errors.Join(failed, s.finish(ctx, prev, store.SyncStatus{Error: "apply: " + err.Error(), Errors: prev.Errors, LastAttemptAt: &now}))
	}
	return s.finish(ctx, prev, store.SyncStatus{Revision: snap.Revision, Errors: res.Errors, LastAttemptAt: &now, LastSuccessAt: &now})
}

// finish writes the new status of a source and, when its errors changed
// from prev and something fails, one catalog.sync_failed event.
func (s *Syncer) finish(ctx context.Context, prev, next store.SyncStatus) error {
	next.Kind, next.Name = store.SyncCatalog, prev.Name
	if next.Errors == nil {
		next.Errors = map[string]string{}
	}
	if err := s.Store.PutSyncStatus(ctx, next); err != nil {
		return err
	}
	failing := next.Error != "" || len(next.Errors) > 0
	if !failing || (next.Error == prev.Error && maps.Equal(next.Errors, prev.Errors)) {
		return nil
	}
	addons := make([]string, 0, len(next.Errors))
	for a := range next.Errors {
		addons = append(addons, a)
	}
	sort.Strings(addons)
	return s.Store.InTx(ctx, func(tx *store.Tx) error {
		return tx.Event("catalog.sync_failed", "catalog_source", next.Name,
			map[string]any{"source": next.Name, "error": next.Error, "addons_with_errors": addons})
	})
}

// Statuses lists every configured catalog source by name with the result of
// its last sync. A source not synced yet has no times and no error.
func (s *Syncer) Statuses(ctx context.Context) ([]Status, error) {
	rows, err := s.Store.ListSyncStatus(ctx, store.SyncCatalog)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]store.SyncStatus, len(rows))
	for _, r := range rows {
		byName[r.Name] = r
	}
	names := make([]string, 0, len(s.Sources))
	for n := range s.Sources {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]Status, 0, len(names))
	for _, n := range names {
		st, ok := byName[n]
		if !ok {
			st = store.SyncStatus{Kind: store.SyncCatalog, Name: n}
		}
		if st.Errors == nil {
			st.Errors = map[string]string{}
		}
		out = append(out, Status{Type: s.Types[n], SyncStatus: st})
	}
	return out, nil
}
