package api

import (
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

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
