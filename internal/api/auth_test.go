package api_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/session"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/statictoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authz/roles"
)

// The test sessions: adminSession is user:alice in group admins,
// noRoleSession is user:bob in no group.
const (
	adminSession  = "admin-session-id"
	noRoleSession = "no-role-session-id"
)

// sessionAuth is a secure session Authenticator over the test sessions.
func sessionAuth() adapter.Authenticator {
	rows := map[string]struct {
		subject string
		groups  []string
	}{
		string(session.Hash(adminSession)):  {"user:alice@example.com", []string{"admins"}},
		string(session.Hash(noRoleSession)): {"user:bob@example.com", nil},
	}
	return session.New(func(_ context.Context, idHash []byte) (string, []string, bool, error) {
		r, ok := rows[string(idHash)]
		return r.subject, r.groups, ok, nil
	}, true)
}

// cookie is the Cookie header that carries session id.
func cookie(id string) string { return session.CookieName(true) + "=" + id }

// withSessions adds the session Authenticator last in the chain and sets
// the external URL.
func withSessions(externalURL string) func(*api.Deps) {
	return func(d *api.Deps) {
		d.Authenticators = append(d.Authenticators, sessionAuth())
		d.ExternalURL = externalURL
	}
}

// loginHandler is an API with no store: static tokens (admin, ops, viewer,
// and nobody with no group), then sessions. It serves only what needs no
// store, such as /v1/me and refusals.
func loginHandler(t *testing.T) *harness {
	t.Helper()
	d := api.Deps{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Authenticators: []adapter.Authenticator{statictoken.New([]statictoken.Token{
			{Name: "admin", Token: "admin-token", Groups: []string{"admins"}},
			{Name: "ops", Token: "ops-token", Groups: []string{"ops"}},
			{Name: "viewer", Token: "viewer-token", Groups: []string{"view"}},
			{Name: "nobody", Token: "nobody-token"},
		})},
		Authorizer: roles.New([]string{"admins"}, []string{"ops"}, []string{"view"}),
	}
	withSessions("https://rm.example")(&d)
	return &harness{t: t, h: api.NewHandler(d)}
}

func wantProblem(t *testing.T, what string, r resp, code int, detail string) {
	t.Helper()
	if r.Code != code {
		t.Errorf("%s = %d, want %d: %s", what, r.Code, code, r.Body)
		return
	}
	if detail != "" && r.json(t)["detail"] != detail {
		t.Errorf("%s detail = %v, want %q", what, r.json(t)["detail"], detail)
	}
}

func TestCSRFRules(t *testing.T) {
	// The scheme casing differs from what a browser sends; it still matches.
	h := newHarness(t, withSessions("HTTPS://RM.example"))
	tok := session.CSRFToken(adminSession)
	addon := func(n string) map[string]any { return map[string]any{"name": n, "target_namespace": n} }
	const (
		noHeader    = "missing or wrong X-CSRF-Token header"
		crossOrigin = "cross-origin request refused"
	)

	wantProblem(t, "cookie POST without header", h.as("", "POST", "/v1/addons", addon("a1"), "Cookie", cookie(adminSession)), 403, noHeader)
	wantProblem(t, "cookie POST with wrong header", h.as("", "POST", "/v1/addons", addon("a1"), "Cookie", cookie(adminSession), "X-CSRF-Token", session.CSRFToken(noRoleSession)), 403, noHeader)
	wantProblem(t, "cookie POST with an empty header", h.as("", "POST", "/v1/addons", addon("a1"), "Cookie", cookie(adminSession), "X-CSRF-Token", ""), 403, noHeader)
	wantProblem(t, "cookie POST from another origin", h.as("", "POST", "/v1/addons", addon("a1"), "Cookie", cookie(adminSession), "X-CSRF-Token", tok, "Origin", "https://evil.example"), 403, crossOrigin)
	wantProblem(t, "cookie POST with Origin null", h.as("", "POST", "/v1/addons", addon("a1"), "Cookie", cookie(adminSession), "X-CSRF-Token", tok, "Origin", "null"), 403, crossOrigin)
	wantProblem(t, "cookie POST with an empty Origin", h.as("", "POST", "/v1/addons", addon("a1"), "Cookie", cookie(adminSession), "X-CSRF-Token", tok, "Origin", ""), 403, crossOrigin)
	if r := h.as("", "GET", "/v1/addons", nil, "Cookie", cookie(adminSession)); r.Code != 200 {
		t.Errorf("cookie GET without header = %d, want 200: %s", r.Code, r.Body)
	}
	if r := h.as("", "POST", "/v1/addons", addon("a1"), "Cookie", cookie(adminSession), "X-CSRF-Token", tok); r.Code != 201 {
		t.Errorf("cookie POST with header = %d, want 201: %s", r.Code, r.Body)
	}
	if r := h.as("", "POST", "/v1/addons", addon("a2"), "Cookie", cookie(adminSession), "X-CSRF-Token", tok, "Origin", "https://rm.example"); r.Code != 201 {
		t.Errorf("cookie POST with header and our Origin = %d, want 201: %s", r.Code, r.Body)
	}
	// Every change method is checked.
	for _, req := range []string{"PATCH /v1/addons/a1", "DELETE /v1/addons/a1", "PUT /v1/clusters/c1/instances/x"} {
		method, path, _ := strings.Cut(req, " ")
		wantProblem(t, "cookie "+req+" without header", h.as("", method, path, map[string]any{}, "Cookie", cookie(adminSession)), 403, noHeader)
	}
	// A bearer principal has no CSRF token, so it is not checked.
	if r := h.as("admin-token", "POST", "/v1/addons", addon("a3"), "Origin", "https://evil.example"); r.Code != 201 {
		t.Errorf("bearer POST without header = %d, want 201: %s", r.Code, r.Body)
	}
	// An anonymous route has no principal, so it is not checked.
	if r := h.as("", "POST", "/v1/catalog-sources/git1:sync", nil, "Cookie", cookie(adminSession)); r.Code != 202 {
		t.Errorf("cookie POST to an anonymous route = %d, want 202: %s", r.Code, r.Body)
	}
}

