package login_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/login"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

const (
	adminToken   = "admin-token"
	adminBody    = `{"token":"admin-token"}`
	crossOrigin  = "cross-origin request refused"
	tokenRefused = "the token is not valid"
	noCSRF       = "missing or wrong X-CSRF-Token header"
)

// logBuffer is a log that the server writes while a test reads it.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type counter struct {
	mu         sync.Mutex
	ok, failed int
}

func (c *counter) Login(ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ok {
		c.ok++
	} else {
		c.failed++
	}
}

// env is the API with a login and a real store.
type env struct {
	t       *testing.T
	st      *store.Store
	login   *login.Login
	srv     *httptest.Server
	logs    *logBuffer
	metrics *counter
}

func newEnv(t *testing.T, externalURL string) *env {
	t.Helper()
	logs, m := &logBuffer{}, &counter{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	st := storetest.New(t)
	l := &login.Login{Store: st, Token: adminToken, ExternalURL: externalURL,
		Key: []byte("0123456789abcdef0123456789abcdef"), Metrics: m, Logger: logger}
	srv := httptest.NewServer(api.NewHandler(api.Deps{Logger: logger, Store: st, Login: l}))
	t.Cleanup(srv.Close)
	return &env{t: t, st: st, login: l, srv: srv, logs: logs, metrics: m}
}

type browser struct {
	e *env
	c *http.Client
}

type answer struct {
	*http.Response
	body string
}

func (e *env) browser() *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return &browser{e: e, c: &http.Client{Jar: jar}}
}

func (b *browser) send(method, path, body string, hdr ...string) answer {
	b.e.t.Helper()
	r, err := http.NewRequest(method, b.e.srv.URL+path, strings.NewReader(body))
	if err != nil {
		b.e.t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := b.c.Do(r)
	if err != nil {
		b.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return answer{resp, string(out)}
}

func (b *browser) me(hdr ...string) answer { return b.send("GET", "/v1/me", "", hdr...) }

// login posts body to the token login as the UI does.
func (b *browser) login(body string, hdr ...string) answer {
	b.e.t.Helper()
	return b.send("POST", "/auth/token-login", body, append([]string{"Content-Type", "application/json", "Origin", b.e.srv.URL}, hdr...)...)
}

func (b *browser) sessionID() string {
	u, _ := url.Parse(b.e.srv.URL)
	for _, c := range b.c.Jar.Cookies(u) {
		if c.Name == login.CookieName(false) {
			return c.Value
		}
	}
	return ""
}

func (e *env) sessions() int {
	e.t.Helper()
	var n int
	if err := e.st.Pool().QueryRow(context.Background(), "SELECT count(*) FROM sessions").Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) wantMetrics(ok, failed int) {
	e.t.Helper()
	e.metrics.mu.Lock()
	defer e.metrics.mu.Unlock()
	if e.metrics.ok != ok || e.metrics.failed != failed {
		e.t.Errorf("logins ok=%d failed=%d, want ok=%d failed=%d", e.metrics.ok, e.metrics.failed, ok, failed)
	}
}

func wantProblem(t *testing.T, what string, a answer, code int, detail string) {
	t.Helper()
	var m map[string]any
	_ = json.Unmarshal([]byte(a.body), &m)
	if a.StatusCode != code || m["detail"] != detail || a.Header.Get("Content-Type") != "application/problem+json" {
		t.Errorf("%s = %d %s, want %d %q", what, a.StatusCode, a.body, code, detail)
	}
}

func checkCookie(t *testing.T, a answer, name string, maxAge int, secure bool) {
	t.Helper()
	for _, c := range a.Cookies() {
		if c.Name != name {
			continue
		}
		if c.MaxAge != maxAge || c.Secure != secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
			t.Errorf("Set-Cookie = %s, want Max-Age %d, Secure %v, HttpOnly, SameSite=Lax, Path=/", c.String(), maxAge, secure)
		}
		return
	}
	t.Errorf("no Set-Cookie %s in %v", name, a.Cookies())
}

func TestTokenLoginAndLogout(t *testing.T) {
	e := newEnv(t, "")
	b := e.browser()
	a := b.login(adminBody)
	if a.StatusCode != http.StatusNoContent || a.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("login = %d %s, Cache-Control %q", a.StatusCode, a.body, a.Header.Get("Cache-Control"))
	}
	checkCookie(t, a, "rm_session", 12*3600, false)
	id := b.sessionID()
	if me := b.me(); me.StatusCode != 200 || strings.TrimSpace(me.body) != `{"csrf_token":"`+login.CSRFToken(id)+`"}` {
		t.Errorf("/v1/me = %d %s", me.StatusCode, me.body)
	}
	// A change needs the CSRF header, and the logout ends the session.
	wantProblem(t, "logout without X-CSRF-Token", b.send("POST", "/auth/logout", ""), 403, noCSRF)
	a = b.send("POST", "/auth/logout", "", "X-CSRF-Token", login.CSRFToken(id))
	if a.StatusCode != http.StatusNoContent {
		t.Fatalf("logout = %d %s", a.StatusCode, a.body)
	}
	checkCookie(t, a, "rm_session", -1, false)
	if n := e.sessions(); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
	wantProblem(t, "the old cookie", e.browser().me("Cookie", "rm_session="+id), 401, "log in")
	// A bearer caller has no session; the logout still answers 204.
	if a := e.browser().send("POST", "/auth/logout", "", "Authorization", "Bearer "+adminToken); a.StatusCode != http.StatusNoContent {
		t.Errorf("bearer logout = %d %s", a.StatusCode, a.body)
	}
	wantProblem(t, "logout with no login", e.browser().send("POST", "/auth/logout", ""), 401, "log in")
	e.wantMetrics(1, 0)
}

