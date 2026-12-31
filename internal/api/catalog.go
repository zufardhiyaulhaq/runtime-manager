package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// Catalog writes answer in this order, so a client can predict the result:
//
//	404  the addon (or the version, overlay) does not exist
//	409  the addon is owned by a catalog source, not by the API
//	412  If-Match is stale
//	422  the body breaks a catalog rule
//
// The owner check runs inside the write transaction, on a locked addon row,
// so a sync that takes ownership in between is seen. The body is checked
// before the transaction, but its answer is held until the owner and
// If-Match checks pass.
//
// An addon of a configured catalog source takes 409 for every write but 2,
// which clean up after the source: DELETE of a missing version, and DELETE of the
// addon when all its versions are missing. Both still answer 409 while an
// instance uses what they would delete. An addon of a source that is not
// configured any more is released (catalog.Released): the API may change
// it, and the first write makes "api" its source in the same transaction.

// ownedAddon is an addon that a write locked. released means that its source was
// gone at that time, so the API takes it over.
type ownedAddon struct {
	store.Addon
	released bool
}

// writeOwned locks the addon in tx and refuses the write when a catalog source
// of the config or of the API owns it (*catalog.OwnedError). exclusive is true for
// a write to the addon itself. It returns the addon as it was locked, also with
// that error. When the sources cannot be read, nobody knows the owner, so the
// write fails.
func (s *Server) writeOwned(tx *store.Tx, addon string, exclusive bool) (ownedAddon, error) {
	a, err := tx.LockAddon(addon, exclusive)
	if err != nil {
		return ownedAddon{Addon: a}, err
	}
	known := func(string) bool { return false }
	if s.d.Catalog != nil {
		if known, err = s.d.Catalog.Known(tx); err != nil {
			return ownedAddon{Addon: a}, err
		}
	}
	return ownedAddon{a, catalog.Released(a, known)}, catalog.CheckOwner(a, known)
}

// claim makes the API the owner of a released addon, and of its overlays
// that came from the old source, in the write's transaction. Call it after
// the write: it gives the rows it changes a new rv, and the write's If-Match
// must see the rv the client read.
func (s *Server) claim(tx *store.Tx, a ownedAddon) error {
	if !a.released {
		return nil
	}
	return tx.SetAddonSource(a.Name, a.Source, "api")
}

// versionsMissing reports whether a version of the addon is missing. With
// version "", it reports whether every version of the addon is missing (true
// for an addon with no version).
func versionsMissing(tx *store.Tx, addon, version string) (bool, error) {
	vs, err := tx.VersionsOf(addon)
	if err != nil {
		return false, err
	}
	found := version == ""
	for _, v := range vs {
		if version != "" && v.Version != version {
			continue
		}
		found = true
		if v.Status != "missing" {
			return false, nil
		}
	}
	return found, nil
}

// invalidFirst is what an update does with a body that failed its check:
// 412 when If-Match is stale, else the 422. It returns nil for a valid body.
func invalidFirst(bad error, ifMatch, currentRV int64) error {
	switch {
	case bad == nil:
		return nil
	case ifMatch != currentRV:
		return store.ErrConflict
	}
	return bad
}

