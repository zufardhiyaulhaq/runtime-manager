package api

import (
	"context"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

type principalKey struct{}

// PrincipalFrom returns the caller set by the auth middleware.
func PrincipalFrom(ctx context.Context) adapter.Principal {
	p, _ := ctx.Value(principalKey{}).(adapter.Principal)
	return p
}

// authenticate runs the chain; the first Authenticator that recognises the request wins.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, a := range s.d.Authenticators {
			p, ok, err := a.Authenticate(r)
			if err != nil {
				WriteProblem(w, http.StatusUnauthorized, "", "authentication failed")
				return
			}
			if ok {
				if lw, isLog := w.(*logWriter); isLog {
					lw.subject = p.Subject
				}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
				return
			}
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="runtime-manager"`)
		WriteProblem(w, http.StatusUnauthorized, "", "log in with a bearer token")
	})
}

func (s *Server) authorize(act adapter.Action, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