func TestTokenLoginRefused(t *testing.T) {
	e := newEnv(t, "")
	for _, c := range []struct {
		name, body string
		hdr        []string
		code       int
		detail     string
	}{
		{"a wrong token", `{"token":"nope"}`, nil, 401, tokenRefused},
		{"an empty token", `{"token":""}`, nil, 401, tokenRefused},
		{"no token", `{}`, nil, 401, tokenRefused},
		{"not JSON", `token=admin-token`, nil, 400, "the body must be JSON with a token"},
		{"a large body", `{"token":"` + strings.Repeat("a", 100_000) + `"}`, nil, 400, "the body must be JSON with a token"},
		{"a form post", adminBody, []string{"Content-Type", "text/plain"}, 415, "the Content-Type must be application/json"},
		{"another site", adminBody, []string{"Origin", "https://evil.example.com"}, 403, crossOrigin},
		{"a sandboxed page", adminBody, []string{"Origin", "null"}, 403, crossOrigin},
		{"another port", adminBody, []string{"Origin", "http://127.0.0.1:1"}, 403, crossOrigin},
	} {
		a := e.browser().login(c.body, c.hdr...)
		wantProblem(t, c.name, a, c.code, c.detail)
		if len(a.Cookies()) != 0 {
			t.Errorf("%s: the answer sets a cookie", c.name)
		}
	}
	if n := e.sessions(); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
	e.wantMetrics(0, 9)
}

// TestTokenLoginExternalURL: with an external URL the Origin must be that
// one, and https gives the Secure cookie.
func TestTokenLoginExternalURL(t *testing.T) {
	e := newEnv(t, "https://rm.example.com")
	wantProblem(t, "the listener's own origin", e.browser().login(adminBody), 403, crossOrigin)
	a := e.browser().login(adminBody, "Origin", "https://rm.example.com")
	if a.StatusCode != http.StatusNoContent {
		t.Fatalf("login = %d %s", a.StatusCode, a.body)
	}
	checkCookie(t, a, "__Host-rm_session", 12*3600, true)
}

// TestSessionFollowsToken: a new admin token ends the sessions of the old one.
func TestSessionFollowsToken(t *testing.T) {
	e := newEnv(t, "")
	b := e.browser()
	b.login(adminBody)
	for _, token := range []string{"new-token", ""} {
		e.login.Token = token
		wantProblem(t, "token "+token, b.me(), 401, "log in")
	}
	e.login.Token = adminToken
	if me := b.me(); me.StatusCode != 200 {
		t.Errorf("with the first token again = %d %s", me.StatusCode, me.body)
	}
}

