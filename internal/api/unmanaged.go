package api

import (
	"errors"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adopt"
)

// listUnmanagedClusters lists the ArgoCD records runtime-manager does not
// manage, with whether each can be adopted.
func (s *Server) listUnmanagedClusters(w http.ResponseWriter, r *http.Request) {
	items, err := s.d.Adopt.Unmanaged(r.Context(), r.PathValue("i"))
	if err != nil {
		s.adoptErr(w, r, err)
		return
	}
	writeList(w, items, "")
}

// adoptCluster adopts the cluster of an ArgoCD record. With dry_run=true it
// answers what would happen and writes nothing.
func (s *Server) adoptCluster(w http.ResponseWriter, r *http.Request) {
	dryRun := false
	switch r.URL.Query().Get("dry_run") {
	case "", "false":
	case "true":
		dryRun = true
	default:
		WriteProblem(w, http.StatusBadRequest, "", "dry_run must be true or false")
		return
	}
	var req adopt.Request
	if !decode(w, r, &req) {
		return
	}
	c, plan, created, err := s.d.Adopt.Adopt(r.Context(), PrincipalFrom(r.Context()), r.PathValue("c"), req, dryRun)
	switch {
	case err != nil:
		s.adoptErr(w, r, err)
		return
	case plan != nil:
		writeJSON(w, http.StatusOK, plan)
		return
	}
	SetETag(w, c.RV)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, c)
}

func (s *Server) adoptErr(w http.ResponseWriter, r *http.Request, err error) {
	var ae *adopt.Error
	if errors.As(err, &ae) {
		WriteProblem(w, ae.Status, "", ae.Msg)
		return
	}
	s.storeErr(w, r, err)
}