func (s *Server) listAddons(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListAddons(r.Context(), p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) getAddon(w http.ResponseWriter, r *http.Request) {
	a, err := s.d.Store.GetAddon(r.Context(), r.PathValue("a"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, a.RV)
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) createAddon(w http.ResponseWriter, r *http.Request) {
	var a store.Addon
	if !decode(w, r, &a) {
		return
	}
	if err := catalog.CheckAddon(a); err != nil {
		s.storeErr(w, r, err)
		return
	}
	a.Source = "api"
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if a, err = tx.CreateAddon(a); err != nil {
			return err
		}
		return audit(tx, r, "create", "addon", a.Name, nil, a)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, a.RV)
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) updateAddon(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetAddon(r.Context(), r.PathValue("a"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	a, ok := patch(w, r, cur, "name", "source", "created_at", "updated_at")
	if !ok {
		return
	}
	if a.Type != cur.Type && !s.notInUse(w, r, cur.Name, "", "addon "+cur.Name+" has instances; its type cannot change") {
		return
	}
	bad := catalog.CheckAddon(a)
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		locked, err := s.writeOwned(tx, cur.Name, true)
		if err != nil {
			return err
		}
		if err := invalidFirst(bad, rv, cur.RV); err != nil {
			return err
		}
		a.Source = "api" // the API owns what it writes
		if a, err = tx.UpdateAddon(a, rv); err != nil {
			return err
		}
		if err := s.claim(tx, locked); err != nil {
			return err
		}
		return audit(tx, r, "update", "addon", a.Name, cur, a)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, a.RV)
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) deleteAddon(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	name := r.PathValue("a")
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		_, err := s.writeOwned(tx, name, true)
		if errors.Is(err, catalog.ErrOwned) {
			// A source's addon that is gone from it (every version
			// missing) may be deleted.
			retired, verr := versionsMissing(tx, name, "")
			if verr != nil {
				return verr
			}
			if retired {
				err = nil
			}
		}
		if err != nil {
			return err
		}
		if err := tx.DeleteAddon(name, rv); err != nil {
			return err
		}
		return audit(tx, r, "delete", "addon", name, nil, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listAddonVersions(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListAddonVersions(r.Context(), r.PathValue("a"), p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) getAddonVersion(w http.ResponseWriter, r *http.Request) {
	v, err := s.d.Store.GetAddonVersion(r.Context(), r.PathValue("a"), r.PathValue("v"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, v.RV)
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) createAddonVersion(w http.ResponseWriter, r *http.Request) {
	var v store.AddonVersion
	if !decode(w, r, &v) {
		return
	}
	v.Addon = r.PathValue("a")
	bad := catalog.CheckVersion(v)
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		locked, err := s.writeOwned(tx, v.Addon, false)
		if err != nil {
			return err
		}
		if bad != nil {
			return bad
		}
		if v, err = tx.CreateAddonVersion(v); err != nil {
			return err
		}
		if err := s.claim(tx, locked); err != nil {
			return err
		}
		return audit(tx, r, "create", "addon_version", v.Addon+"/"+v.Version, nil, v)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, v.RV)
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) updateAddonVersion(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetAddonVersion(r.Context(), r.PathValue("a"), r.PathValue("v"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	v, ok := patch(w, r, cur, "addon", "version", "created_at", "updated_at")
	if !ok {
		return
	}
	// What a version installs is fixed once instances run it: a change would
	// rewrite every Application with no Operation. Status, the k8s range and
	// the secret list stay editable.
	if !sameJSON(
		[]any{cur.Artifact, cur.DefaultValues, cur.ValuesSchema, cur.ArgoCD},
		[]any{v.Artifact, v.DefaultValues, v.ValuesSchema, v.ArgoCD}) &&
		!s.notInUse(w, r, cur.Addon, cur.Version, "version "+cur.Addon+"/"+cur.Version+" has instances; create a new version instead") {
		return
	}
	bad := catalog.CheckVersion(v)
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		locked, err := s.writeOwned(tx, cur.Addon, false)
		if err != nil {
			return err
		}
		if err := invalidFirst(bad, rv, cur.RV); err != nil {
			return err
		}
		if v, err = tx.UpdateAddonVersion(v, rv); err != nil {
			return err
		}
		if err := s.claim(tx, locked); err != nil {
			return err
		}
		return audit(tx, r, "update", "addon_version", v.Addon+"/"+v.Version, cur, v)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, v.RV)
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) deleteAddonVersion(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	a, v := r.PathValue("a"), r.PathValue("v")
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		locked, err := s.writeOwned(tx, a, false)
		if errors.Is(err, catalog.ErrOwned) {
			// A version gone from its source (missing) may be deleted
			// from a source's addon.
			missing, verr := versionsMissing(tx, a, v)
			if verr != nil {
				return verr
			}
			if missing {
				err = nil
			}
		}
		if err != nil {
			return err
		}
		if err := tx.DeleteAddonVersion(a, v, rv); err != nil {
			return err
		}
		if err := s.claim(tx, locked); err != nil {
			return err
		}
		return audit(tx, r, "delete", "addon_version", a+"/"+v, nil, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listOverlays(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListOverlays(r.Context(), r.PathValue("a"), p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) getOverlay(w http.ResponseWriter, r *http.Request) {
	o, err := s.d.Store.GetOverlay(r.Context(), r.PathValue("a"), r.PathValue("o"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, o.RV)
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) createOverlay(w http.ResponseWriter, r *http.Request) {
	var o store.Overlay
	if !decode(w, r, &o) {
		return
	}
	o.Addon, o.Source = r.PathValue("a"), "api"
	bad := catalog.CheckOverlay(o)
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		locked, err := s.writeOwned(tx, o.Addon, false)
		if err != nil {
			return err
		}
		if bad != nil {
			return bad
		}
		if o, err = tx.CreateOverlay(o); err != nil {
			return err
		}
		if err := s.claim(tx, locked); err != nil {
			return err
		}
		return audit(tx, r, "create", "overlay", o.Addon+"/"+o.Name, nil, o)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, o.RV)
	writeJSON(w, http.StatusCreated, o)
}

func (s *Server) updateOverlay(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetOverlay(r.Context(), r.PathValue("a"), r.PathValue("o"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	o, ok := patch(w, r, cur, "addon", "name", "source", "created_at", "updated_at")
	if !ok {
		return
	}
	o.Source = "api" // the API owns what it writes
	bad := catalog.CheckOverlay(o)
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		locked, err := s.writeOwned(tx, cur.Addon, false)
		if err != nil {
			return err
		}
		if err := invalidFirst(bad, rv, cur.RV); err != nil {
			return err
		}
		if o, err = tx.UpdateOverlay(o, rv); err != nil {
			return err
		}
		if err := s.claim(tx, locked); err != nil {
			return err
		}
		return audit(tx, r, "update", "overlay", o.Addon+"/"+o.Name, cur, o)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, o.RV)
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) deleteOverlay(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	a, o := r.PathValue("a"), r.PathValue("o")
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		locked, err := s.writeOwned(tx, a, false)
		if err != nil {
			return err
		}
		if err := tx.DeleteOverlay(a, o, rv); err != nil {
			return err
		}
		if err := s.claim(tx, locked); err != nil {
			return err
		}
		return audit(tx, r, "delete", "overlay", a+"/"+o, nil, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// notInUse writes 409 with msg and returns false when instances use the addon
// (or the version, when given).
func (s *Server) notInUse(w http.ResponseWriter, r *http.Request, addon, version, msg string) bool {
	used, err := s.d.Store.InUse(r.Context(), addon, version)
	if err != nil {
		s.storeErr(w, r, err)
		return false
	}
	if used {
		WriteProblem(w, http.StatusConflict, "", msg)
		return false
	}
	return true
}

// sameJSON compares two values by their JSON form.
func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return jsonEqual(x, y)
}
