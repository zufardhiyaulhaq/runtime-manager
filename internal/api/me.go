package api

import "net/http"

// getMe answers the CSRF token of a browser session, so the UI also learns
// from it whether it is logged in. csrf_token is null for a bearer token.
func (s *Server) getMe(w http.ResponseWriter, r *http.Request) {
	var csrf *string
	if v, _ := r.Context().Value(callerKey{}).(string); v != "" {
		csrf = &v
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"csrf_token": csrf})
}
