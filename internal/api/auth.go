package api

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/login"
)

// callerKey holds the CSRF token of a logged-in caller: "" for a bearer
// token. A request with no login has no value.
type callerKey struct{}

// authenticate lets a request go on when it is logged in, or when its route
// is open.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isOpen(r) {
			next.ServeHTTP(w, r)
			return
		}
		csrf, ok, err := s.d.Login.Check(r)
		if err != nil {
			// The error says what failed; the request's credential, cookie
			// and headers are never logged.
			s.log.Warn("authentication failed", "err", err.Error())
			WriteProblem(w, http.StatusUnauthorized, "", "authentication failed")
			return
		}
		if !ok {
			needLogin(w)
			return
		}
		if lw, isLog := w.(*logWriter); isLog {
			lw.actor = login.Actor
		}
		if detail := s.csrfRefusal(r, csrf); detail != "" {
			WriteProblem(w, http.StatusForbidden, "", detail)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, csrf)))
	})
}

// csrfRefusal checks a change (POST, PUT, PATCH, DELETE) made with a
// session cookie, which the browser sends by itself: want is then the CSRF
// token of the session, and "" for a bearer token. The request must carry it
// in X-CSRF-Token and, when it has an Origin header, come from ExternalURL. It returns why the request is
// refused, or "" when it may go on. With no ExternalURL the Origin is not
// compared.
func (s *Server) csrfRefusal(r *http.Request, want string) string {
	if want == "" {
		return ""
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return ""
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(want)) != 1 {
		return "missing or wrong X-CSRF-Token header"
	}
	if s.d.ExternalURL == "" {
		return ""
	}
	// A browser sends "Origin: null" from a sandboxed or opaque origin; it
	// never equals ExternalURL. The scheme and host compare without case.
	for _, o := range r.Header.Values("Origin") {
		if o == "null" || !strings.EqualFold(o, s.d.ExternalURL) {
			return "cross-origin request refused"
		}
	}
	return ""
}

func needLogin(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="runtime-manager"`)
	WriteProblem(w, http.StatusUnauthorized, "", "log in")
}

// requireLogin guards a route that is not open. authenticate has let only
// logged-in requests through already; this refuses one that got past it.
func requireLogin(rt route, next http.HandlerFunc) http.HandlerFunc {
	if rt.open {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Context().Value(callerKey{}).(string); !ok {
			needLogin(w)
			return
		}
		next(w, r)
	}
}
