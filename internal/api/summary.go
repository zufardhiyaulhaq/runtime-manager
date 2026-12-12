package api

import "net/http"

// getSummary answers the counts for the overview page.
func (s *Server) getSummary(w http.ResponseWriter, r *http.Request) {
	sum, err := s.d.Store.Summary(r.Context())
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, sum)
}
