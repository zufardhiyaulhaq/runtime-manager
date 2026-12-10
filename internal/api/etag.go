package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// SetETag sets the ETag header from a row's rv.
func SetETag(w http.ResponseWriter, rv int64) {
	w.Header().Set("ETag", strconv.Quote(strconv.FormatInt(rv, 10)))
}

// IfMatch parses If-Match. present=false when the header is absent.
func IfMatch(r *http.Request) (rv int64, present bool, err error) {
	h := strings.TrimSpace(r.Header.Get("If-Match"))
	if h == "" {
		return 0, false, nil
	}
	h = strings.TrimPrefix(h, "W/")
	v, err := strconv.Unquote(h)
	if err != nil {
		v = h
	}
	rv, err = strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, true, fmt.Errorf("If-Match %q is not an ETag from this API", r.Header.Get("If-Match"))
	}
	return rv, true, nil
}

// requireIfMatch writes 428 or 400 and returns ok=false when If-Match is missing or bad.
func requireIfMatch(w http.ResponseWriter, r *http.Request) (int64, bool) {
	rv, present, err := IfMatch(r)
	if err != nil {
		WriteProblem(w, http.StatusBadRequest, "", err.Error())
		return 0, false
	}
	if !present {
		WriteProblem(w, http.StatusPreconditionRequired, "", "send If-Match with the object's ETag")
		return 0, false
	}
	return rv, true
}
