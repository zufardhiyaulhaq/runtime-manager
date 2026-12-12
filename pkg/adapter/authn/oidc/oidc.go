package oidc

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// skew is the clock difference allowed. The checks use a clock set this far
// back, so a token up to 1 minute past its exp is still accepted. This helps
// when the provider's clock is behind ours.
const skew = time.Minute

// signingAlgs are the asymmetric algorithms go-oidc supports. "none" and
// HS* are never accepted.
var signingAlgs = []string{
	gooidc.RS256, gooidc.RS384, gooidc.RS512,
	gooidc.ES256, gooidc.ES384, gooidc.ES512,
	gooidc.PS256, gooidc.PS384, gooidc.PS512,
	gooidc.EdDSA,
}

// checks is the go-oidc config both token paths share: only signingAlgs,
// and the skew. The caller sets the audience check.
func checks() *gooidc.Config {
	return &gooidc.Config{
		SupportedSigningAlgs: signingAlgs,
		Now:                  func() time.Time { return time.Now().Add(-skew) },
	}
}

// IDTokenVerifier verifies the ID token of a browser login: the same
// algorithms and skew as a bearer token, and aud must hold clientID. An
// empty clientID makes every token fail.
func IDTokenVerifier(p *gooidc.Provider, clientID string) *gooidc.IDTokenVerifier {
	c := checks()
	c.ClientID = clientID
	return p.Verifier(c)
}

// The errors say what failed and never hold the token.
var (
	errNotReady = errors.New("oidc: the identity provider is not ready")
	errExpired  = errors.New("oidc: the token has expired")
	errInvalid  = errors.New("oidc: the token is not valid")
	errAudience = errors.New("oidc: the token audience is not accepted")
)

// Options configure the bearer Authenticator.
type Options struct {
	Provider *Provider
	// Audiences are the accepted aud values; a token needs one of them.
	Audiences []string
	Claims    Claims
}

type authenticator struct{ o Options }

// New returns the bearer JWT Authenticator. It acts only on
// "Authorization: Bearer <jwt>" whose iss (read before any check) is the
// provider's issuer. Any check that fails on such a token is an error.
func New(o Options) adapter.Authenticator { return &authenticator{o: o} }

func (a *authenticator) Name() string { return "oidc" }

func (a *authenticator) Authenticate(r *http.Request) (adapter.Principal, bool, error) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if iss := unverifiedIssuer(raw); !ok || iss == "" || iss != a.o.Provider.o.Issuer {
		return adapter.Principal{}, false, nil
	}
	gp, ok := a.o.Provider.Get()
	if !ok {
		return adapter.Principal{}, false, errNotReady
	}
	c := checks()
	c.SkipClientIDCheck = true // aud is checked against Audiences below
	tok, err := gp.Verifier(c).Verify(r.Context(), raw)
	if err != nil {
		if _, ok := errors.AsType[*gooidc.TokenExpiredError](err); ok {
			return adapter.Principal{}, false, errExpired
		}
		return adapter.Principal{}, false, errInvalid
	}
	if !slices.ContainsFunc(tok.Audience, func(aud string) bool { return slices.Contains(a.o.Audiences, aud) }) {
		return adapter.Principal{}, false, errAudience
	}
	var claims map[string]any
	if err := tok.Claims(&claims); err != nil {
		return adapter.Principal{}, false, errInvalid
	}
	p, err := Principal(claims, a.o.Claims)
	if err != nil {
		return adapter.Principal{}, false, errors.New("oidc: " + err.Error())
	}
	return p, true, nil
}

// unverifiedIssuer returns the iss of a compact JWT without checking
// anything else. It only decides whether the token is ours to check; "" means
// it is not a JWT or has no string iss.
func unverifiedIssuer(raw string) string {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var c struct {
		Iss any `json:"iss"`
	}
	if json.Unmarshal(payload, &c) != nil {
		return ""
	}
	iss, _ := c.Iss.(string)
	return iss
}
