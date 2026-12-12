package login_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"

	apispec "github.com/zufardhiyaulhaq/runtime-manager/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/fakeidp"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/login"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/oidc"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/session"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/statictoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authz/roles"
)

const clientSecret = "test-client-secret"

// logBuffer is a bytes.Buffer safe for concurrent log writes.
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

// counter counts the login metric.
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

func (c *counter) get() (ok, failed int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ok, c.failed
}

// tokenRecorder keeps every answer of the provider's /token, so a test can
// look for the tokens in the logs.
type tokenRecorder struct {
	mu      sync.Mutex
	answers []string
}

func (t *tokenRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil || r.URL.Path != "/token" {
		return resp, err
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(b))
	t.mu.Lock()
	t.answers = append(t.answers, string(b))
	t.mu.Unlock()
	return resp, nil
}

// tokens returns the id_token and access_token of every /token answer.
func (t *tokenRecorder) tokens() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for _, a := range t.answers {
		var m map[string]any
		if json.Unmarshal([]byte(a), &m) == nil {
			for _, k := range []string{"id_token", "access_token"} {
				if s, _ := m[k].(string); s != "" {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

type env struct {
	t       *testing.T
	idp     *fakeidp.IDP
	st      *store.Store
	flow    *login.Flow
	srv     *httptest.Server
	logs    *logBuffer
	metrics *counter
	tokens  *tokenRecorder
}

type envOpts struct {
	// down starts the provider down; it is not ready until SetDown(false).
	down bool
	// externalURL replaces the test server's URL as the Flow's ExternalURL.
	externalURL string
	// noLogin leaves Services.Login nil.
	noLogin bool
	// store replaces the fresh test store.
	store *store.Store
}

// slowStore opens a migrated store in a fresh schema with a pool of 10
// connections, where each insert into login_states takes sleep: a busy
// database.
func slowStore(t *testing.T, sleep time.Duration) *store.Store {
	t.Helper()
	u := storetest.URL(t)
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	s, err := store.OpenInSchema(context.Background(), u+sep+"pool_max_conns=10", storetest.Schema())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.DropSchema(context.Background())
		s.Close()
	})
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, s, `CREATE FUNCTION slow_login_insert() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_sleep(`+strconv.FormatFloat(sleep.Seconds(), 'f', 3, 64)+`); RETURN NEW; END $$`)
	storetest.Exec(t, s, `CREATE TRIGGER slow_login_insert BEFORE INSERT ON login_states
		FOR EACH ROW EXECUTE FUNCTION slow_login_insert()`)
	return s
}

// newEnv runs the API with the login on a test server, against a fake
// provider and a fresh database.
func newEnv(t *testing.T, o envOpts) *env {
	t.Helper()
	idp := fakeidp.New(t, "rm")
	if o.down {
		idp.SetDown(true)
	}
	st := o.store
	if st == nil {
		st = storetest.New(t)
	}
	logs := &logBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rec := &tokenRecorder{}
	prov := oidc.NewProvider(oidc.ProviderOptions{Issuer: idp.Issuer(), Logger: logger, RetryEvery: 50 * time.Millisecond,
		HTTPClient: &http.Client{Timeout: 10 * time.Second, Transport: rec}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); prov.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	if !o.down {
		waitReady(t, prov)
	}
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	ext := srv.URL
	if o.externalURL != "" {
		ext = o.externalURL
	}
	m := &counter{}
	flow := &login.Flow{Store: st, Provider: prov, ClientID: "rm", ClientSecret: clientSecret, ExternalURL: ext,
		Scopes: []string{"openid", "email", "groups"}, MaxAge: 12 * time.Hour, Idle: 2 * time.Hour,
		Metrics: m, Logger: logger}
	d := api.Deps{Logger: logger, Store: st, ExternalURL: ext,
		Authenticators: []adapter.Authenticator{
			statictoken.New([]statictoken.Token{{Name: "admin", Token: "admin-token", Groups: []string{"admins"}}}),
			session.New(flow.Lookup, flow.Secure()),
		},
		Authorizer: roles.New([]string{"admins"}, []string{"ops"}, []string{"team-a"}),
	}
	if !o.noLogin {
		d.Services.Login = flow
	}
	h = api.NewHandler(d)
	return &env{t: t, idp: idp, st: st, flow: flow, srv: srv, logs: logs, metrics: m, tokens: rec}
}

func waitReady(t *testing.T, p *oidc.Provider) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !p.Ready() {
		if time.Now().After(deadline) {
			t.Fatal("the provider is not ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

var specDoc = func() *openapi3.T {
	doc, err := openapi3.NewLoader().LoadFromData(apispec.OpenAPI)
	if err != nil {
		panic(err)
	}
	return doc
}()

// specCheck checks every answer of the API against api/openapi.yaml.
type specCheck struct {
	t    *testing.T
	host string
}

func (s specCheck) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil || r.URL.Host != s.host {
		return resp, err
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	opID, params, ok := api.Match(r.Method, r.URL.Path)
	if !ok {
		return resp, nil
	}
	var route *routers.Route
	for tmpl, item := range specDoc.Paths.Map() {
		for m, op := range item.Operations() {
			if op.OperationID == opID {
				route = &routers.Route{Spec: specDoc, Path: tmpl, PathItem: item, Method: m, Operation: op}
			}
		}
	}
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route},
		Status:                 resp.StatusCode,
		Header:                 resp.Header,
		Body:                   io.NopCloser(bytes.NewReader(body)),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true},
	}
	if err := openapi3filter.ValidateResponse(context.Background(), in); err != nil {
		s.t.Errorf("%s %s → %d does not match openapi.yaml: %v\nbody: %s", r.Method, r.URL.Path, resp.StatusCode, err, body)
	}
	return resp, nil
}

// browser is a client with a cookie jar that does not follow redirects.
type browser struct {
	e *env
	c *http.Client
}

func (e *env) browser() *browser {
	jar, _ := cookiejar.New(nil)
	u, _ := url.Parse(e.srv.URL)
	return &browser{e: e, c: &http.Client{Jar: jar, Transport: specCheck{t: e.t, host: u.Host},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

type answer struct {
	*http.Response
	body string
}

// do sends a request; hdr are header name, value pairs.
func (b *browser) do(method, rawURL string, hdr ...string) answer {
	b.e.t.Helper()
	if strings.HasPrefix(rawURL, "/") {
		rawURL = b.e.srv.URL + rawURL
	}
	r, err := http.NewRequest(method, rawURL, nil)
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
	body, _ := io.ReadAll(resp.Body)
	return answer{resp, string(body)}
}

func (b *browser) get(rawURL string, hdr ...string) answer { return b.do("GET", rawURL, hdr...) }

func (a answer) detail(t *testing.T) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(a.body), &m); err != nil {
		t.Fatalf("body %q: %v", a.body, err)
	}
	d, _ := m["detail"].(string)
	return d
}

func (a answer) cookie(name string) *http.Cookie {
	for _, c := range a.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// start opens /auth/login and the provider's /authorize, and returns the
// callback URL the provider sent the browser to (not opened yet).
func (b *browser) start(returnTo string) string {
	b.e.t.Helper()
	path := "/auth/login"
	if returnTo != "" {
		path += "?return_to=" + url.QueryEscape(returnTo)
	}
	a := b.get(path)
	if a.StatusCode != http.StatusFound {
		b.e.t.Fatalf("login = %d %s", a.StatusCode, a.body)
	}
	a = b.get(a.Header.Get("Location"))
	if a.StatusCode != http.StatusFound {
		b.e.t.Fatalf("authorize = %d %s", a.StatusCode, a.body)
	}
	return a.Header.Get("Location")
}

// loginOK logs the browser in and returns the callback answer.
func (b *browser) loginOK(returnTo string) answer {
	b.e.t.Helper()
	a := b.get(b.start(returnTo))
	if a.StatusCode != http.StatusFound {
		b.e.t.Fatalf("callback = %d %s", a.StatusCode, a.body)
	}
	return a
}

func (b *browser) sessionID() string {
	u, _ := url.Parse(b.e.srv.URL)
	for _, c := range b.c.Jar.Cookies(u) {
		if c.Name == session.CookieName(false) {
			return c.Value
		}
	}
	return ""
}

func (e *env) count(table string) int {
	e.t.Helper()
	var n int
	if err := e.st.Pool().QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) wantMetrics(ok, failed int) {
	e.t.Helper()
	if nOK, nFailed := e.metrics.get(); nOK != ok || nFailed != failed {
		e.t.Errorf("logins ok=%d failed=%d, want ok=%d failed=%d", nOK, nFailed, ok, failed)
	}
}

func wantProblem(t *testing.T, what string, a answer, code int, detail string) {
	t.Helper()
	if a.StatusCode != code {
		t.Errorf("%s = %d, want %d: %s", what, a.StatusCode, code, a.body)
		return
	}
	if a.Header.Get("Content-Type") != "application/problem+json" {
		t.Errorf("%s Content-Type = %q", what, a.Header.Get("Content-Type"))
	}
	if got := a.detail(t); got != detail {
		t.Errorf("%s detail = %q, want %q", what, got, detail)
	}
}

// loginCookie is the name of the (plain) login cookie of state.
func loginCookie(state string) string { return session.LoginStateCookieName(false, state) }

// loginState is the value of the login cookie that a /auth/login answer set.
// The cookie's name must be the one of its state.
func loginState(t *testing.T, a answer) string {
	t.Helper()
	var c *http.Cookie
	for _, ck := range a.Cookies() {
		if strings.HasPrefix(ck.Name, "rm_login_") {
			c = ck
		}
	}
	if a.StatusCode != http.StatusFound || c == nil {
		t.Fatalf("login = %d with no rm_login_ cookie: %s", a.StatusCode, a.body)
	}
	if c.Name != loginCookie(c.Value) {
		t.Fatalf("login cookie %s is not named for its state", c.Name)
	}
	return c.Value
}

func checkCookie(t *testing.T, c *http.Cookie, name string, maxAge int, secure bool) {
	t.Helper()
	if c == nil {
		t.Errorf("no Set-Cookie %s", name)
		return
	}
	if c.Name != name || c.MaxAge != maxAge || c.Secure != secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Errorf("Set-Cookie %s = %s, want Max-Age %d, Secure %v, HttpOnly, SameSite=Lax, Path=/", name, c.String(), maxAge, secure)
	}
}

const (
	badState    = "the login state is missing or does not match; start the login again"
	notReady    = "the identity provider is not ready; try again later"
	exchangeErr = "the identity provider did not accept the login; start the login again"
	badToken    = "the ID token is not valid"
	badNonce    = "the ID token does not match this login; start the login again"
)

func TestLoginHappyPath(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	a := b.get("/auth/login?return_to=" + url.QueryEscape("/v1/me"))
	if a.StatusCode != http.StatusFound {
		t.Fatalf("login = %d %s", a.StatusCode, a.body)
	}
	if !strings.HasPrefix(a.Header.Get("Location"), e.idp.Issuer()+"/authorize?") {
		t.Errorf("login Location = %s", a.Header.Get("Location"))
	}
	lc := loginCookie(loginState(t, a))
	checkCookie(t, a.cookie(lc), lc, 600, false)
	if a.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("login Cache-Control = %q", a.Header.Get("Cache-Control"))
	}
	q, _ := url.Parse(a.Header.Get("Location"))
	if got := q.Query().Get("redirect_uri"); got != e.srv.URL+"/auth/callback" {
		t.Errorf("redirect_uri = %s", got)
	}
	if got := q.Query().Get("scope"); got != "openid email groups" {
		t.Errorf("scope = %q", got)
	}
	a = b.get(a.Header.Get("Location"))
	a = b.get(a.Header.Get("Location"))
	if a.StatusCode != http.StatusFound || a.Header.Get("Location") != "/v1/me" {
		t.Fatalf("callback = %d Location %q %s", a.StatusCode, a.Header.Get("Location"), a.body)
	}
	checkCookie(t, a.cookie("rm_session"), "rm_session", int((12 * time.Hour).Seconds()), false)
	checkCookie(t, a.cookie(lc), lc, -1, false)
	a = b.get("/v1/me")
	if a.StatusCode != 200 || !strings.Contains(a.body, `"subject":"user:user@example.com"`) || !strings.Contains(a.body, `"groups":["team-a"]`) ||
		!strings.Contains(a.body, `"roles":["viewer"]`) || !strings.Contains(a.body, session.CSRFToken(b.sessionID())) {
		t.Errorf("/v1/me = %d %s", a.StatusCode, a.body)
	}
	if n := e.count("sessions"); n != 1 {
		t.Errorf("sessions = %d, want 1", n)
	}
	if n := e.count("login_states"); n != 0 {
		t.Errorf("login_states = %d, want 0", n)
	}
	var hash []byte
	if err := e.st.Pool().QueryRow(context.Background(), "SELECT id_hash FROM sessions").Scan(&hash); err != nil || !bytes.Equal(hash, session.Hash(b.sessionID())) {
		t.Errorf("sessions.id_hash is not the SHA-256 of the cookie (err %v)", err)
	}
	e.wantMetrics(1, 0)
	if !strings.Contains(e.logs.String(), `msg=login subject=user:user@example.com`) {
		t.Errorf("no login log line:\n%s", e.logs)
	}
}

// TestLoginSecureCookies: an https external URL, in any casing, gives
// Secure cookies with the __Host- names.
func TestLoginSecureCookies(t *testing.T) {
	e := newEnv(t, envOpts{externalURL: "HTTPS://rm.example"})
	rec := httptest.NewRecorder()
	e.flow.Start(rec, httptest.NewRequest("GET", "/auth/login", nil))
	res := rec.Result()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("login = %d %s", res.StatusCode, rec.Body)
	}
	var lc *http.Cookie
	for _, c := range res.Cookies() {
		lc = c
	}
	if lc == nil {
		t.Fatal("no login cookie")
	}
	secureName := session.LoginStateCookieName(true, lc.Value)
	if !strings.HasPrefix(secureName, "__Host-rm_login_") {
		t.Errorf("secure login cookie name = %s", secureName)
	}
	checkCookie(t, lc, secureName, 600, true)
	authz, _ := url.Parse(res.Header.Get("Location"))
	if got := authz.Query().Get("redirect_uri"); got != "HTTPS://rm.example/auth/callback" {
		t.Errorf("redirect_uri = %s", got)
	}
	// The provider sends the browser to the callback; open it by hand.
	b := e.browser()
	cb, err := url.Parse(b.get(authz.String()).Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/auth/callback?"+cb.RawQuery, nil)
	r.AddCookie(&http.Cookie{Name: secureName, Value: lc.Value})
	rec = httptest.NewRecorder()
	e.flow.Callback(rec, r)
	res = rec.Result()
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/" {
		t.Fatalf("callback = %d %q %s", res.StatusCode, res.Header.Get("Location"), rec.Body)
	}
	got := map[string]*http.Cookie{}
	for _, c := range res.Cookies() {
		got[c.Name] = c
	}
	checkCookie(t, got["__Host-rm_session"], "__Host-rm_session", int((12 * time.Hour).Seconds()), true)
	checkCookie(t, got[secureName], secureName, -1, true)
	if !e.flow.Secure() {
		t.Error("Secure() = false for an https external URL")
	}
}

func TestLoginUsesPKCE(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	a := b.get("/auth/login")
	authz, _ := url.Parse(a.Header.Get("Location"))
	var verifier, nonce string
	if err := e.st.Pool().QueryRow(context.Background(), "SELECT verifier, nonce FROM login_states").Scan(&verifier, &nonce); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(verifier))
	q := authz.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Errorf("authorize query %v, want the S256 challenge of the stored verifier", q)
	}
	if q.Get("nonce") != nonce || q.Get("state") == "" || q.Get("state") != loginState(t, a) {
		t.Errorf("authorize query %v: nonce or state is wrong", q)
	}
	cb := b.get(authz.String()).Header.Get("Location")
	// With another verifier the provider refuses the code.
	storetest.Exec(t, e.st, "UPDATE login_states SET verifier = verifier || 'x'")
	wantProblem(t, "callback with a wrong verifier", b.get(cb), 400, exchangeErr)
	if n := e.count("sessions"); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
	e.wantMetrics(0, 1)
}

