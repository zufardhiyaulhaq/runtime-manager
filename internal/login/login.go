// Package login is the browser login: the authorization code flow with PKCE
// S256 against the OpenID Connect provider, and the login with a static token
// (see TokenLogin). A good login creates a session in the database and sets
// the session cookie that Flow.Authenticator reads.
package login

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/oidc"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/session"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/statictoken"
)

const (
	// stateTTL is how long a started login may take.
	stateTTL = 10 * time.Minute
	// maxPending is the most pending logins kept; a new one evicts the oldest.
	maxPending = 10000
	// exchangeTimeout limits the code exchange with the provider.
	exchangeTimeout = 10 * time.Second
	// callbackPath is where the provider sends the browser back.
	callbackPath = "/auth/callback"
)

// storeTimeout limits the database calls of a login start, so a flood of
// starts on a slow database cannot hold the connection pool for long.
var storeTimeout = 5 * time.Second

// The problem details. They are fixed: the reason of a failure goes to the
// log, never a code, state, token or session id.
const (
	detailNotReady = "the identity provider is not ready; try again later"
	detailRefused  = "the identity provider refused the login"
	detailState    = "the login state is missing or does not match; start the login again"
	detailExchange = "the identity provider did not accept the login; start the login again"
	detailToken    = "the ID token is not valid"
	detailNonce    = "the ID token does not match this login; start the login again"
	detailClaims   = "the ID token claims are not accepted"
	detailInternal = "internal error"
	detailNoLogin  = "login is not configured"
)

// errorCode is the form of a provider error code that may be shown.
var errorCode = regexp.MustCompile(`^[a-z_]{1,64}$`)

// LoginMetrics counts finished logins.
type LoginMetrics interface{ Login(ok bool) }

// Flow serves /auth/login, /auth/callback, /auth/token-login and
// /auth/logout. Set the fields before the first request and do not change them
// after.
type Flow struct {
	Store *store.Store
	// Provider is nil when there is no provider: then /auth/login and
	// /auth/callback answer 404.
	Provider *oidc.Provider
	// Tokens are the static tokens that can start a session. With none,
	// /auth/token-login answers 404.
	Tokens []statictoken.Token
	// Key is a secret of this installation. It ties a session to its static
	// token (see tokenMAC), so every replica needs the same one.
	Key []byte
	// ClientID and ClientSecret are the client at the provider. The secret
	// may be empty (a public client); PKCE is used always.
	ClientID, ClientSecret string
	// ExternalURL is scheme://host[:port] as browsers reach the service. The
	// callback is ExternalURL + "/auth/callback". Cookies are Secure, with
	// the __Host- names, when its scheme is https.
	ExternalURL string
	Scopes      []string
	Claims      oidc.Claims
	// MaxAge is the absolute life of a session; Idle ends a session not
	// used for that long (see Lookup).
	MaxAge, Idle time.Duration
	// Metrics may be nil. Logger nil means slog.Default().
	Metrics LoginMetrics
	Logger  *slog.Logger

	once   sync.Once
	secure bool
	macKey []byte
	log    *slog.Logger
}

func (f *Flow) init() {
	u, err := url.Parse(f.ExternalURL)
	f.secure = err == nil && strings.EqualFold(u.Scheme, "https")
	f.macKey = deriveMACKey(f.Key)
	f.log = f.Logger
	if f.log == nil {
		f.log = slog.Default()
	}
}

func (f *Flow) setup() { f.once.Do(f.init) }

// Secure reports whether the cookies are Secure and use the __Host- names.
// The session Authenticator must use the same value.
func (f *Flow) Secure() bool {
	f.setup()
	return f.secure
}

// Lookup is the session.Lookup of the sessions this Flow creates: it applies
// the Idle timeout.
func (f *Flow) Lookup(ctx context.Context, idHash []byte) (string, []string, bool, error) {
	return f.Store.LookupSession(ctx, idHash, f.Idle)
}

func (f *Flow) oauth2Config(gp *gooidc.Provider) *oauth2.Config {
	return &oauth2.Config{ClientID: f.ClientID, ClientSecret: f.ClientSecret, Endpoint: gp.Endpoint(),
		RedirectURL: f.ExternalURL + callbackPath, Scopes: f.Scopes}
}

