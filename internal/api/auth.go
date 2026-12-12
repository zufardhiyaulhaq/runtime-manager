package api

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

type principalKey struct{}

// PrincipalFrom returns the caller set by the auth middleware.
func PrincipalFrom(ctx context.Context) adapter.Principal {
	p, _ := ctx.Value(principalKey{}).(adapter.Principal)
	return p
}

// authenticate runs the chain; the first Authenticator that recognises the
// request wins. A request to an anonymous route goes on with no principal.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAnonymous(r) {
			next.ServeHTTP(w, r)
			return
		}
		for _, a := range s.d.Authenticators {
			p, ok, err := a.Authenticate(r)
			if err != nil {
				// The error says what failed; the request's credential,
				// cookie and headers are never logged.
				s.log.Warn("authentication failed", "authenticator", a.Name(), "err", err.Error())
				WriteProblem(w, http.StatusUnauthorized, "", "authentication failed")
				return
			}
			if ok {
				if lw, isLog := w.(*logWriter); isLog {
					lw.subject = p.Subject
				}
				if detail := s.csrfRefusal(r, p); detail != "" {
					WriteProblem(w, http.StatusForbidden, "", detail)
					return
				}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
				return
			}
		}
		needLogin(w)
	})
}

// csrfRefusal checks a change (POST, PUT, PATCH, DELETE) made with a
// credential the browser sends by itself, that is a principal with a
// CSRFToken. The request must carry the token in X-CSRF-Token and, when it
// has an Origin header, come from ExternalURL. It returns why the request is
// refused, or "" when it may go on. With no ExternalURL the Origin is not
// compared.
func (s *Server) csrfRefusal(r *http.Request, p adapter.Principal) string {
	if p.CSRFToken == "" {
		return ""
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return ""
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(p.CSRFToken)) != 1 {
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

// authorize checks the caller's role. An anonymous route skips it. Any other
// route also needs a principal, so a request that got past authenticate
// without one is still refused. A self route needs only the principal.
func (s *Server) authorize(act adapter.Action, next http.HandlerFunc) http.HandlerFunc {
	if act == ActionAnonymous {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Context().Value(principalKey{}).(adapter.Principal); !ok {
			needLogin(w)
			return
		}
		if act == ActionSelf {
			next(w, r)
			return
		}
		if !s.d.Authorizer.Allow(PrincipalFrom(r.Context()), act) {
			WriteProblem(w, http.StatusForbidden, "", "your role does not allow "+string(act))
			return
		}
		next(w, r)
	}
}

// allowed reports whether the caller may do act (for checks inside a handler).
func (s *Server) allowed(r *http.Request, act adapter.Action) bool {
	return s.d.Authorizer.Allow(PrincipalFrom(r.Context()), act)
}