// TestCSRFNoExternalURL: with no external URL the Origin is not compared, but
// the header is still needed.
func TestCSRFNoExternalURL(t *testing.T) {
	h := newHarness(t, withSessions(""))
	tok := session.CSRFToken(adminSession)
	wantProblem(t, "cookie POST without header", h.as("", "POST", "/v1/addons", map[string]any{"name": "a1", "target_namespace": "a1"}, "Cookie", cookie(adminSession), "Origin", "https://rm.example"), 403, "missing or wrong X-CSRF-Token header")
	if r := h.as("", "POST", "/v1/addons", map[string]any{"name": "a1", "target_namespace": "a1"}, "Cookie", cookie(adminSession), "X-CSRF-Token", tok, "Origin", "https://evil.example"); r.Code != 201 {
		t.Errorf("cookie POST with header = %d, want 201: %s", r.Code, r.Body)
	}
}

func TestBearerBeatsCookie(t *testing.T) {
	h := loginHandler(t)
	r := h.as("wrong-token", "GET", "/v1/me", nil, "Cookie", cookie(adminSession))
	wantProblem(t, "bad bearer with a good cookie", r, 401, "")
	// A good bearer wins over the cookie: the caller is the token.
	r = h.as("viewer-token", "GET", "/v1/me", nil, "Cookie", cookie(adminSession))
	if r.Code != 200 || r.json(t)["subject"] != "token:viewer" || r.json(t)["csrf_token"] != nil {
		t.Errorf("good bearer with a cookie = %d %s", r.Code, r.Body)
	}
}

// TestBasicHeaderUsesCookie: an Authorization header that is not Bearer
// (Basic from an auth proxy in front) does not hide the cookie, and the CSRF
// rule still applies.
func TestBasicHeaderUsesCookie(t *testing.T) {
	h := loginHandler(t)
	const basic = "Basic dXNlcjpwYXNz"
	r := h.as("", "GET", "/v1/me", nil, "Cookie", cookie(adminSession), "Authorization", basic)
	if r.Code != 200 || r.json(t)["subject"] != "user:alice@example.com" || r.json(t)["csrf_token"] != session.CSRFToken(adminSession) {
		t.Errorf("Basic header with a good cookie = %d %s", r.Code, r.Body)
	}
	wantProblem(t, "Basic header, cookie POST without X-CSRF-Token",
		h.as("", "POST", "/v1/addons", map[string]any{"name": "a1", "target_namespace": "a1"}, "Cookie", cookie(adminSession), "Authorization", basic),
		403, "missing or wrong X-CSRF-Token header")
	wantProblem(t, "lower-case bearer with a good cookie", h.as("", "GET", "/v1/me", nil, "Cookie", cookie(adminSession), "Authorization", "bearer wrong-token"), 401, "")
}

func TestUnknownSession401(t *testing.T) {
	wantProblem(t, "unknown session", loginHandler(t).as("", "GET", "/v1/me", nil, "Cookie", cookie("no-such-id")), 401, "")
}

// brokenAuth recognises nothing and fails every request.
type brokenAuth struct{}

func (brokenAuth) Name() string { return "broken" }
func (brokenAuth) Authenticate(*http.Request) (adapter.Principal, bool, error) {
	return adapter.Principal{}, false, errors.New("the session store is down")
}

// TestAuthenticatorErrorLogged: an Authenticator error is a 401 with a fixed
// text, and a warn log line with the Authenticator's name and its error. The
// line never holds the request's credential.
func TestAuthenticatorErrorLogged(t *testing.T) {
	var logs bytes.Buffer
	h := api.NewHandler(api.Deps{
		Logger:         slog.New(slog.NewTextHandler(&logs, nil)),
		Authenticators: []adapter.Authenticator{brokenAuth{}},
		Authorizer:     roles.New([]string{"admins"}, nil, nil),
	})
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/v1/me", nil)
	r.Header.Set("Authorization", "Bearer secret-bearer-value")
	r.Header.Set("Cookie", "rm_session=secret-cookie-value")
	h.ServeHTTP(rec, r)
	if rec.Code != 401 || !strings.Contains(rec.Body.String(), `"detail":"authentication failed"`) {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body)
	}
	out := logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "authenticator=broken") || !strings.Contains(out, "the session store is down") {
		t.Errorf("no warn line with the name and the error:\n%s", out)
	}
	for _, secret := range []string{"secret-bearer-value", "secret-cookie-value"} {
		if strings.Contains(out, secret) {
			t.Errorf("the log holds %q:\n%s", secret, out)
		}
	}
}

// TestNeedLoginText: a request with no credential is told to log in, and the
// bearer challenge stays.
func TestNeedLoginText(t *testing.T) {
	rec := httptest.NewRecorder()
	baseHandler(t, nil).ServeHTTP(rec, httptest.NewRequest("GET", "/v1/me", nil))
	if rec.Code != 401 || !strings.Contains(rec.Body.String(), `"detail":"log in"`) {
		t.Errorf("answer = %d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer realm="runtime-manager"` {
		t.Errorf("WWW-Authenticate = %q", got)
	}
}
