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
	var ae *adopt.Error
	switch {
	case errors.As(err, &ae):
		WriteProblem(w, ae.Status, "", ae.Msg)
		return
	case err != nil:
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, "")
}
