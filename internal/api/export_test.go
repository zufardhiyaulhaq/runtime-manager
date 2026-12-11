package api

import (
	"io"
	"log/slog"
	"net/http"
)

// StoreErrForTest writes the problem that the API's error mappers write for
// err: storeErr, which instErr and opsErr fall back to.
func StoreErrForTest(w http.ResponseWriter, r *http.Request, err error) {
	s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.instErr(w, r, err)
}
