package api

import (
	"errors"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
)

func (s *Server) listClusters(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListClusters(r.Context(), p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) getCluster(w http.ResponseWriter, r *http.Request) {
	c, err := s.d.Store.GetCluster(r.Context(), r.PathValue("c"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, c.RV)
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) onboardCluster(w http.ResponseWriter, r *http.Request) {
	var req onboard.Request
	if !decode(w, r, &req) || !validName(w, "cluster name", req.Name) {
		return
	}
	c, created, err := s.d.Onboard.Onboard(r.Context(), PrincipalFrom(r.Context()), req)
	var oe *onboard.Error
	switch {
	case errors.As(err, &oe):
		WriteProblem(w, oe.Status, "", oe.Msg)
		return
	case err != nil:
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, c.RV)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, c)
}
