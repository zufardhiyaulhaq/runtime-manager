package catalog

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// Result is what one Apply did. Changed lists the addons whose rows it wrote,
// by name. Errors maps an addon to why it was left as it was. TakenOver maps
// an addon this source took over to its old owner, a source that is not
// configured any more.
type Result struct {
	Changed   []string
	Errors    map[string]string
	TakenOver map[string]string
}

// afterAddons, when set (by a test), runs after the addon transactions and
// before the audit row.
var afterAddons func()

// Actor is the audit actor of the changes a sync of catalog source name
// writes.
func Actor(source string) string { return "catalog:" + source }

// ownedError is an addon of another owner: another source, or the API.
type ownedError struct{ owner string }

func (e *ownedError) Error() string { return "owned by " + e.owner }

// KnownSources reads which catalog sources there are, see Syncer.Known.
type KnownSources func(tx *store.Tx) (func(name string) bool, error)

// Apply writes the parsed addons of catalog source source to the store
// (D9). Each addon is one transaction, all or nothing:
//
//   - an entry with Err set keeps its last good state, and Err is reported;
//   - an addon owned by the API or by another source is skipped
//     and reported ("owned by <owner>");
//   - an addon owned by a source that is gone (known says
//     no; the source was removed or renamed) is taken over: its source, and
//     the source of its overlays of the old owner, become this source, and
//     the audit row names it under taken_over;
//   - present files are written when they differ from the stored rows (an
//     unchanged row is not written, so its rv stays and no NOTIFY is sent);
//   - a version in the store but not in parsed becomes missing; its row
//     stays;
//   - an overlay of this source that is not in parsed is deleted;
//   - an addon of this source that is not in parsed keeps its row and its
//     overlays: all its versions become missing. Deleting its overlays
//     would change the values of its running Applications.
//
// Nothing is uninstalled: no instance row is read or written. A changed or
// deleted overlay still changes the values of the running Applications it
// matches. When rows
// changed, one audit row (actor catalog:<source>, action sync) and one
// catalog.synced event are written at the end, with the revision and the
// changed addons. An error that is not caused by one addon's rows (for
// example the database is down) stops Apply and is returned; the addons
// written before it are in the audit row too.
//
// guard, when set, runs first in the transaction of each addon. Its error stops
// Apply. A sync uses it to write nothing for a source that changed meanwhile.
func Apply(ctx context.Context, st *store.Store, source string, parsed map[string]AddonFiles, rev string, known KnownSources, guard func(*store.Tx) error) (Result, error) {
	res := Result{Errors: map[string]string{}, TakenOver: map[string]string{}}
	names := make([]string, 0, len(parsed))
	for n := range parsed {
		names = append(names, n)
	}
	sort.Strings(names)
	ours, err := st.AddonsOfSource(ctx, source)
	if err != nil {
		return res, err
	}
	var gone []string
	for _, n := range ours {
		if _, ok := parsed[n]; !ok {
			gone = append(gone, n)
		}
	}

	step := func(name string, fn func(tx *store.Tx) (bool, error)) error {
		var changed bool
		err := st.InTx(ctx, func(tx *store.Tx) (err error) {
			if guard != nil {
				if err := guard(tx); err != nil {
					return err
				}
			}
			changed, err = fn(tx)
			return err
		})
		var owned *ownedError
		switch {
		case err == nil:
			if changed {
				res.Changed = append(res.Changed, name)
			}
			return nil
		case errors.As(err, &owned):
			res.Errors[name] = owned.Error()
			return nil
		case ctx.Err() == nil && store.IsDataError(err):
			res.Errors[name] = err.Error()
			return nil
		}
		return fmt.Errorf("addon %s: %w", name, err)
	}

	for _, n := range names {
		af := parsed[n]
		if af.Err != nil {
			res.Errors[n] = af.Err.Error()
			continue
		}
		var from string
		if err = step(n, func(tx *store.Tx) (changed bool, err error) {
			changed, from, err = applyAddon(tx, source, af, known)
			return changed, err
		}); err != nil {
			break
		}
		if _, failed := res.Errors[n]; from != "" && !failed {
			res.TakenOver[n] = from
		}
	}
	if err == nil {
		for _, n := range gone {
			if err = step(n, func(tx *store.Tx) (bool, error) { return retireAddon(tx, source, n) }); err != nil {
				break
			}
		}
	}
	if afterAddons != nil {
		afterAddons()
	}
	sort.Strings(res.Changed)
	if len(res.Changed) > 0 {
		if aerr := record(ctx, st, source, rev, res.Changed, res.TakenOver); aerr != nil {
			err = errors.Join(err, aerr)
		}
	}
	return res, err
}

