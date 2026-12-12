package session

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

type row struct {
	subject string
	groups  []string
}

// mapLookup is a Lookup over sessions keyed by the raw session id.
func mapLookup(sessions map[string]row) Lookup {
	byHash := map[string]row{}
	for id, r := range sessions {
		byHash[string(Hash(id))] = r
	}
	return func(_ context.Context, idHash []byte) (string, []string, bool, error) {
		r, ok := byHash[string(idHash)]
		return r.subject, r.groups, ok, nil
	}
}

func cookieReq(name, id string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	if id != "" {
		r.AddCookie(&http.Cookie{Name: name, Value: id})
	}
	return r
}

func TestSessionConformance(t *testing.T) {
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	for _, secure := range []bool{true, false} {
		a := New(mapLookup(map[string]row{id: {"user:alice@example.com", []string{"admins"}}}), secure)
		name := CookieName(secure)
		req := func(v string) func() *http.Request { return func() *http.Request { return cookieReq(name, v) } }
		conformance.Authenticator(t, a, conformance.AuthFixture{
			Valid: req(id), Anonymous: req(""), Invalid: req("unknown-id"), Subject: "user:alice@example.com",
		})
	}
}

func TestSessionName(t *testing.T) {
	if n := New(mapLookup(nil), true).Name(); n != "session" {
		t.Errorf("Name() = %q, want session", n)
	}
}

func TestSessionIgnoresWhenAuthorizationSet(t *testing.T) {
	a := New(mapLookup(map[string]row{"id1": {"user:a", nil}}), false)
	r := cookieReq(CookieName(false), "id1")
	r.Header.Set("Authorization", "Bearer wrong")
	if _, ok, err := a.Authenticate(r); ok || err != nil {
		t.Errorf("with Authorization set: ok=%v err=%v, want not mine", ok, err)
	}
}

// TestSessionStepsAsideOnlyForBearer: a Bearer header (the scheme in any
// case) is another login, so the cookie is not used. Another scheme, such as
// Basic from an auth proxy in front, is not a login here: the cookie is used.
func TestSessionStepsAsideOnlyForBearer(t *testing.T) {
	a := New(mapLookup(map[string]row{"id1": {"user:a", nil}}), false)
	for _, h := range []string{"Bearer wrong", "bearer wrong", "BEARER wrong", "Bearer", " Bearer x"} {
		r := cookieReq(CookieName(false), "id1")
		r.Header.Set("Authorization", h)
		if _, ok, err := a.Authenticate(r); ok || err != nil {
			t.Errorf("Authorization %q: ok=%v err=%v, want not mine", h, ok, err)
		}
	}
	for _, h := range []string{"Basic dXNlcjpwYXNz", "Negotiate abc", "Bearerx y", ""} {
		r := cookieReq(CookieName(false), "id1")
		r.Header.Set("Authorization", h)
		if p, ok, err := a.Authenticate(r); !ok || err != nil || p.Subject != "user:a" {
			t.Errorf("Authorization %q: %+v ok=%v err=%v, want the session", h, p, ok, err)
		}
	}
	// One Bearer value among several headers is enough.
	r := cookieReq(CookieName(false), "id1")
	r.Header.Add("Authorization", "Basic dXNlcjpwYXNz")
	r.Header.Add("Authorization", "Bearer x")
	if _, ok, _ := a.Authenticate(r); ok {
		t.Error("Basic and Bearer headers: the cookie was used")
	}
}

func TestSessionReadsOnlyItsCookieName(t *testing.T) {
	a := New(mapLookup(map[string]row{"id1": {"user:a", nil}}), true)
	// A secure server reads only __Host-rm_session, never the plain name.
	if _, ok, _ := a.Authenticate(cookieReq(CookieName(false), "id1")); ok {
		t.Error("secure Authenticator accepted the plain cookie name")
	}
}