// TestCallbackStateMustMatchCookie is Review Focus 1: an attacker's
// callback URL opened in a victim's browser.
func TestCallbackStateMustMatchCookie(t *testing.T) {
	e := newEnv(t, envOpts{})
	victim, attacker := e.browser(), e.browser()
	victim.start("")
	attackerCB := attacker.start("")
	wantProblem(t, "the attacker's callback in the victim's browser", victim.get(attackerCB), 400, badState)
	wantProblem(t, "a callback with no login cookie", e.browser().get(attackerCB), 400, badState)
	cb, _ := url.Parse(attackerCB)
	wantProblem(t, "the state's cookie name with another value", victim.get(attackerCB, "Cookie", loginCookie(cb.Query().Get("state"))+"=another-value"), 400, badState)
	q := cb.Query()
	q.Del("state")
	wantProblem(t, "a callback with no state", attacker.get("/auth/callback?"+q.Encode()), 400, badState)
	q = cb.Query()
	q.Del("code")
	wantProblem(t, "a callback with no code", attacker.get("/auth/callback?"+q.Encode()), 400, badState)
	if n := e.count("sessions"); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
	// Neither row was taken: both logins are still pending, and the
	// attacker's own login still works.
	if n := e.count("login_states"); n != 2 {
		t.Errorf("login_states = %d, want 2", n)
	}
	e.wantMetrics(0, 5)
	if a := attacker.get(attackerCB); a.StatusCode != http.StatusFound {
		t.Errorf("the attacker's own callback = %d %s", a.StatusCode, a.body)
	}
	if n := e.count("login_states"); n != 1 {
		t.Errorf("login_states = %d, want 1 (the victim's)", n)
	}
}

