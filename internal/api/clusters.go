package api

import (
	"errors"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/login"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

func (s *Server) listClusters(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	origin := r.URL.Query().Get("origin")
	if origin != "" && origin != store.OriginOnboarded && origin != store.OriginAdopted {
		WriteProblem(w, http.StatusBadRequest, "", "origin must be onboarded or adopted")
		return
	}
	items, next, err := s.d.Store.ListClusters(r.Context(), store.ClusterFilter{Origin: origin}, p)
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
	c, created, err := s.d.Onboard.Onboard(r.Context(), login.Actor, req)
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

func (s *Server) getCapabilities(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("c")
	if _, err := s.d.Store.GetCluster(r.Context(), name); err != nil {
		s.storeErr(w, r, err)
		return
	}
	caps, err := s.d.Store.ClusterCapabilities(r.Context(), name)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	type entry struct {
		Instance string `json:"instance"`
		Addon    string `json:"addon"`
		Version  string `json:"version"`
	}
	cats := map[string][]entry{}
	for _, c := range caps {
		cats[c.Category] = append(cats[c.Category], entry{c.Instance, c.Addon, c.Version})
	}
	writeJSON(w, http.StatusOK, struct {
		Cluster    string             `json:"cluster"`
		Categories map[string][]entry `json:"categories"`
	}{name, cats})
}