// Start begins a login: it stores the state, nonce, PKCE verifier and
// return_to, sets the login cookie of this state (see
// session.LoginStateCookieName) and redirects to the provider.
func (f *Flow) Start(w http.ResponseWriter, r *http.Request) {
	f.setup()
	w.Header().Set("Cache-Control", "no-store")
	if f.Provider == nil {
		problem(w, http.StatusNotFound, detailNoLogin)
		return
	}
	gp, ok := f.Provider.Get()
	if !ok {
		f.fail(w, http.StatusServiceUnavailable, detailNotReady, "the identity provider is not ready")
		return
	}
	state, err := session.NewID()
	if err != nil {
		f.fail(w, http.StatusInternalServerError, detailInternal, "no random state", "error", err)
		return
	}
	nonce, err := session.NewID()
	if err != nil {
		f.fail(w, http.StatusInternalServerError, detailInternal, "no random nonce", "error", err)
		return
	}
	verifier := oauth2.GenerateVerifier()
	st := store.LoginState{Nonce: nonce, Verifier: verifier, ReturnTo: returnTo(r.URL.Query().Get("return_to"))}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	if err := f.Store.CreateLoginState(ctx, session.Hash(state), st, stateTTL, maxPending); err != nil {
		f.fail(w, http.StatusInternalServerError, detailInternal, "store error", "error", err)
		return
	}
	http.SetCookie(w, session.Cookie(session.LoginStateCookieName(f.secure, state), state, stateTTL, f.secure))
	redirect(w, f.oauth2Config(gp).AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), gooidc.Nonce(nonce)))
}

// Callback finishes a login. The query state must equal the login cookie
// named for it before the login state is taken, so a callback URL from
// another browser uses nothing. A taken login state is never put back.
func (f *Flow) Callback(w http.ResponseWriter, r *http.Request) {
	f.setup()
	w.Header().Set("Cache-Control", "no-store")
	if f.Provider == nil {
		problem(w, http.StatusNotFound, detailNoLogin)
		return
	}
	q := r.URL.Query()
	if code := q.Get("error"); code != "" {
		detail := detailRefused
		if errorCode.MatchString(code) {
			detail += ": " + code
		} else {
			code = "(not shown)"
		}
		f.fail(w, http.StatusBadRequest, detail, "the identity provider sent an error", "error_code", code)
		return
	}
	gp, ok := f.Provider.Get()
	if !ok {
		f.fail(w, http.StatusServiceUnavailable, detailNotReady, "the identity provider is not ready")
		return
	}
	state, code := q.Get("state"), q.Get("code")
	var c *http.Cookie
	var err error
	if state != "" {
		c, err = r.Cookie(session.LoginStateCookieName(f.secure, state))
	}
	switch {
	case state == "" || code == "":
		f.fail(w, http.StatusBadRequest, detailState, "no state or code")
		return
	case err != nil || c.Value == "":
		f.fail(w, http.StatusBadRequest, detailState, "no login cookie")
		return
	case subtle.ConstantTimeCompare([]byte(state), []byte(c.Value)) != 1:
		f.fail(w, http.StatusBadRequest, detailState, "the state does not match the login cookie")
		return
	}
	// The cookie is spent from here on, whatever happens.
	http.SetCookie(w, session.Cookie(session.LoginStateCookieName(f.secure, state), "", -1, f.secure))
	st, ok, err := f.Store.TakeLoginState(r.Context(), session.Hash(state))
	if err != nil {
		f.fail(w, http.StatusInternalServerError, detailInternal, "store error", "error", err)
		return
	}
	if !ok {
		f.fail(w, http.StatusBadRequest, detailState, "the login state is unknown, used or expired")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), exchangeTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, oauth2.HTTPClient, f.Provider.HTTPClient())
	tok, err := f.oauth2Config(gp).Exchange(ctx, code, oauth2.VerifierOption(st.Verifier))
	if err != nil {
		f.fail(w, http.StatusBadRequest, detailExchange, "the code exchange failed", "error_code", exchangeCode(err))
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		f.fail(w, http.StatusBadRequest, detailExchange, "the token answer has no id_token")
		return
	}
	idt, err := oidc.IDTokenVerifier(gp, f.ClientID).Verify(ctx, raw)
	if err != nil {
		// go-oidc errors may quote parts of the token, so only a fixed
		// reason is logged.
		f.fail(w, http.StatusUnauthorized, detailToken, "the ID token is not valid")
		return
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(st.Nonce)) != 1 {
		f.fail(w, http.StatusBadRequest, detailNonce, "the nonce does not match")
		return
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		f.fail(w, http.StatusUnauthorized, detailToken, "the ID token claims cannot be read")
		return
	}
	p, err := oidc.Principal(claims, f.Claims)
	if err != nil {
		// Principal errors name the claim, never its value.
		f.fail(w, http.StatusUnauthorized, detailClaims, "the claims are not accepted", "error", err)
		return
	}

	id, err := session.NewID()
	if err != nil {
		f.fail(w, http.StatusInternalServerError, detailInternal, "no random session id", "error", err)
		return
	}
	if f.begin(w, r, id, p) {
		redirect(w, st.ReturnTo)
	}
}

