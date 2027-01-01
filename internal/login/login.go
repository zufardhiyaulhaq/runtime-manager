// Package login is the login of the service. There is one: the admin token.
// A script sends it as a bearer token. A browser sends it once, to
// TokenLogin, and then has a session cookie. Who has the token can do
// everything, and who does not have it can do nothing.
package login

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// Actor is who made a change, in the audit log, the Operations and the
// events: every person and script has the same login.
const Actor = "admin"

const (
	// MaxAge is the longest life of a session.
	MaxAge = 12 * time.Hour
	// Idle ends a session that was not used for this long.
	Idle = 2 * time.Hour

	// maxTokenBody is the most bytes read of a token login.
	maxTokenBody = 64 << 10
)

// The problem details are fixed: the reason of a failure goes to the log,
// never a token or a session id.
const (
	detailCrossOrigin  = "cross-origin request refused"
	detailContentType  = "the Content-Type must be application/json"
	detailTokenBody    = "the body must be JSON with a token"
	detailTokenRefused = "the token is not valid"
	detailInternal     = "internal error"
)

// Metrics counts finished logins.
type Metrics interface{ Login(ok bool) }

// Login checks the callers and serves /auth/token-login and /auth/logout.
// Set the fields before the first request and do not change them after.
type Login struct {
	Store *store.Store
	// Token is the admin token. With an empty one nobody can log in.
	Token string
	// Key is a secret of this installation. It ties a session to the token
	// (see mac), so every replica needs the same one.
	Key []byte
	// ExternalURL is scheme://host[:port] as browsers reach the service, or
	// empty. The cookie is Secure, with the __Host- name, when it is https.
	ExternalURL string
	// Metrics may be nil. Logger nil means slog.Default().
	Metrics Metrics
	Logger  *slog.Logger

	once   sync.Once
	secure bool
	macKey []byte
	log    *slog.Logger
}

func (l *Login) setup() {
	l.once.Do(func() {
		u, err := url.Parse(l.ExternalURL)
		l.secure = err == nil && strings.EqualFold(u.Scheme, "https")
		if l.macKey, err = hkdf.Key(sha256.New, l.Key, nil, "runtime-manager token session", sha256.Size); err != nil {
			// Only a too long key length fails, and this one is fixed.
			panic(err)
		}
		if l.log = l.Logger; l.log == nil {
			l.log = slog.Default()
		}
	})
}

// Check reports whether r is logged in. A request with a bearer token is
// judged by that token only, so one request carries one login. Any other
// request needs a live session cookie, and then csrf is the value that a
// change must send in the X-CSRF-Token header; it is empty for a bearer
// token. An error means that the session could not be looked up.
func (l *Login) Check(r *http.Request) (csrf string, ok bool, err error) {
	l.setup()
	if token, has := bearer(r); has {
		return "", l.isToken(token), nil
	}
	c, err := r.Cookie(CookieName(l.secure))
	if err != nil {
		return "", false, nil
	}
	// The second part of the id must fit the token of now. So a new token
	// ends every session, and a session that something else started is none.
	nonce, mac, _ := strings.Cut(c.Value, ".")
	if l.Token == "" || !hmac.Equal([]byte(mac), []byte(l.mac(nonce))) {
		return "", false, nil
	}
	if ok, err = l.Store.LookupSession(r.Context(), hash(c.Value), Idle); err != nil || !ok {
		return "", false, err
	}
	return CSRFToken(c.Value), true, nil
}

func (l *Login) isToken(v string) bool {
	return l.Token != "" && subtle.ConstantTimeCompare([]byte(v), []byte(l.Token)) == 1
}

// mac ties a session to the admin token that started it. It is the second
// part of the session id, so the database needs no extra column. It is keyed
// with Key, so a stolen cookie does not help to guess the token.
func (l *Login) mac(nonce string) string {
	m := hmac.New(sha256.New, l.macKey)
	m.Write([]byte(nonce + "\x00" + l.Token))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// TokenLogin starts a session with the admin token. The caller has no session
// yet, so there is no CSRF token to check. The Origin and the Content-Type
// keep another site from logging a browser in: a page of another site cannot
// send JSON without a CORS preflight, and this service answers none.
func (l *Login) TokenLogin(w http.ResponseWriter, r *http.Request) {
	l.setup()
	w.Header().Set("Cache-Control", "no-store")
	if !l.sameOrigin(r) {
		l.fail(w, http.StatusForbidden, detailCrossOrigin, "the login came from another origin")
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		l.fail(w, http.StatusUnsupportedMediaType, detailContentType, "the login is not JSON")
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTokenBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		// The error may quote the body, so it is not logged.
		l.fail(w, http.StatusBadRequest, detailTokenBody, "the login body cannot be read")
		return
	}
	if !l.isToken(body.Token) {
		l.fail(w, http.StatusUnauthorized, detailTokenRefused, "the token is not valid")
		return
	}
	nonce, err := newID()
	if err != nil {
		l.fail(w, http.StatusInternalServerError, detailInternal, "no random session id", "error", err)
		return
	}
	// A browser that logs in again ends its old session first, so the old
	// row does not stay until it expires. Only the row of this browser's own
	// cookie is deleted; an unknown id deletes nothing.
	if c, err := r.Cookie(CookieName(l.secure)); err == nil && c.Value != "" {
		if err := l.Store.DeleteSession(r.Context(), hash(c.Value)); err != nil {
			l.fail(w, http.StatusInternalServerError, detailInternal, "store error", "error", err)
			return
		}
	}
	id := nonce + "." + l.mac(nonce)
	if err := l.Store.CreateSession(r.Context(), hash(id), Actor, MaxAge); err != nil {
		l.fail(w, http.StatusInternalServerError, detailInternal, "store error", "error", err)
		return
	}
	http.SetCookie(w, cookie(id, MaxAge, l.secure))
	l.count(true)
	l.log.Info("login")
	w.WriteHeader(http.StatusNoContent)
}

// Logout ends the session of the request's session cookie, if it has one,
// and clears the cookie.
func (l *Login) Logout(w http.ResponseWriter, r *http.Request) {
	l.setup()
	w.Header().Set("Cache-Control", "no-store")
	if c, err := r.Cookie(CookieName(l.secure)); err == nil && c.Value != "" {
		if err := l.Store.DeleteSession(r.Context(), hash(c.Value)); err != nil {
			l.log.Error("logout: store error", "error", err)
			problem(w, http.StatusInternalServerError, detailInternal)
			return
		}
	}
	http.SetCookie(w, cookie("", -1, l.secure))
	w.WriteHeader(http.StatusNoContent)
}

// sameOrigin reports whether the request comes from a page of this service.
// With no ExternalURL the Origin must have the host and port of the request.
// A request with no Origin header is not from a browser's page.
func (l *Login) sameOrigin(r *http.Request) bool {
	for _, o := range r.Header.Values("Origin") {
		if l.ExternalURL != "" {
			if !strings.EqualFold(o, l.ExternalURL) {
				return false
			}
			continue
		}
		u, err := url.Parse(o)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

// fail answers a failed login: it counts it, logs reason (and args, which
// never hold a secret) and writes the problem.
func (l *Login) fail(w http.ResponseWriter, status int, detail, reason string, args ...any) {
	l.count(false)
	l.log.Warn("login failed", append([]any{"reason", reason, "status", status}, args...)...)
	problem(w, status, detail)
}

func (l *Login) count(ok bool) {
	if l.Metrics != nil {
		l.Metrics.Login(ok)
	}
}

// problem writes an RFC 9457 problem, the same shape as the API's.
func problem(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "title": http.StatusText(status), "status": status, "detail": detail})
}