// TestSessionWithNoTie: a live row whose id has no part that fits the token,
// as the SSO login of 0.7.0 made it, is no login.
func TestSessionWithNoTie(t *testing.T) {
	e := newEnv(t, "")
	for _, id := range []string{"c29tZS1yYW5kb20taWQ", "c29tZS1yYW5kb20taWQ.", "c29tZS1yYW5kb20taWQ.d3Jvbmc"} {
		sum := sha256.Sum256([]byte(id))
		if err := e.st.CreateSession(context.Background(), sum[:], "user:alice@example.com", login.MaxAge); err != nil {
			t.Fatal(err)
		}
		wantProblem(t, id, e.browser().me("Cookie", "rm_session="+id), 401, "log in")
	}
}

// TestNoToken: a Login with no token lets nobody in.
func TestNoToken(t *testing.T) {
	e := newEnv(t, "")
	e.login.Token = ""
	wantProblem(t, "an empty bearer token", e.browser().me("Authorization", "Bearer "), 401, "log in")
	wantProblem(t, "an empty login", e.browser().login(`{"token":""}`), 401, tokenRefused)
}

// TestLoginAgainEndsOldSession: one browser keeps one session row.
func TestLoginAgainEndsOldSession(t *testing.T) {
	e := newEnv(t, "")
	b := e.browser()
	b.login(adminBody)
	first := b.sessionID()
	b.login(adminBody)
	if n := e.sessions(); n != 1 || b.sessionID() == first {
		t.Errorf("sessions = %d, same id %v; want 1 new one", n, b.sessionID() == first)
	}
}

// TestOneLoginPerRequest: a bearer token decides alone, and a header of
// another scheme does not hide the cookie.
func TestOneLoginPerRequest(t *testing.T) {
	b := newEnv(t, "").browser()
	b.login(adminBody)
	csrf := login.CSRFToken(b.sessionID())
	for _, c := range []struct {
		name, header string
		code         int
		csrf         string
	}{
		{"a good bearer token", "Bearer admin-token", 200, `null`},
		{"the scheme in lower case", "bearer admin-token", 200, `null`},
		{"more spaces", "  Bearer   admin-token ", 200, `null`},
		{"a wrong bearer token", "Bearer nope", 401, ""},
		{"a wrong one in lower case", "bearer nope", 401, ""},
		{"no token", "Bearer", 401, ""},
		{"Basic from a proxy", "Basic dXNlcjpwYXNz", 200, `"` + csrf + `"`},
	} {
		a := b.me("Authorization", c.header)
		if a.StatusCode != c.code || (c.csrf != "" && !strings.Contains(a.body, `"csrf_token":`+c.csrf)) {
			t.Errorf("%s = %d %s, want %d csrf %s", c.name, a.StatusCode, a.body, c.code, c.csrf)
		}
	}
	// The CSRF rule still runs behind a proxy with Basic.
	wantProblem(t, "a change with Basic", b.send("POST", "/auth/logout", "", "Authorization", "Basic dXNlcjpwYXNz"), 403, noCSRF)
}

// TestStoreDown: a session that cannot be looked up is a 401 with a fixed
// text and a warning in the log. A bearer token needs no lookup.
func TestStoreDown(t *testing.T) {
	e := newEnv(t, "")
	b := e.browser()
	b.login(adminBody)
	e.st.Close()
	wantProblem(t, "the cookie", b.me(), 401, "authentication failed")
	if a := b.me("Authorization", "Bearer "+adminToken); a.StatusCode != 200 {
		t.Errorf("the bearer token = %d %s", a.StatusCode, a.body)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, `level=WARN msg="authentication failed"`) || strings.Contains(logs, b.sessionID()) {
		t.Errorf("want a warning with no session id:\n%s", logs)
	}
}

func TestNoSecretsInLogs(t *testing.T) {
	e := newEnv(t, "")
	b := e.browser()
	b.login(`{"token":"wrong-secret"}`)
	b.login(`{"tokn":"typo-secret"}`)
	b.me("Authorization", "Bearer bearer-secret")
	b.login(adminBody)
	id := b.sessionID()
	logs := e.logs.String()
	for name, v := range map[string]string{"token": adminToken, "wrong token": "wrong-secret", "typo": "typo-secret",
		"bearer token": "bearer-secret", "session id": id, "CSRF token": login.CSRFToken(id)} {
		if v == "" || strings.Contains(logs, v) {
			t.Errorf("the log holds the %s (or it is empty)", name)
		}
	}
	if !strings.Contains(logs, "msg=login\n") {
		t.Errorf("no success line:\n%s", logs)
	}
}