// TestTwoLoginsInOneBrowser: 2 tabs of one browser start a login each; each
// has its own login cookie, so both callbacks work, in any order.
func TestTwoLoginsInOneBrowser(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	first := b.start("/v1/me")
	second := b.start("/v1/clusters")
	for _, tc := range []struct{ cb, want string }{{first, "/v1/me"}, {second, "/v1/clusters"}} {
		a := b.get(tc.cb)
		if a.StatusCode != http.StatusFound || a.Header.Get("Location") != tc.want {
			t.Errorf("callback to %s = %d %q %s", tc.want, a.StatusCode, a.Header.Get("Location"), a.body)
		}
		u, _ := url.Parse(tc.cb)
		lc := loginCookie(u.Query().Get("state"))
		checkCookie(t, a.cookie(lc), lc, -1, false)
	}
	if n := e.count("login_states"); n != 0 {
		t.Errorf("login_states = %d, want 0", n)
	}
	e.wantMetrics(2, 0)
}

// TestLoginAgainEndsOldSession: a browser that logs in again while its
// session is live ends the old session, so its id no longer works. Another
// browser's session is not touched.
func TestLoginAgainEndsOldSession(t *testing.T) {
	e := newEnv(t, envOpts{})
	other := e.browser()
	other.loginOK("")
	b := e.browser()
	b.loginOK("")
	old := b.sessionID()
	b.loginOK("")
	if b.sessionID() == "" || b.sessionID() == old {
		t.Fatal("the second login did not set a new session cookie")
	}
	if n := e.count("sessions"); n != 2 {
		t.Errorf("sessions = %d, want 2 (one per browser)", n)
	}
	if a := e.browser().get("/v1/me", "Cookie", "rm_session="+old); a.StatusCode != 401 {
		t.Errorf("/v1/me with the old session = %d %s", a.StatusCode, a.body)
	}
	for name, br := range map[string]*browser{"this": b, "the other": other} {
		if a := br.get("/v1/me"); a.StatusCode != 200 {
			t.Errorf("/v1/me in %s browser = %d %s", name, a.StatusCode, a.body)
		}
	}
	e.wantMetrics(3, 0)
}

