package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterops"
)

// decodeOptional is decode, but an empty body is the zero value.
func decodeOptional(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		WriteProblem(w, http.StatusBadRequest, "", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func (s *Server) opsErr(w http.ResponseWriter, r *http.Request, err error) {
	var oe *clusterops.Error
	if errors.As(err, &oe) {
		WriteProblem(w, oe.Status, "", oe.Msg)
		return
	}
	s.storeErr(w, r, err)
}

func (s *Server) putArgoCDAuth(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	var req clusterops.AuthRequest
	if !decodeOptional(w, r, &req) {
		return
	}
	c, err := s.d.ClusterOps.SetAuth(r.Context(), PrincipalFrom(r.Context()), r.PathValue("c"), rv, req)
	if err != nil {
		s.opsErr(w, r, err)
		return
	}
	SetETag(w, c.RV)
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) rotateClusterToken(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	var req struct {
		Access struct {
			Kubeconfig string `json:"kubeconfig"`
		} `json:"access"`
	}
	if !decodeOptional(w, r, &req) {
		return
	}
	in, err := clusterops.DecodeInput(nil, req.Access.Kubeconfig)
	if err != nil {
		s.opsErr(w, r, err)
		return
	}
	c, err := s.d.ClusterOps.Rotate(r.Context(), PrincipalFrom(r.Context()), r.PathValue("c"), rv, in)
	if err != nil {
		s.opsErr(w, r, err)
		return
	}
	SetETag(w, c.RV)
	writeJSON(w, http.StatusOK, c)
}
