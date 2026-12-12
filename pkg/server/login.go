package server

import (
	"log/slog"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/login"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/metrics"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/oidc"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/session"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/statictoken"
)

// loginParts is the login of auth.oidc: the provider, the browser login and
// the 2 Authenticators. It is nil when auth.oidc is not set.
type loginParts struct {
	provider *oidc.Provider
	flow     *login.Flow
	bearer   adapter.Authenticator // our-issuer JWTs
	session  adapter.Authenticator // the session cookie
}

// buildLogin wires the login of cfg.Auth.OIDC. The provider is not ready
// until its Run works; Run sets the oidc_ready gauge.
func buildLogin(cfg *config.Config, st *store.Store, m *metrics.M, log *slog.Logger, retry time.Duration) *loginParts {
	o := cfg.Auth.OIDC
	if o == nil {
		return nil
	}
	// No HTTPClient: the provider's own has the 10 s limit and the
	// same-host redirect rule.
	p := oidc.NewProvider(oidc.ProviderOptions{Issuer: o.Issuer, RetryEvery: retry, Logger: log,
		OnReady: func(ok bool) {
			v := 0.0
			if ok {
				v = 1
			}
			m.OIDCReady.Set(v)
		}})
	claims := oidc.Claims{Subject: o.SubjectClaim, Groups: o.GroupsClaim}
	flow := &login.Flow{Store: st, Provider: p, ClientID: o.ClientID, ClientSecret: o.ClientSecret,
		ExternalURL: cfg.ExternalURL, Scopes: o.Scopes, Claims: claims,
		MaxAge: o.SessionMaxAge, Idle: o.SessionIdleTimeout, Metrics: m, Logger: log}
	return &loginParts{provider: p, flow: flow,
		bearer:  oidc.New(oidc.Options{Provider: p, Audiences: o.Audiences, Claims: claims}),
		session: session.New(flow.Lookup, flow.Secure())}
}

// authChain is the Authenticator order: the WithAuthenticator ones, oidc,
// the static tokens, then the session cookie. The session Authenticator
// ignores a request with an Authorization: Bearer header, so one request
// carries one login.
func authChain(added []adapter.Authenticator, static adapter.Authenticator, lp *loginParts) []adapter.Authenticator {
	chain := append([]adapter.Authenticator(nil), added...)
	if lp != nil {
		chain = append(chain, lp.bearer)
	}
	chain = append(chain, static)
	if lp != nil {
		chain = append(chain, lp.session)
	}
	return chain
}

// staticTokens is the Authenticator of auth.static_tokens.
func staticTokens(cfg *config.Config) adapter.Authenticator {
	var tokens []statictoken.Token
	for _, t := range cfg.Auth.StaticTokens {
		tokens = append(tokens, statictoken.Token{Name: t.Name, Token: t.Token, Groups: t.Groups})
	}
	return statictoken.New(tokens)
}
