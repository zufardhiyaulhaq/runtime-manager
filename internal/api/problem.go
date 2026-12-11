package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// WriteProblem writes an RFC 9457 problem. An empty title uses the status text.
func WriteProblem(w http.ResponseWriter, status int, title, detail string) {
	if title == "" {
		title = http.StatusText(status)
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "title": title, "status": status, "detail": detail})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// storeErr maps store errors to problems.
func (s *Server) storeErr(w http.ResponseWriter, r *http.Request, err error) {
	var invalid *catalog.Invalid
	switch {
	case errors.Is(err, catalog.ErrOwned):
		WriteProblem(w, http.StatusConflict, "", err.Error())
	case errors.As(err, &invalid):
		WriteProblem(w, http.StatusUnprocessableEntity, invalid.Title, invalid.Detail)
	case errors.Is(err, store.ErrNotFound):
		WriteProblem(w, http.StatusNotFound, "", err.Error())
	case errors.Is(err, store.ErrBadCursor):
		WriteProblem(w, http.StatusBadRequest, "", "invalid cursor")
	case errors.Is(err, store.ErrExists):
		WriteProblem(w, http.StatusConflict, "Already exists", err.Error())
	case errors.Is(err, store.ErrConflict):
		WriteProblem(w, http.StatusPreconditionFailed, "", "the object changed; read it again and retry with its new ETag")
	case errors.Is(err, store.ErrInUse):
		WriteProblem(w, http.StatusConflict, "In use", err.Error())
	case store.IsConcurrentChange(err):
		// A deadlock victim or a serialization failure: the transaction was
		// rolled back and nothing was written. It is not retried here,
		// because some writes call ArgoCD or return values from inside it.
		WriteProblem(w, http.StatusConflict, "", "a concurrent change won; retry the request")
	default:
		s.internal(w, r, err)
	}
}

func (s *Server) internal(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Error("internal error", "method", r.Method, "path", r.URL.Path, "err", err)
	WriteProblem(w, http.StatusInternalServerError, "", "internal error")
}
