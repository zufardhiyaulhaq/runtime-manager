package server_test

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/fakeidp"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// loginServer runs the server with login on, against idp. The external URL
// is the API listener's own address, so the provider sends the browser back
// to this server. The static tokens are admin-token (group admins) and,
// when jwtToken is set, a token named "jwt" whose value is jwtToken.
func loginServer(t *testing.T, idp *fakeidp.IDP, jwtToken string, opts ...server.Option) *running {
	t.Helper()
	st := dbEnv(t)
	t.Setenv("TEST_ADMIN_TOKEN", "admin-token")
	t.Setenv("TEST_JWT_TOKEN", jwtToken)
	apiL, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tokens := "  - {name: admin, token_env: TEST_ADMIN_TOKEN, groups: [admins]}\n"
	if jwtToken != "" {
		tokens += "  - {name: jwt, token_env: TEST_JWT_TOKEN, groups: [admins]}\n"
	}
	body := "external_url: http://" + apiL.Addr().String() + "\n" +
		"reconcile:\n  interval: 200ms\n" +
		"auth:\n  static_tokens:\n" + tokens +
		"  roles:\n    admin: [admins]\n    viewer: [team-a]\n" +
		"  oidc:\n    issuer: " + idp.Issuer() + "\n    client_id: rm\n"
	opts = append(opts, server.WithOIDCRetry(50*time.Millisecond))
	return startConfig(t, apiL, st, body, opts...)
}

// get sends a GET with the given headers and does not follow redirects.
func (r *running) get(t *testing.T, path string, headers ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", r.url+path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// subject is the subject of a /v1/me answer, or "" when it is not 200.
func (r *running) subject(t *testing.T, headers ...string) string {
	t.Helper()
	code, body := r.get(t, "/v1/me", headers...)
	if code != 200 {
		return ""
	}
	var me struct{ Subject string }
	_ = json.Unmarshal([]byte(body), &me)
	return me.Subject
}

// metric returns the value text of the metric line that starts with name
// (with its labels), or "" when there is none.
func (r *running) metric(t *testing.T, name string) string {
	t.Helper()
	resp, err := http.Get(r.ops + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, name+" "); ok {
			return v
		}
	}
	return ""
}

