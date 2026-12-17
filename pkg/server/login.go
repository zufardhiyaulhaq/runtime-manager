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
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/statictoken"
)

// Without auth.oidc there is nothing to set the session limits, so a session
// of a static token has the defaults of auth.oidc.
const (
	tokenSessionMaxAge = 12 * time.Hour
	tokenSessionIdle   = 2 * time.Hour
)

// loginParts is the browser login: the login flow and the Authenticator of
// its session cookie, and with auth.oidc also the provider and the
// Authenticator of its JWTs. It is nil with no auth.oidc and no static token,
// because then nobody can log in.
type loginParts struct {
	flow     *login.Flow
	session  adapter.Authenticator // the session cookie
	provider *oidc.Provider        // nil without auth.oidc
	bearer   adapter.Authenticator // our-issuer JWTs; nil without auth.oidc
}

// buildLogin wires the login of cfg.Auth. The provider is not ready until its
// Run works; Run sets the oidc_ready gauge.
func buildLogin(cfg *config.Config, st *store.Store, m *metrics.M, log *slog.Logger, retry time.Duration) *loginParts {
	o, tokens := cfg.Auth.OIDC, staticTokens(cfg)
	if o == nil && len(tokens) == 0 {
		return nil
	}
	flow := &login.Flow{Store: st, ExternalURL: cfg.ExternalURL, Tokens: tokens, Key: cfg.Credentials.DBKey,
		MaxAge: tokenSessionMaxAge, Idle: tokenSessionIdle, Metrics: m, Logger: log}
	if o == nil {
		return &loginParts{flow: flow, session: flow.Authenticator()}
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
	flow.Provider, flow.ClientID, flow.ClientSecret = p, o.ClientID, o.ClientSecret
	flow.Scopes, flow.Claims = o.Scopes, claims
	flow.MaxAge, flow.Idle = o.SessionMaxAge, o.SessionIdleTimeout
	return &loginParts{flow: flow, session: flow.Authenticator(), provider: p,
		bearer: oidc.New(oidc.Options{Provider: p, Audiences: o.Audiences, Claims: claims})}
}

// authChain is the Authenticator order: the WithAuthenticator ones, oidc,
// the static tokens, then the session cookie. The session Authenticator
// ignores a request with an Authorization: Bearer header, so one request
// carries one login.
func authChain(added []adapter.Authenticator, static adapter.Authenticator, lp *loginParts) []adapter.Authenticator {
	chain := append([]adapter.Authenticator(nil), added...)
	if lp != nil && lp.bearer != nil {
		chain = append(chain, lp.bearer)
	}
	chain = append(chain, static)
	if lp != nil {
		chain = append(chain, lp.session)
	}
	return chain
}

// staticTokens are the tokens of auth.static_tokens.
func staticTokens(cfg *config.Config) []statictoken.Token {
	var tokens []statictoken.Token
	for _, t := range cfg.Auth.StaticTokens {
		tokens = append(tokens, statictoken.Token{Name: t.Name, Token: t.Token, Groups: t.Groups})
	}
	return tokens
}