func TestCallbackNonceMustMatch(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.idp.SetClaims(map[string]any{"sub": "u1", "email": "user@example.com", "email_verified": true, "nonce": "another-nonce"})
	b := e.browser()
	wantProblem(t, "callback with another nonce", b.get(b.start("")), 400, badNonce)
	if n := e.count("sessions"); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
	e.wantMetrics(0, 1)
}

func TestCallbackClaimsRefused(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.idp.SetClaims(map[string]any{"sub": "u1", "email": "user@example.com", "email_verified": false})
	b := e.browser()
	wantProblem(t, "callback with email_verified false", b.get(b.start("")), 401, "the ID token claims are not accepted")
	e.idp.SetClaims(map[string]any{"sub": "u1", "email": "user@example.com", "aud": "another-client"})
	wantProblem(t, "callback with an ID token for another client", b.get(b.start("")), 401, badToken)
	if n := e.count("sessions"); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
	e.wantMetrics(0, 2)
}

func TestCallbackReplay(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	a := b.get("/auth/login")
	state := loginState(t, a)
	cb := b.get(a.Header.Get("Location")).Header.Get("Location")
	if a := b.get(cb); a.StatusCode != http.StatusFound {
		t.Fatalf("first callback = %d %s", a.StatusCode, a.body)
	}
	// The browser dropped the login cookie; send it again by hand.
	again := e.browser()
	wantProblem(t, "the same callback again", again.get(cb, "Cookie", loginCookie(state)+"="+state), 400, badState)
	if n := e.count("sessions"); n != 1 {
		t.Errorf("sessions = %d, want 1", n)
	}
	e.wantMetrics(1, 1)
}