// waitForProvider waits until the server has discovered the provider. The
// service is ready before that, so a login right after the start can be 503.
func waitForProvider(t *testing.T, r *running) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for r.metric(t, "runtime_manager_oidc_ready") != "1" {
		if time.Now().After(deadline) {
			t.Fatal("the server did not discover the identity provider in 10 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// browserLogin logs in through the provider with a cookie jar, as a browser
// does, and returns the session cookie. It fails the test when the login
// does not end on /v1/me as user:user@example.com.
func browserLogin(t *testing.T, r *running) *http.Cookie {
	t.Helper()
	waitForProvider(t, r)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	resp, err := c.Get(r.url + "/auth/login?return_to=/v1/me")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/v1/me" || !strings.Contains(string(b), `"subject":"user:user@example.com"`) {
		t.Fatalf("login ended on %s with %d %s", resp.Request.URL, resp.StatusCode, b)
	}
	req, _ := http.NewRequest("GET", r.url, nil)
	for _, ck := range jar.Cookies(req.URL) {
		if ck.Name == "rm_session" {
			return ck
		}
	}
	t.Fatal("no rm_session cookie after the login")
	return nil
}

// TestServerStartsWithProviderDown: the service starts while the provider
// is down. Static tokens work, login is 503 and the service is ready. When
// the provider comes up, login works with no restart.
func TestServerStartsWithProviderDown(t *testing.T) {
	idp := fakeidp.New(t, "rm")
	idp.SetDown(true)
	r := loginServer(t, idp, "") // start waits for /readyz 200
	if code, body := r.get(t, "/v1/clusters", "Authorization", "Bearer admin-token"); code != 200 {
		t.Errorf("static token = %d %s", code, body)
	}
	if code, body := r.get(t, "/auth/login"); code != 503 {
		t.Errorf("/auth/login with the provider down = %d %s", code, body)
	}
	if v := r.metric(t, "runtime_manager_oidc_ready"); v != "0" {
		t.Errorf("oidc_ready = %q, want 0", v)
	}
	// Discovery fails a few more times; the service stays ready.
	time.Sleep(200 * time.Millisecond)
	if resp, err := http.Get(r.ops + "/readyz"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("readyz with the provider down: %v %v", resp, err)
	}

	idp.SetDown(false)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if code, _ := r.get(t, "/auth/login"); code == http.StatusFound {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("login did not start working after the provider came up")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if v := r.metric(t, "runtime_manager_oidc_ready"); v != "1" {
		t.Errorf("oidc_ready = %q, want 1", v)
	}
	ck := browserLogin(t, r)
	if s := r.subject(t, "Cookie", ck.Name+"="+ck.Value); s != "user:user@example.com" {
		t.Errorf("session subject = %q", s)
	}
	if v := r.metric(t, `runtime_manager_logins_total{result="ok"}`); v != "1" {
		t.Errorf(`logins_total{result="ok"} = %q, want 1`, v)
	}
	if code, _ := r.get(t, "/v1/clusters", "Authorization", "Bearer admin-token"); code != 200 {
		t.Errorf("static token after the provider came up = %d", code)
	}
}

// firstAuth is a WithAuthenticator Authenticator: it takes one bearer value.
type firstAuth struct{ token string }

func (f firstAuth) Name() string { return "first" }
func (f firstAuth) Authenticate(r *http.Request) (adapter.Principal, bool, error) {
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		return adapter.Principal{}, false, nil
	}
	return adapter.Principal{Subject: "first:caller", Groups: []string{"admins"}}, true, nil
}

// TestChainOrder: WithAuthenticator ones, then oidc, then static tokens,
// then the session cookie, which is ignored when Authorization is set.
func TestChainOrder(t *testing.T) {
	idp := fakeidp.New(t, "rm")
	jwt := func(email string, exp time.Time) string {
		return idp.Sign(map[string]any{"iss": idp.Issuer(), "aud": "rm", "sub": email, "email": email,
			"email_verified": true, "groups": []string{"admins"}, "iat": time.Now().Unix(), "exp": exp.Unix()})
	}
	hour := time.Now().Add(time.Hour)
	ours := jwt("jwt@example.com", hour)      // also a static token value
	custom := jwt("custom@example.com", hour) // also the WithAuthenticator token
	expired := jwt("old@example.com", time.Now().Add(-time.Hour))
	r := loginServer(t, idp, ours, server.WithAuthenticator(firstAuth{token: custom}))
	ck := browserLogin(t, r)
	cookie := ck.Name + "=" + ck.Value

	for _, c := range []struct {
		name    string
		headers []string
		want    string
	}{
		{"a WithAuthenticator one comes before oidc", []string{"Authorization", "Bearer " + custom}, "first:caller"},
		{"oidc comes before the static tokens", []string{"Authorization", "Bearer " + ours}, "user:jwt@example.com"},
		{"an our-issuer JWT that fails is refused, not passed on", []string{"Authorization", "Bearer " + expired}, ""},
		{"a static token still works", []string{"Authorization", "Bearer admin-token"}, "token:admin"},
		{"the session cookie works alone", []string{"Cookie", cookie}, "user:user@example.com"},
		{"a cookie with a bad bearer is ignored", []string{"Cookie", cookie, "Authorization", "Bearer wrong"}, ""},
		{"a cookie with a good bearer is ignored", []string{"Cookie", cookie, "Authorization", "Bearer admin-token"}, "token:admin"},
	} {
		if got := r.subject(t, c.headers...); got != c.want {
			t.Errorf("%s: subject = %q, want %q", c.name, got, c.want)
		}
	}
	if code, body := r.get(t, "/v1/me", "Authorization", "Bearer "+expired); code != 401 || !strings.Contains(body, "authentication failed") {
		t.Errorf("expired our-issuer JWT = %d %s, want 401 authentication failed", code, body)
	}
}

// TestTokenLoginWithoutOIDC: with static tokens and no auth.oidc a browser
// logs in with a token and no external_url. The provider routes are 404.
func TestTokenLoginWithoutOIDC(t *testing.T) {
	r := start(t)
	for _, p := range []string{"/auth/login", "/auth/callback?code=x&state=y"} {
		if code, body := r.get(t, p); code != 404 {
			t.Errorf("GET %s = %d %s, want 404", p, code, body)
		}
	}
	resp, err := http.Post(r.url+"/auth/token-login", "application/json", strings.NewReader(`{"token":"admin-token"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || len(resp.Cookies()) != 1 {
		t.Fatalf("token login = %d with cookies %v", resp.StatusCode, resp.Cookies())
	}
	ck := resp.Cookies()[0]
	if s := r.subject(t, "Cookie", ck.Name+"="+ck.Value); s != "token:admin" {
		t.Errorf("session subject = %q", s)
	}
	if v := r.metric(t, `runtime_manager_logins_total{result="ok"}`); v != "1" {
		t.Errorf(`logins_total{result="ok"} = %q, want 1`, v)
	}
	if v := r.metric(t, "runtime_manager_oidc_ready"); v != "0" {
		t.Errorf("oidc_ready = %q, want 0", v)
	}
}

// TestTokenLoginWithOIDC: both logins work on one server.
func TestTokenLoginWithOIDC(t *testing.T) {
	r := loginServer(t, fakeidp.New(t, "rm"), "")
	browserLogin(t, r)
	resp, err := http.Post(r.url+"/auth/token-login", "application/json", strings.NewReader(`{"token":"admin-token"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("token login = %d", resp.StatusCode)
	}
}

// TestLoginOffWithoutConfig: with no auth.oidc and no static token every
// /auth route is 404 or 401.
func TestLoginOffWithoutConfig(t *testing.T) {
	st := dbEnv(t)
	apiL, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := startConfig(t, apiL, st, "{}\n")
	for _, p := range []string{"/auth/login", "/auth/callback?code=x&state=y"} {
		if code, body := r.get(t, p); code != 404 {
			t.Errorf("GET %s = %d %s, want 404", p, code, body)
		}
	}
	resp, err := http.Post(r.url+"/auth/token-login", "application/json", strings.NewReader(`{"token":""}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("token login = %d, want 404", resp.StatusCode)
	}
}
