package login_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/login"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/session"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/statictoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authz/roles"
)

const (
	badStaticToken = "the token is not valid"
	crossOrigin    = "cross-origin request refused"
	tokenLogin     = "/auth/token-login"
)

// newTokenEnv runs the API with the token login only: no provider, and no
// external URL unless externalURL is set. The server's tokens are in
// e.flow.Tokens, so a test can change them as a restart would.
func newTokenEnv(t *testing.T, externalURL string) *env {
	t.Helper()
	logs, m := &logBuffer{}, &counter{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	st := storetest.New(t)
	flow := &login.Flow{Store: st, ExternalURL: externalURL, MaxAge: 12 * time.Hour, Idle: 2 * time.Hour,
		Tokens: []statictoken.Token{
			{Name: "admin", Token: "admin-token", Groups: []string{"admins"}},
			{Name: "reader", Token: "reader-token", Groups: []string{"team-a"}},
		},
		Key: []byte("0123456789abcdef0123456789abcdef"), Metrics: m, Logger: logger}
	d := api.Deps{Logger: logger, Store: st, ExternalURL: externalURL,
		Authenticators: []adapter.Authenticator{statictoken.New(flow.Tokens), flow.Authenticator()},
		Authorizer:     roles.New([]string{"admins"}, []string{"ops"}, []string{"team-a"})}
	d.Services.Login = flow
	srv := httptest.NewServer(api.NewHandler(d))
	t.Cleanup(srv.Close)
	return &env{t: t, st: st, flow: flow, srv: srv, logs: logs, metrics: m}
}

// tokenLogin posts body to the token login as the UI does.
func (b *browser) tokenLogin(body string, hdr ...string) answer {
	b.e.t.Helper()
	r, err := http.NewRequest("POST", b.e.srv.URL+tokenLogin, strings.NewReader(body))
	if err != nil {
		b.e.t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", b.e.srv.URL)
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

const adminBody = `{"token":"admin-token"}`

// TestTokenLogin: a static token gives a session cookie that works like the
// one of a provider login, with the subject and the groups of the token.
func TestTokenLogin(t *testing.T) {
	e := newTokenEnv(t, "")
	b := e.browser()
	a := b.tokenLogin(adminBody)
	if a.StatusCode != http.StatusNoContent {
		t.Fatalf("token login = %d %s", a.StatusCode, a.body)
	}
	if cc := a.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
	checkCookie(t, a.cookie("rm_session"), "rm_session", 12*3600, false)
	me := b.get("/v1/me")
	if me.StatusCode != 200 || !strings.Contains(me.body, `"subject":"token:admin"`) || !strings.Contains(me.body, `"roles":["viewer","operator","admin"]`) {
		t.Errorf("/v1/me = %d %s", me.StatusCode, me.body)
	}
	if !strings.Contains(me.body, session.CSRFToken(b.sessionID())) {
		t.Errorf("/v1/me has no CSRF token: %s", me.body)
	}
	// A change needs the CSRF header, and the logout ends the session.
	wantProblem(t, "logout without X-CSRF-Token", b.do("POST", "/auth/logout"), 403, "missing or wrong X-CSRF-Token header")
	if a := b.do("POST", "/auth/logout", "X-CSRF-Token", session.CSRFToken(b.sessionID())); a.StatusCode != http.StatusNoContent {
		t.Errorf("logout = %d %s", a.StatusCode, a.body)
	}
	if n := e.count("sessions"); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
	e.wantMetrics(1, 0)
}

// TestTokenLoginRole: the session has the role of its own token, no more.
func TestTokenLoginRole(t *testing.T) {
	b := newTokenEnv(t, "").browser()
	b.tokenLogin(`{"token":"reader-token"}`)
	if me := b.get("/v1/me"); !strings.Contains(me.body, `"roles":["viewer"]`) {
		t.Errorf("/v1/me = %s", me.body)
	}
	csrf := session.CSRFToken(b.sessionID())
	if a := b.do("POST", "/v1/argocd-instances", "X-CSRF-Token", csrf); a.StatusCode != 403 {
		t.Errorf("an admin call by a viewer = %d %s", a.StatusCode, a.body)
	}
}

func TestTokenLoginRefused(t *testing.T) {
	e := newTokenEnv(t, "")
	for _, c := range []struct {
		name, body string
		hdr        []string
		code       int
		detail     string
	}{
		{"a wrong token", `{"token":"nope"}`, nil, 401, badStaticToken},
		{"an empty token", `{"token":""}`, nil, 401, badStaticToken},
		{"no token", `{}`, nil, 401, badStaticToken},
		{"not JSON", `token=admin-token`, nil, 400, "the body must be JSON with a token"},
		{"a form post", adminBody, []string{"Content-Type", "text/plain"}, 415, "the Content-Type must be application/json"},
		{"another site", adminBody, []string{"Origin", "https://evil.example.com"}, 403, crossOrigin},
		{"a sandboxed page", adminBody, []string{"Origin", "null"}, 403, crossOrigin},
		{"another port", adminBody, []string{"Origin", "http://127.0.0.1:1"}, 403, crossOrigin},
	} {
		b := e.browser()
		a := b.tokenLogin(c.body, c.hdr...)
		wantProblem(t, c.name, a, c.code, c.detail)
		if len(a.Cookies()) != 0 {
			t.Errorf("%s: the answer sets a cookie", c.name)
		}
	}
	if n := e.count("sessions"); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
	e.wantMetrics(0, 8)
	if a := e.browser().tokenLogin(`{"token":"` + strings.Repeat("a", 100_000) + `"}`); a.StatusCode != 400 {
		t.Errorf("a body over the limit = %d", a.StatusCode)
	}
}

// TestTokenLoginExternalURL: with an external URL the Origin must be that
// one, and https gives the Secure cookie.
func TestTokenLoginExternalURL(t *testing.T) {
	e := newTokenEnv(t, "https://rm.example.com")
	wantProblem(t, "the listener's own origin", e.browser().tokenLogin(adminBody), 403, crossOrigin)
	a := e.browser().tokenLogin(adminBody, "Origin", "https://rm.example.com")
	if a.StatusCode != http.StatusNoContent {
		t.Fatalf("token login = %d %s", a.StatusCode, a.body)
	}
	checkCookie(t, a.cookie("__Host-rm_session"), "__Host-rm_session", 12*3600, true)
}

// TestTokenSessionFollowsConfig: a session of a static token ends when the
// token changes or goes away, and has the groups the token has now.
func TestTokenSessionFollowsConfig(t *testing.T) {
	e := newTokenEnv(t, "")
	b := e.browser()
	b.tokenLogin(adminBody)
	old := e.flow.Tokens
	set := func(tok ...statictoken.Token) { e.flow.Tokens = tok }

	set(statictoken.Token{Name: "admin", Token: "admin-token", Groups: []string{"team-a"}})
	if me := b.get("/v1/me"); !strings.Contains(me.body, `"roles":["viewer"]`) {
		t.Errorf("after the groups changed: %s", me.body)
	}
	set(statictoken.Token{Name: "admin", Token: "new-token", Groups: []string{"admins"}})
	if me := b.get("/v1/me"); me.StatusCode != 401 {
		t.Errorf("after the token changed = %d %s", me.StatusCode, me.body)
	}
	set()
	if me := b.get("/v1/me"); me.StatusCode != 401 {
		t.Errorf("after the token is gone = %d %s", me.StatusCode, me.body)
	}
	set(old...)
	if me := b.get("/v1/me"); me.StatusCode != 200 {
		t.Errorf("with the first config again = %d %s", me.StatusCode, me.body)
	}
}

// TestTokenLoginAgainEndsOldSession: one browser keeps one session row.
func TestTokenLoginAgainEndsOldSession(t *testing.T) {
	e := newTokenEnv(t, "")
	b := e.browser()
	b.tokenLogin(adminBody)
	b.tokenLogin(`{"token":"reader-token"}`)
	if n := e.count("sessions"); n != 1 {
		t.Errorf("sessions = %d, want 1", n)
	}
	if me := b.get("/v1/me"); !strings.Contains(me.body, "token:reader") {
		t.Errorf("/v1/me = %s", me.body)
	}
}

// TestTokenLoginWithoutProvider: the provider routes say that login with a
// provider is not configured.
func TestTokenLoginWithoutProvider(t *testing.T) {
	b := newTokenEnv(t, "").browser()
	wantProblem(t, "GET /auth/login", b.get("/auth/login"), 404, "login is not configured")
	wantProblem(t, "GET /auth/callback", b.get("/auth/callback?code=c&state=s"), 404, "login is not configured")
}

// TestTokenLoginNoTokens: a server with only a provider has no token login.
func TestTokenLoginNoTokens(t *testing.T) {
	e := newEnv(t, envOpts{})
	wantProblem(t, "token login", e.browser().tokenLogin(adminBody), 404, "login with a token is not configured")
	// A provider session is not touched by the token check.
	b := e.browser()
	b.loginOK("")
	if me := b.get("/v1/me"); me.StatusCode != 200 {
		t.Errorf("/v1/me = %d %s", me.StatusCode, me.body)
	}
}

func TestTokenLoginNoSecretsInLogs(t *testing.T) {
	e := newTokenEnv(t, "")
	b := e.browser()
	b.tokenLogin(`{"token":"wrong-secret"}`)
	b.tokenLogin(`{"tokn":"typo-secret"}`)
	b.tokenLogin(adminBody)
	id := b.sessionID()
	raw, _ := url.QueryUnescape(id)
	logs := e.logs.String()
	for name, v := range map[string]string{"token": "admin-token", "wrong token": "wrong-secret", "typo": "typo-secret",
		"session id": id, "decoded session id": raw, "CSRF token": session.CSRFToken(id)} {
		if v == "" || strings.Contains(logs, v) {
			t.Errorf("the log holds the %s (or it is empty)", name)
		}
	}
	if !strings.Contains(logs, "msg=login subject=token:admin") {
		t.Errorf("no success line:\n%s", logs)
	}
}