// TestReturnToStaysInside is Review Focus 2.
func TestReturnToStaysInside(t *testing.T) {
	e := newEnv(t, envOpts{})
	for in, want := range map[string]string{
		"/v1/me":               "/v1/me",
		"/v1/clusters?limit=5": "/v1/clusters?limit=5",
		"":                     "/",
		"//evil.example":       "/",
		"https://evil.example": "/",
		"/\\evil.example":      "/",
		"javascript:x":         "/",
		"/\t/evil.example":     "/",
		"/\n/evil.example":     "/",
		"evil.example":         "/",
		"%2F%2Fevil.example":   "/",
	} {
		if got := e.browser().loginOK(in).Header.Get("Location"); got != want {
			t.Errorf("return_to %q → Location %q, want %q", in, got, want)
		}
	}
}

func TestLoginProviderDown(t *testing.T) {
	e := newEnv(t, envOpts{down: true})
	b := e.browser()
	wantProblem(t, "login with the provider down", b.get("/auth/login"), 503, notReady)
	wantProblem(t, "callback with the provider down", b.get("/auth/callback?code=c&state=s", "Cookie", loginCookie("s")+"=s"), 503, notReady)
	if n := e.count("login_states"); n != 0 {
		t.Errorf("login_states = %d, want 0", n)
	}
	e.wantMetrics(0, 2)
	// It comes up: the login works with no restart.
	e.idp.SetDown(false)
	waitReady(t, e.flow.Provider)
	b.loginOK("")
	e.wantMetrics(1, 2)
}

