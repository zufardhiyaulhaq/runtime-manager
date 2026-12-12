// Package session authenticates browser session cookies and holds the cookie
// helpers of the login. The session store is a Lookup function, so this
// package needs no database.
package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// NewID returns a new session id: 32 random bytes in raw URL base64.
func NewID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Hash is the SHA-256 of s. The database keeps only this hash of a session id
// or a login state.
func Hash(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

// CSRFToken is the CSRF token of session id: raw URL base64 of
// SHA-256("csrf:" + id). A change made with the session cookie must send it
// in the X-CSRF-Token header.
func CSRFToken(id string) string {
	sum := sha256.Sum256([]byte("csrf:" + id))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// CookieName is the name of the session cookie. A secure (https) server uses
// the __Host- prefix.
func CookieName(secure bool) string {
	if secure {
		return "__Host-rm_session"
	}
	return "rm_session"
}

// LoginCookieName is the start of the name of a login cookie; see
// LoginStateCookieName.
func LoginCookieName(secure bool) string {
	if secure {
		return "__Host-rm_login"
	}
	return "rm_login"
}

// LoginStateCookieName is the name of the cookie that holds one pending
// login's state: LoginCookieName, "_" and the first 8 hex characters of the
// SHA-256 of state. Each pending login has its own cookie, so several tabs
// of one browser can log in at the same time.
func LoginStateCookieName(secure bool, state string) string {
	return LoginCookieName(secure) + "_" + hex.EncodeToString(Hash(state))[:8]
}

// Cookie builds a cookie that is HttpOnly, SameSite=Lax and on Path=/, and
// Secure when secure is true. A maxAge below 0 builds a cookie that clears
// the browser's cookie of that name.
func Cookie(name, value string, maxAge time.Duration, secure bool) *http.Cookie {
	c := &http.Cookie{
		Name: name, Value: value, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure,
	}
	if maxAge < 0 {
		c.MaxAge = -1
	} else {
		c.MaxAge = int(maxAge / time.Second)
	}
	return c
}

// Lookup finds the session whose id hashes to idHash. ok is false when there
// is no such session or it has ended.
type Lookup func(ctx context.Context, idHash []byte) (subject string, groups []string, ok bool, err error)

type authenticator struct {
	lookup Lookup
	cookie string
}

// New returns the session cookie Authenticator. secure picks the cookie name
// (see CookieName).
func New(lookup Lookup, secure bool) adapter.Authenticator {
	return &authenticator{lookup: lookup, cookie: CookieName(secure)}
}

func (a *authenticator) Name() string { return "session" }

// Authenticate reads the session cookie. A request with an Authorization
// header of the Bearer scheme (in any case) is not this Authenticator's, so
// one request carries one login. Another scheme, such as Basic from an auth
// proxy in front, does not hide the cookie. An unknown or ended session is
// "not mine" too; a lookup error is an error.
func (a *authenticator) Authenticate(r *http.Request) (adapter.Principal, bool, error) {
	if hasBearer(r) {
		return adapter.Principal{}, false, nil
	}
	c, err := r.Cookie(a.cookie)
	if err != nil || c.Value == "" {
		return adapter.Principal{}, false, nil
	}
	subject, groups, ok, err := a.lookup(r.Context(), Hash(c.Value))
	if err != nil || !ok {
		return adapter.Principal{}, false, err
	}
	return adapter.Principal{Subject: subject, Groups: groups, CSRFToken: CSRFToken(c.Value)}, true, nil
}

// hasBearer reports whether any Authorization header of r has the Bearer
// scheme. The scheme compares without case (RFC 9110).
func hasBearer(r *http.Request) bool {
	for _, v := range r.Header.Values("Authorization") {
		v = strings.TrimLeft(v, " \t")
		scheme, _, _ := strings.Cut(v, " ")
		scheme, _, _ = strings.Cut(scheme, "\t")
		if strings.EqualFold(scheme, "Bearer") {
			return true
		}
	}
	return false
}