// begin stores the session id of p and sets its cookie. When it cannot, it
// answers the request and returns false.
func (f *Flow) begin(w http.ResponseWriter, r *http.Request, id string, p adapter.Principal) bool {
	// A browser that logs in again ends its old session first, so the old
	// row does not stay until it expires. Only the row of this browser's
	// own cookie is deleted; an unknown id deletes nothing.
	if c, err := r.Cookie(session.CookieName(f.secure)); err == nil && c.Value != "" {
		if err := f.Store.DeleteSession(r.Context(), session.Hash(c.Value)); err != nil {
			f.fail(w, http.StatusInternalServerError, detailInternal, "store error", "error", err)
			return false
		}
	}
	if err := f.Store.CreateSession(r.Context(), session.Hash(id), p.Subject, p.Groups, f.MaxAge); err != nil {
		f.fail(w, http.StatusInternalServerError, detailInternal, "store error", "error", err)
		return false
	}
	http.SetCookie(w, session.Cookie(session.CookieName(f.secure), id, f.MaxAge, f.secure))
	f.count(true)
	f.log.Info("login", "subject", p.Subject)
	return true
}

// Logout ends the session of the request's session cookie, if it has one,
// and clears the cookie.
func (f *Flow) Logout(w http.ResponseWriter, r *http.Request) {
	f.setup()
	w.Header().Set("Cache-Control", "no-store")
	name := session.CookieName(f.secure)
	if c, err := r.Cookie(name); err == nil && c.Value != "" {
		if err := f.Store.DeleteSession(r.Context(), session.Hash(c.Value)); err != nil {
			f.log.Error("logout: store error", "error", err)
			problem(w, http.StatusInternalServerError, detailInternal)
			return
		}
	}
	http.SetCookie(w, session.Cookie(name, "", -1, f.secure))
	w.WriteHeader(http.StatusNoContent)
}

// fail answers a failed login: it counts it, logs reason (and args, which
// never hold a secret) and writes the problem.
func (f *Flow) fail(w http.ResponseWriter, status int, detail, reason string, args ...any) {
	f.count(false)
	f.log.Warn("login failed", append([]any{"reason", reason, "status", status}, args...)...)
	problem(w, status, detail)
}

func (f *Flow) count(ok bool) {
	if f.Metrics != nil {
		f.Metrics.Login(ok)
	}
}

// exchangeCode is the provider's error code of a failed exchange, when it
// sent one in a form that may be logged. The rest of the answer is not
// logged: it may echo what was sent.
func exchangeCode(err error) string {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && errorCode.MatchString(re.ErrorCode) {
		return re.ErrorCode
	}
	return "(none)"
}

// returnTo keeps a path on this server: one leading "/", then no "/" or "\"
// right after it, no "\" anywhere and no control character (a browser drops
// tabs and newlines, so "/\t/x" would become "//x"). Anything else is "/".
func returnTo(s string) string {
	if len(s) == 0 || len(s) > 2048 || s[0] != '/' || strings.HasPrefix(s, "//") || strings.Contains(s, `\`) {
		return "/"
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return "/"
		}
	}
	return s
}

// redirect answers 302 to to, as it is: http.Redirect would rewrite a path.
func redirect(w http.ResponseWriter, to string) {
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusFound)
}

// problem writes an RFC 9457 problem, the same shape as the API's.
func problem(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "title": http.StatusText(status), "status": status, "detail": detail})
}
