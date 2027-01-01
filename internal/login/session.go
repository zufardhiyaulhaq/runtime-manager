package login

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"
	"time"
)

// newID returns 32 random bytes in raw URL base64.
func newID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// hash is the SHA-256 of a session id. The database keeps only this hash.
func hash(id string) []byte {
	sum := sha256.Sum256([]byte(id))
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

// cookie builds the session cookie: HttpOnly, SameSite=Lax, on Path=/, and
// Secure when secure is true. A maxAge below 0 clears the browser's cookie.
func cookie(value string, maxAge time.Duration, secure bool) *http.Cookie {
	c := &http.Cookie{
		Name: CookieName(secure), Value: value, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure,
	}
	if maxAge < 0 {
		c.MaxAge = -1
	} else {
		c.MaxAge = int(maxAge / time.Second)
	}
	return c
}

// bearer returns the token of the first Authorization header with the Bearer
// scheme, and whether there is one. The scheme compares without case (RFC
// 9110). Another scheme, such as Basic from a proxy in front, is not ours.
func bearer(r *http.Request) (string, bool) {
	for _, v := range r.Header.Values("Authorization") {
		v = strings.Trim(v, " \t")
		scheme, token := v, ""
		if i := strings.IndexAny(v, " \t"); i >= 0 {
			scheme, token = v[:i], strings.TrimLeft(v[i:], " \t")
		}
		if strings.EqualFold(scheme, "Bearer") {
			return token, true
		}
	}
	return "", false
}
