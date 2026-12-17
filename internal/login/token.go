package login

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/session"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/statictoken"
)

// maxTokenBody is the most bytes read of a token login.
const maxTokenBody = 64 << 10

const (
	detailNoTokens     = "login with a token is not configured"
	detailCrossOrigin  = "cross-origin request refused"
	detailContentType  = "the Content-Type must be application/json"
	detailTokenBody    = "the body must be JSON with a token"
	detailTokenRefused = "the token is not valid"
)

// TokenLogin starts a session with a static token. It needs no provider.
// The caller has no session yet, so there is no CSRF token to check. The
// Origin and the Content-Type keep another site from logging a browser in: a
// page of another site cannot send JSON without a CORS preflight, and this
// service answers none.
func (f *Flow) TokenLogin(w http.ResponseWriter, r *http.Request) {
	f.setup()
	w.Header().Set("Cache-Control", "no-store")
	if len(f.Tokens) == 0 {
		problem(w, http.StatusNotFound, detailNoTokens)
		return
	}
	if !f.sameOrigin(r) {
		f.fail(w, http.StatusForbidden, detailCrossOrigin, "the token login came from another origin")
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		f.fail(w, http.StatusUnsupportedMediaType, detailContentType, "the token login is not JSON")
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTokenBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		// The error may quote the body, so it is not logged.
		f.fail(w, http.StatusBadRequest, detailTokenBody, "the token login body cannot be read")
		return
	}
	t, ok := statictoken.New(f.Tokens).Match(body.Token)
	if !ok {
		f.fail(w, http.StatusUnauthorized, detailTokenRefused, "the token is not valid")
		return
	}
	nonce, err := session.NewID()
	if err != nil {
		f.fail(w, http.StatusInternalServerError, detailInternal, "no random session id", "error", err)
		return
	}
	if f.begin(w, r, nonce+"."+f.tokenMAC(nonce, t.Token), t.Principal()) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// sameOrigin reports whether the request comes from a page of this service.
// With no ExternalURL the Origin must have the host and port of the request.
// A request with no Origin header is not from a browser's page.
func (f *Flow) sameOrigin(r *http.Request) bool {
	for _, o := range r.Header.Values("Origin") {
		if f.ExternalURL != "" {
			if !strings.EqualFold(o, f.ExternalURL) {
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

// tokenMAC ties a session to the static token that started it. It is the
// second part of the session id, so the database needs no extra column. It is
// keyed with Key, so a stolen cookie does not help to guess the token.
func (f *Flow) tokenMAC(nonce, token string) string {
	f.setup()
	m := hmac.New(sha256.New, f.macKey)
	m.Write([]byte(nonce + "\x00" + token))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func deriveMACKey(key []byte) []byte {
	k, err := hkdf.Key(sha256.New, key, nil, "runtime-manager token session", sha256.Size)
	if err != nil {
		// Only a too long key length fails, and this one is fixed.
		panic(err)
	}
	return k
}

// Authenticator returns the Authenticator of the session cookies this Flow
// sets. A session of a static token is good only while the config has that
// token under the same name, and it has the groups of the token in the config
// now. So a changed token ends its sessions.
func (f *Flow) Authenticator() adapter.Authenticator {
	return &sessionAuth{Authenticator: session.New(f.Lookup, f.Secure()), f: f}
}

type sessionAuth struct {
	adapter.Authenticator
	f *Flow
}

func (a *sessionAuth) Authenticate(r *http.Request) (adapter.Principal, bool, error) {
	p, ok, err := a.Authenticator.Authenticate(r)
	if err != nil || !ok || !strings.HasPrefix(p.Subject, statictoken.SubjectPrefix) {
		return p, ok, err
	}
	c, err := r.Cookie(session.CookieName(a.f.Secure()))
	if err != nil {
		return adapter.Principal{}, false, nil
	}
	nonce, mac, _ := strings.Cut(c.Value, ".")
	for _, t := range a.f.Tokens {
		now := t.Principal()
		if now.Subject == p.Subject && hmac.Equal([]byte(mac), []byte(a.f.tokenMAC(nonce, t.Token))) {
			now.CSRFToken = p.CSRFToken
			return now, true, nil
		}
	}
	return adapter.Principal{}, false, nil
}