// TestLoginFloodEvictsOldest: a flood of starts beyond the cap evicts the
// oldest pending logins, so the newest login still completes.
func TestLoginFloodEvictsOldest(t *testing.T) {
	e := newEnv(t, envOpts{})
	storetest.Exec(t, e.st, `INSERT INTO login_states (state_hash, nonce, verifier, return_to, expires_at)
		SELECT sha256(i::text::bytea), 'n', 'v', '/', now() + interval '10 minutes' FROM generate_series(1, 10000) AS i`)
	b := e.browser()
	cb := b.start("/v1/me")
	if n := e.count("login_states"); n != 10000 {
		t.Errorf("login_states = %d, want 10000 (the oldest evicted)", n)
	}
	if a := b.get(cb); a.StatusCode != http.StatusFound || a.Header.Get("Location") != "/v1/me" {
		t.Fatalf("callback = %d %q %s", a.StatusCode, a.Header.Get("Location"), a.body)
	}
	if a := b.get("/v1/me"); a.StatusCode != 200 {
		t.Errorf("/v1/me = %d %s", a.StatusCode, a.body)
	}
	e.wantMetrics(1, 0)
}

// TestLoginFloodDoesNotStallOthers: many parallel starts on a busy database
// do not hold every pool connection, so a session request still answers
// fast. Each insert takes 80 ms here: when the starts must go one at a time,
// 50 of them need 4 s, and the pool is full of starts that wait.
func TestLoginFloodDoesNotStallOthers(t *testing.T) {
	e := newEnv(t, envOpts{store: slowStore(t, 80*time.Millisecond)})
	b := e.browser()
	b.loginOK("")
	const n = 50
	codes := make(chan int, n)
	var wg sync.WaitGroup
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.Get(e.srv.URL + "/auth/login")
			if err != nil {
				codes <- 0
				return
			}
			resp.Body.Close()
			codes <- resp.StatusCode
		}()
	}
	time.Sleep(200 * time.Millisecond) // the starts use the pool now
	t0 := time.Now()
	a := b.get("/v1/me")
	took := time.Since(t0)
	wg.Wait()
	close(codes)
	if a.StatusCode != 200 {
		t.Errorf("/v1/me during the flood = %d %s", a.StatusCode, a.body)
	}
	if took > 2*time.Second {
		t.Errorf("/v1/me during the flood took %v, want under 2s", took)
	}
	for code := range codes {
		if code != http.StatusFound {
			t.Errorf("a start in the flood = %d, want 302", code)
		}
	}
}

