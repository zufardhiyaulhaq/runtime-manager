package api

import (
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
)

// listCatalogSources lists the catalog sources of the config and of the API, with
// the result of the last sync of each.
func (s *Server) listCatalogSources(w http.ResponseWriter, r *http.Request) {
	items := []catalog.Status{}
	if s.d.Catalog != nil {
		var err error
		if items, err = s.d.Catalog.Statuses(r.Context()); err != nil {
			s.storeErr(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// syncCatalogSource asks the leader to sync a catalog source soon. It needs
// no login (a git webhook or the service of an http source calls it), so it
// does 2 small things only: it looks the source up, and sends one NOTIFY for a
// source that is there. It does not read the body. The content always comes from the source itself, and the leader
// runs at most one sync per source every 10 s, so many calls cost no more
// than one.
func (s *Server) syncCatalogSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("s")
	var found bool
	if s.d.Catalog != nil {
		var err error
		if found, err = s.d.Catalog.Has(r.Context(), name); err != nil {
			s.storeErr(w, r, err)
			return
		}
	}
	if !found {
		WriteProblem(w, http.StatusNotFound, "", "no catalog source "+name)
		return
	}
	if err := s.d.Store.Notify(r.Context(), catalog.SyncPayload(name)); err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
