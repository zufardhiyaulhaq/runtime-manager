package api

import (
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// meRoles are the roles /v1/me reports, in order, with the action each needs.
var meRoles = []struct {
	name string
	act  adapter.Action
}{
	{"viewer", adapter.ActionRead},
	{"operator", adapter.ActionWriteInstance},
	{"admin", adapter.ActionAdmin},
}

// getMe answers who the caller is. The roles come from the Authorizer, so a
// private Authorizer gives the right answer too. csrf_token is null for a
// caller with no CSRF token (a bearer token).
func (s *Server) getMe(w http.ResponseWriter, r *http.Request) {
	p := PrincipalFrom(r.Context())
	roles := []string{}
	for _, role := range meRoles {
		if s.d.Authorizer.Allow(p, role.act) {
			roles = append(roles, role.name)
		}
	}
	groups := append([]string{}, p.Groups...)
	var csrf *string
	if p.CSRFToken != "" {
		csrf = &p.CSRFToken
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"subject": p.Subject, "groups": groups, "roles": roles, "csrf_token": csrf})
}