// TestLoginStartStoreTimeout: Start gives the database a time limit (5 s,
// shorter here); a slower database is a 500, not a request that hangs.
func TestLoginStartStoreTimeout(t *testing.T) {
	defer login.SetStoreTimeout(200 * time.Millisecond)()
	e := newEnv(t, envOpts{store: slowStore(t, 2*time.Second)})
	t0 := time.Now()
	wantProblem(t, "login on a slow database", e.browser().get("/auth/login"), 500, "internal error")
	if took := time.Since(t0); took > time.Second {
		t.Errorf("login on a slow database took %v, want the 200ms limit", took)
	}
	e.wantMetrics(0, 1)
}

func TestCallbackProviderError(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	b.start("")
	a := b.get("/auth/callback?error=access_denied&error_description=" + url.QueryEscape("the user said no SECRET-DESC") + "&state=s")
	wantProblem(t, "callback with error=access_denied", a, 400, "the identity provider refused the login: access_denied")
	a = b.get("/auth/callback?error=" + url.QueryEscape("<script>alert(1)</script>") + "&state=s")
	wantProblem(t, "callback with an odd error code", a, 400, "the identity provider refused the login")
	if strings.Contains(e.logs.String(), "SECRET-DESC") || strings.Contains(e.logs.String(), "<script>") {
		t.Errorf("the log holds the provider's text:\n%s", e.logs)
	}
	if n := e.count("login_states"); n != 1 {
		t.Errorf("login_states = %d, want 1", n)
	}
	e.wantMetrics(0, 2)
}