// recordTimeout bounds the audit write of a sync whose caller stopped.
const recordTimeout = 10 * time.Second

// record writes the audit row and the catalog.synced event of a sync that
// changed rows. The addon transactions are committed already, so it runs
// even when ctx is cancelled (the leader lost its lock, or the process
// stops): without the row the next sync sees no diff, and the change would
// never be audited (D16). A short timeout bounds it.
func record(ctx context.Context, st *store.Store, source, rev string, changed []string, takenOver map[string]string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	data := map[string]any{"revision": rev, "addons": changed}
	if len(takenOver) > 0 {
		data["taken_over"] = takenOver
	}
	return st.InTx(ctx, func(tx *store.Tx) error {
		if err := tx.Audit(store.AuditEntry{Actor: Actor(source), Action: "sync", ObjectKind: "catalog_source", ObjectKey: source, After: data}); err != nil {
			return err
		}
		return tx.Event("catalog.synced", "catalog_source", source, data)
	})
}

// lockOwn locks the addon row (FOR UPDATE, as the API's writes on the addon
// do) and checks that source owns it. found is false when there is no such
// addon. When known is not nil, an addon of a source that is
// gone is taken over (see Apply) and from is its old owner.
func lockOwn(tx *store.Tx, source, name string, known KnownSources) (found bool, from string, err error) {
	cur, err := tx.LockAddon(name, true)
	if errors.Is(err, store.ErrNotFound) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if cur.Source == source {
		return true, "", nil
	}
	if known != nil {
		// After the lock, so a source that was added meanwhile counts.
		is, err := known(tx)
		if err != nil {
			return false, "", err
		}
		if Released(cur, is) {
			return true, cur.Source, tx.SetAddonSource(name, cur.Source, source)
		}
	}
	return true, "", &ownedError{owner: cur.Source}
}

// applyAddon writes one addon folder in tx and reports whether it wrote.
// from is the old owner when it took the addon over.
func applyAddon(tx *store.Tx, source string, af AddonFiles, known KnownSources) (_ bool, from string, _ error) {
	name := af.Addon.Name
	_, from, err := lockOwn(tx, source, name, known)
	if err != nil {
		return false, "", err
	}
	a := af.Addon
	a.Source = source
	// PutAddon inserts a new addon (the insert holds its row lock) or
	// updates this source's addon, which lockOwn holds.
	changed, err := tx.PutAddon(a)
	if err != nil {
		return false, "", err
	}
	changed = changed || from != ""
	mark := func(wrote bool, err error) error {
		changed = changed || wrote
		return err
	}

	cur, err := tx.VersionsOf(name)
	if err != nil {
		return false, "", err
	}
	inGit := map[string]bool{}
	for _, v := range af.Versions {
		inGit[v.Version] = true
	}
	// Order keeps the one-default index valid at every statement: first a
	// version that left the source (a default among them stops being one), then
	// the versions that are not default (an old default is demoted here),
	// and the default one last.
	for _, v := range cur {
		if !inGit[v.Version] {
			if err := mark(tx.MarkVersionMissing(name, v.Version)); err != nil {
				return false, "", err
			}
		}
	}
	for _, last := range []bool{false, true} {
		for _, v := range af.Versions {
			if (v.Status == "default") == last {
				if err := mark(tx.PutAddonVersion(v)); err != nil {
					return false, "", err
				}
			}
		}
	}

	keep := make([]string, 0, len(af.Overlays))
	for _, o := range af.Overlays {
		o.Source = source
		keep = append(keep, o.Name)
		if err := mark(tx.PutOverlay(o)); err != nil {
			return false, "", err
		}
	}
	deleted, err := tx.DeleteOverlaysOfSource(name, source, keep)
	if err != nil {
		return false, "", err
	}
	return changed || len(deleted) > 0, from, nil
}

// retireAddon handles an addon of this source that is gone from it: the row
// and its overlays stay, and its versions become missing.
func retireAddon(tx *store.Tx, source, name string) (bool, error) {
	found, _, err := lockOwn(tx, source, name, nil)
	if err != nil || !found {
		// Deleted or taken by another owner since it was listed: not ours.
		var owned *ownedError
		if errors.As(err, &owned) {
			err = nil
		}
		return false, err
	}
	cur, err := tx.VersionsOf(name)
	if err != nil {
		return false, err
	}
	changed := false
	for _, v := range cur {
		wrote, err := tx.MarkVersionMissing(name, v.Version)
		if err != nil {
			return false, err
		}
		changed = changed || wrote
	}
	return changed, nil
}
