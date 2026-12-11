package api

import (
	"errors"
	"io"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// maxCallbackBody is the largest approval callback body.
const maxCallbackBody = 64 << 10

// opID returns the operation id of the path. An id that is not a UUID gets
// 404 at once, with no database query.
func opID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !store.ValidOperationID(id) {
		WriteProblem(w, http.StatusNotFound, "", "operation not found")
		return "", false
	}
	return id, true
}

// cancelOperation ends a WAITING_APPROVAL Operation CANCELLED. The route
// needs read; the approval service checks the role of the original write.
func (s *Server) cancelOperation(w http.ResponseWriter, r *http.Request) {
	if s.d.Approval == nil {
		WriteProblem(w, http.StatusNotImplemented, "", "approval is not set up on this server")
		return
	}
	id, ok := opID(w, r)
	if !ok {
		return
	}
	op, err := s.d.Approval.Cancel(r.Context(), PrincipalFrom(r.Context()), id)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, op)
	case errors.Is(err, approval.ErrNotFound):
		WriteProblem(w, http.StatusNotFound, "", "operation not found")
	case errors.Is(err, approval.ErrForbidden):
		WriteProblem(w, http.StatusForbidden, "", "your role does not allow cancelling this operation")
	case errors.Is(err, approval.ErrNotWaiting):
		WriteProblem(w, http.StatusConflict, "", err.Error())
	default:
		s.storeErr(w, r, err)
	}
}

// approvalCallback takes a signed decision from a gate. It needs no login:
// the gate's signature is the check. The answer never says why a signature
// failed.
func (s *Server) approvalCallback(w http.ResponseWriter, r *http.Request) {
	if s.d.Approval == nil {
		WriteProblem(w, http.StatusNotImplemented, "", "approval is not set up on this server")
		return
	}
	id, ok := opID(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCallbackBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			WriteProblem(w, http.StatusRequestEntityTooLarge, "", "the callback body is larger than 64 KiB")
			return
		}
		WriteProblem(w, http.StatusBadRequest, "", "could not read the callback body")
		return
	}
	err = s.d.Approval.Callback(r.Context(), id, r.Header, body)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, approval.ErrBadSignature):
		WriteProblem(w, http.StatusUnauthorized, "", "invalid callback signature")
	case errors.Is(err, approval.ErrNotFound):
		WriteProblem(w, http.StatusNotFound, "", "operation not found")
	case errors.Is(err, approval.ErrNotWaiting):
		WriteProblem(w, http.StatusConflict, "", "the operation is not waiting for approval")
	default:
		// A busy decision limit, a busy cluster lock or a database error. The
		// approval service has logged it. The gate may send the callback
		// again; the poller also retries.
		w.Header().Set("Retry-After", "30")
		WriteProblem(w, http.StatusServiceUnavailable, "", "the decision could not be applied now; send the callback again later")
	}
}