func TestLogout(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	b.loginOK("")
	id := b.sessionID()
	wantProblem(t, "logout without X-CSRF-Token", b.do("POST", "/auth/logout"), 403, "missing or wrong X-CSRF-Token header")
	a := b.do("POST", "/auth/logout", "X-CSRF-Token", session.CSRFToken(id), "Origin", e.srv.URL)
	if a.StatusCode != http.StatusNoContent {
		t.Fatalf("logout = %d %s", a.StatusCode, a.body)
	}
	checkCookie(t, a.cookie("rm_session"), "rm_session", -1, false)
	if n := e.count("sessions"); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
	if a := b.get("/v1/me"); a.StatusCode != 401 {
		t.Errorf("/v1/me after logout = %d %s", a.StatusCode, a.body)
	}
	if a := e.browser().get("/v1/me", "Cookie", "rm_session="+id); a.StatusCode != 401 {
		t.Errorf("/v1/me with the old cookie = %d %s", a.StatusCode, a.body)
	}
	// A bearer caller has no session; logout still answers 204.
	if a := e.browser().do("POST", "/auth/logout", "Authorization", "Bearer admin-token"); a.StatusCode != http.StatusNoContent {
		t.Errorf("bearer logout = %d %s", a.StatusCode, a.body)
	}
	// With no login at all it is 401.
	if a := e.browser().do("POST", "/auth/logout"); a.StatusCode != 401 {
		t.Errorf("anonymous logout = %d %s", a.StatusCode, a.body)
	}
}

func TestLoginNotConfigured(t *testing.T) {
	e := newEnv(t, envOpts{noLogin: true})
	b := e.browser()
	const notConfigured = "login is not configured"
	wantProblem(t, "GET /auth/login", b.get("/auth/login"), 404, notConfigured)
	wantProblem(t, "GET /auth/callback", b.get("/auth/callback?code=c&state=s"), 404, notConfigured)
	wantProblem(t, "POST /auth/logout", b.do("POST", "/auth/logout", "Authorization", "Bearer admin-token"), 404, notConfigured)
}

// TestNoSecretsInLogs runs a login, a failed one and a replay, and looks
// for every secret of them in the log.
func TestNoSecretsInLogs(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	a := b.get("/auth/login?return_to=/v1/me")
	state := loginState(t, a)
	var nonce, verifier string
	if err := e.st.Pool().QueryRow(context.Background(), "SELECT nonce, verifier FROM login_states").Scan(&nonce, &verifier); err != nil {
		t.Fatal(err)
	}
	cb := b.get(a.Header.Get("Location")).Header.Get("Location")
	cbURL, _ := url.Parse(cb)
	code := cbURL.Query().Get("code")
	b.get(cb)
	b.get(cb, "Cookie", loginCookie(state)+"="+state) // replay
	other := e.browser().start("")
	otherURL, _ := url.Parse(other)
	e.browser().get(other, "Cookie", loginCookie(otherURL.Query().Get("state"))+"=wrong-state") // mismatch
	id := b.sessionID()
	secrets := map[string]string{"state": state, "nonce": nonce, "verifier": verifier, "code": code,
		"session id": id, "CSRF token": session.CSRFToken(id), "client secret": clientSecret}
	toks := e.tokens.tokens()
	if len(toks) != 2 {
		t.Fatalf("recorded %d tokens, want an id_token and an access_token", len(toks))
	}
	secrets["id token"], secrets["access token"] = toks[0], toks[1]
	logs := e.logs.String()
	for name, v := range secrets {
		if v == "" {
			t.Errorf("%s is empty", name)
			continue
		}
		if strings.Contains(logs, v) {
			t.Errorf("the log holds the %s", name)
		}
	}
	if !strings.Contains(logs, "msg=login subject=user:user@example.com") {
		t.Errorf("no success line:\n%s", logs)
	}
	if n := strings.Count(logs, `msg="login failed"`); n != 2 {
		t.Errorf("%d failure lines, want 2:\n%s", n, logs)
	}
	e.wantMetrics(1, 2)
}
