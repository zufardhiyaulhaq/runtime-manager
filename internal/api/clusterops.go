package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterops"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/login"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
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
		if oe.OperationID != "" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(oe.Status)
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "title": http.StatusText(oe.Status), "status": oe.Status, "detail": oe.Msg, "operation_id": oe.OperationID})
			return
		}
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
	c, err := s.d.ClusterOps.SetAuth(r.Context(), login.Actor, r.PathValue("c"), rv, req)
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
	c, err := s.d.ClusterOps.Rotate(r.Context(), login.Actor, r.PathValue("c"), rv, in)
	if err != nil {
		s.opsErr(w, r, err)
		return
	}
	SetETag(w, c.RV)
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) patchArgoCDEndpoint(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	var req clusterops.EndpointRequest
	if !decodeOptional(w, r, &req) {
		return
	}
	c, op, err := s.d.ClusterOps.MoveEndpoint(r.Context(), login.Actor, r.PathValue("c"), rv, req)
	if err != nil {
		s.opsErr(w, r, err)
		return
	}
	status := http.StatusOK
	if op.State == store.OpWaitingApproval {
		status = http.StatusAccepted // the cluster is unchanged
	}
	SetETag(w, c.RV)
	writeJSON(w, status, struct {
		Cluster   store.Cluster   `json:"cluster"`
		Operation store.Operation `json:"operation"`
	}{c, op})
}

func (s *Server) offboardCluster(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	op, err := s.d.ClusterOps.Offboard(r.Context(), login.Actor, r.PathValue("c"), rv, r.URL.Query().Get("mode"))
	if err != nil {
		s.opsErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, op)
}