func TestSessionSetsCSRFToken(t *testing.T) {
	a := New(mapLookup(map[string]row{"id1": {"user:a", []string{"g1", "g2"}}}), false)
	p, ok, err := a.Authenticate(cookieReq(CookieName(false), "id1"))
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if p.CSRFToken == "" || p.CSRFToken != CSRFToken("id1") {
		t.Errorf("CSRFToken = %q, want %q", p.CSRFToken, CSRFToken("id1"))
	}
	if !slices.Equal(p.Groups, []string{"g1", "g2"}) {
		t.Errorf("groups = %v", p.Groups)
	}
	sum := sha256.Sum256([]byte("csrf:id1"))
	if want := base64.RawURLEncoding.EncodeToString(sum[:]); CSRFToken("id1") != want {
		t.Errorf("CSRFToken(id1) = %q, want %q", CSRFToken("id1"), want)
	}
}

func TestSessionLookupError(t *testing.T) {
	a := New(func(context.Context, []byte) (string, []string, bool, error) {
		return "", nil, false, errors.New("db down")
	}, false)
	if _, ok, err := a.Authenticate(cookieReq(CookieName(false), "id1")); ok || err == nil {
		t.Errorf("lookup error: ok=%v err=%v, want an error", ok, err)
	}
}

func TestNewIDAndHash(t *testing.T) {
	a, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewID()
	raw, err := base64.RawURLEncoding.DecodeString(a)
	if err != nil || len(raw) != 32 {
		t.Errorf("id %q: %d bytes, err %v; want 32 bytes of raw URL base64", a, len(raw), err)
	}
	if a == b {
		t.Error("2 ids are equal")
	}
	sum := sha256.Sum256([]byte(a))
	if h := Hash(a); len(h) != 32 || string(h) != string(sum[:]) {
		t.Errorf("Hash is not SHA-256")
	}
}

// TestLoginStateCookieName: each pending login has its own cookie, named
// for the first 8 hex characters of the SHA-256 of its state, so several
// tabs can log in at once.
func TestLoginStateCookieName(t *testing.T) {
	sum := sha256.Sum256([]byte("some-state"))
	suffix := hex.EncodeToString(sum[:])[:8]
	if got := LoginStateCookieName(false, "some-state"); got != "rm_login_"+suffix {
		t.Errorf("plain name = %q, want rm_login_%s", got, suffix)
	}
	if got := LoginStateCookieName(true, "some-state"); got != "__Host-rm_login_"+suffix {
		t.Errorf("secure name = %q, want __Host-rm_login_%s", got, suffix)
	}
	if LoginStateCookieName(false, "a") == LoginStateCookieName(false, "b") {
		t.Error("2 states give the same cookie name")
	}
}

func TestCookieFlags(t *testing.T) {
	for _, secure := range []bool{true, false} {
		wantSession, wantLogin := "rm_session", "rm_login"
		if secure {
			wantSession, wantLogin = "__Host-rm_session", "__Host-rm_login"
		}
		if CookieName(secure) != wantSession || LoginCookieName(secure) != wantLogin {
			t.Errorf("secure=%v: names %q %q", secure, CookieName(secure), LoginCookieName(secure))
		}
		c := Cookie(CookieName(secure), "v", 2*time.Hour, secure)
		if c.Name != wantSession || c.Value != "v" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Secure != secure || c.MaxAge != 7200 || c.Domain != "" {
			t.Errorf("secure=%v: cookie %+v", secure, c)
		}
		clear := Cookie(CookieName(secure), "", -1, secure)
		if clear.MaxAge >= 0 || !clear.HttpOnly || clear.SameSite != http.SameSiteLaxMode || clear.Path != "/" || clear.Secure != secure {
			t.Errorf("secure=%v: clear cookie %+v", secure, clear)
		}
		// The written header carries every flag.
		rec := httptest.NewRecorder()
		http.SetCookie(rec, c)
		got := rec.Header().Get("Set-Cookie")
		for _, part := range []string{"HttpOnly", "SameSite=Lax", "Path=/", "Max-Age=7200"} {
			if !strings.Contains(got, part) {
				t.Errorf("secure=%v: Set-Cookie %q has no %s", secure, got, part)
			}
		}
		if strings.Contains(got, "Secure") != secure {
			t.Errorf("secure=%v: Set-Cookie %q", secure, got)
		}
	}
}
