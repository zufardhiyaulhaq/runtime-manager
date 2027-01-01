package api_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/login"
)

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

// withExternalURL sets the URL that the browsers use.
func withExternalURL(u string) func(*api.Deps) {
	return func(d *api.Deps) { d.ExternalURL, d.Login.ExternalURL = u, u }
}

// session logs a browser in and returns its session id.
func (h *harness) session(origin string) string {
	h.t.Helper()
	r := h.as("", "POST", "/auth/token-login", map[string]any{"token": "admin-token"}, "Content-Type", "application/json", "Origin", origin)
	for _, c := range r.Result().Cookies() {
		if c.Name == login.CookieName(strings.HasPrefix(strings.ToLower(origin), "https")) {
			return c.Name + "=" + c.Value
		}
	}
	h.t.Fatalf("login = %d %s", r.Code, r.Body)
	return ""
}

func TestCSRFRules(t *testing.T) {
	// The scheme casing differs from what a browser sends; it still matches.
	h := newHarness(t, withExternalURL("HTTPS://RM.example"))
	cookie := h.session("https://rm.example")
	_, id, _ := strings.Cut(cookie, "=")
	tok := login.CSRFToken(id)
	addon := func(n string) map[string]any { return map[string]any{"name": n, "target_namespace": n} }
	const (
		noHeader    = "missing or wrong X-CSRF-Token header"
		crossOrigin = "cross-origin request refused"
	)
	for what, c := range map[string]struct {
		hdr    []string
		detail string
	}{
		"no header":       {nil, noHeader},
		"a wrong header":  {[]string{"X-CSRF-Token", login.CSRFToken("other-session")}, noHeader},
		"an empty header": {[]string{"X-CSRF-Token", ""}, noHeader},
		"another origin":  {[]string{"X-CSRF-Token", tok, "Origin", "https://evil.example"}, crossOrigin},
		"Origin null":     {[]string{"X-CSRF-Token", tok, "Origin", "null"}, crossOrigin},
		"an empty Origin": {[]string{"X-CSRF-Token", tok, "Origin", ""}, crossOrigin},
	} {
		wantProblem(t, what, h.as("", "POST", "/v1/addons", addon("a1"), append([]string{"Cookie", cookie}, c.hdr...)...), 403, c.detail)
	}
	if r := h.as("", "GET", "/v1/addons", nil, "Cookie", cookie); r.Code != 200 {
		t.Errorf("cookie GET without header = %d, want 200: %s", r.Code, r.Body)
	}
	if r := h.as("", "POST", "/v1/addons", addon("a1"), "Cookie", cookie, "X-CSRF-Token", tok); r.Code != 201 {
		t.Errorf("cookie POST with header = %d, want 201: %s", r.Code, r.Body)
	}
	if r := h.as("", "POST", "/v1/addons", addon("a2"), "Cookie", cookie, "X-CSRF-Token", tok, "Origin", "https://rm.example"); r.Code != 201 {
		t.Errorf("cookie POST with header and our Origin = %d, want 201: %s", r.Code, r.Body)
	}
	// Every change method is checked.
	for _, req := range []string{"PATCH /v1/addons/a1", "DELETE /v1/addons/a1", "PUT /v1/clusters/c1/instances/x"} {
		method, path, _ := strings.Cut(req, " ")
		wantProblem(t, "cookie "+req+" without header", h.as("", method, path, map[string]any{}, "Cookie", cookie), 403, noHeader)
	}
	// A browser does not send a bearer token by itself, so it is not checked.
	if r := h.as("admin-token", "POST", "/v1/addons", addon("a3"), "Origin", "https://evil.example"); r.Code != 201 {
		t.Errorf("bearer POST without header = %d, want 201: %s", r.Code, r.Body)
	}
	// An open route has no login, so it is not checked.
	if r := h.as("", "POST", "/v1/catalog-sources/git1:sync", nil, "Cookie", cookie); r.Code != 202 {
		t.Errorf("cookie POST to an open route = %d, want 202: %s", r.Code, r.Body)
	}
}

// TestCSRFNoExternalURL: with no external URL the Origin is not compared, but
// the header is still needed.
func TestCSRFNoExternalURL(t *testing.T) {
	h := newHarness(t)
	cookie := h.session("http://example.com") // the Host of an httptest request
	_, id, _ := strings.Cut(cookie, "=")
	body := map[string]any{"name": "a1", "target_namespace": "a1"}
	wantProblem(t, "cookie POST without header", h.as("", "POST", "/v1/addons", body, "Cookie", cookie), 403, "missing or wrong X-CSRF-Token header")
	if r := h.as("", "POST", "/v1/addons", body, "Cookie", cookie, "X-CSRF-Token", login.CSRFToken(id), "Origin", "https://evil.example"); r.Code != 201 {
		t.Errorf("cookie POST with header = %d, want 201: %s", r.Code, r.Body)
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
