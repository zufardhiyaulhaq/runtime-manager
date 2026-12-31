package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// catalogService answers with one good addon of each name, and the raw addons.
type catalogService struct {
	*httptest.Server
	mu   sync.Mutex
	good []string
	raw  []map[string]any
	code int
	hold chan struct{} // when set, an answer waits for it or for the caller to go
	auth []string
}

func newCatalogService(t *testing.T, good ...string) *catalogService {
	t.Helper()
	c := &catalogService{good: good, code: 200}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		hold, code := c.hold, c.code
		list := append([]map[string]any{}, c.raw...)
		for _, a := range c.good {
			list = append(list, map[string]any{"name": a, "target_namespace": a,
				"overlays": []any{map[string]any{"name": "prod", "selector": "env=prod", "values": map[string]any{}}},
				"versions": []any{map[string]any{"version": "1.0.0", "status": "default",
					"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": a, "target_revision": "1.0.0"}}}})
		}
		c.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		if code != 200 {
			http.Error(w, "you sent "+r.Header.Get("Authorization"), code)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"revision": "r1", "addons": list})
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *catalogService) calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.auth...)
}

func credentialRefs(t *testing.T, h *harness) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(t.Context(), `SELECT ref FROM credentials WHERE ref LIKE 'db://catalog-source/%' ORDER BY ref`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func count(t *testing.T, h *harness, sql string) (n int) {
	t.Helper()
	if err := h.store.Pool().QueryRow(t.Context(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (h *harness) wantCode(t *testing.T, r resp, code int, part string) {
	t.Helper()
	if r.Code != code || !strings.Contains(r.Body.String(), part) {
		t.Errorf("answer = %d %s, want %d with %q", r.Code, r.Body, code, part)
	}
}

const sources = "/v1/catalog-sources"

func gitSource(over map[string]any) map[string]any {
	b := map[string]any{"name": "platform", "type": "git", "url": "https://git.example.com/c.git"}
	for k, v := range over {
		b[k] = v
	}
	return b
}

func TestCatalogSourceRoles(t *testing.T) {
	h := newHarness(t)
	for _, token := range []string{"viewer-token", "ops-token", ""} {
		want := 403
		if token == "" {
			want = 401
		}
		for _, c := range [][2]string{{"POST", sources}, {"PATCH", sources + "/platform"}, {"DELETE", sources + "/platform"}, {"POST", sources + ":test"}} {
			if r := h.as(token, c[0], c[1], gitSource(nil), "If-Match", `"1"`); r.Code != want {
				t.Errorf("%q %s %s = %d, want %d", token, c[0], c[1], r.Code, want)
			}
		}
	}
	h.wantCode(t, h.do("POST", sources, gitSource(nil)), 201, "")
	h.wantCode(t, h.as("viewer-token", "GET", sources+"/platform", nil), 200, `"platform"`)
}

func TestCatalogSourceCreate(t *testing.T) {
	h := newHarness(t)
	storetest.Exec(t, h.store, `INSERT INTO sync_status (kind, name, error) VALUES ('catalog', 'platform', 'an old error of a source with this name')`)
	r := h.do("POST", sources, gitSource(map[string]any{"path": "/catalog/", "token": "s3cret-token"}))
	h.wantCode(t, r, 201, "")
	got := r.json(t)
	for k, want := range map[string]any{"name": "platform", "type": "git", "managed_in": "api", "url": "https://git.example.com/c.git", "branch": "main",
		"path": "catalog", "interval_seconds": 300.0, "has_token": true, "hidden": false, "error": "", "last_attempt_at": nil} {
		if !reflect.DeepEqual(got[k], want) {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
	if etag(r) != `"1"` {
		t.Errorf("ETag = %s", etag(r))
	}
	if refs := credentialRefs(t, h); len(refs) != 1 || !strings.HasPrefix(refs[0], "db://catalog-source/platform/token/") {
		t.Errorf("credential refs = %v", refs)
	}
	g := h.do("GET", sources+"/platform", nil)
	if g.Code != 200 || etag(g) != `"1"` || !reflect.DeepEqual(g.json(t), got) {
		t.Errorf("GET = %d %s %s", g.Code, etag(g), g.Body)
	}
	// The same name again: refused, and the new token is not left behind.
	h.wantCode(t, h.do("POST", sources, gitSource(map[string]any{"token": "other"})), 409, "")
	if refs := credentialRefs(t, h); len(refs) != 1 {
		t.Errorf("credential refs after a refused create = %v", refs)
	}
	if n := count(t, h, `SELECT count(*) FROM audit_log WHERE object_kind = 'catalog_source' AND action = 'create'`); n != 1 {
		t.Errorf("audit rows = %d, want 1", n)
	}
	h.wantCode(t, h.do("GET", sources+"/nope", nil), 404, "")
	c := h.do("GET", sources+"/git1", nil)
	if c.Code != 200 || etag(c) != "" || c.json(t)["managed_in"] != "config" {
		t.Errorf("GET of a config source = %d %q %s", c.Code, etag(c), c.Body)
	}
}

func TestCatalogSourceRefused(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		over map[string]any
		code int
		part string
	}{
		{map[string]any{"name": "Bad_Name"}, 422, "DNS label"},
		{map[string]any{"name": ""}, 422, "DNS label"},
		{map[string]any{"name": "builtin"}, 422, "reserved"},
		{map[string]any{"name": "inline"}, 422, "reserved"},
		{map[string]any{"name": "api"}, 422, "reserved"},
		{map[string]any{"name": "git1"}, 409, "set in the server config"},
		{map[string]any{"type": "private"}, 422, "type must be git or http"},
		{map[string]any{"url": "file:///etc"}, 422, "url must start with https://"},
		{map[string]any{"path": "a\x00b"}, 422, "control character"},
		{map[string]any{"token": "x\n"}, 422, "control character"},
		{map[string]any{"interval_seconds": 59}, 422, "interval_seconds must be 60 to 86400"},
		{map[string]any{"interval_seconds": 0}, 422, "interval_seconds must be 60 to 86400"},
		{map[string]any{"interval_seconds": 86401}, 422, "interval_seconds must be 60 to 86400"},
		{map[string]any{"has_token": true}, 400, "unknown field"},
	} {
		r := h.do("POST", sources, gitSource(tc.over))
		if r.Code != tc.code || !strings.Contains(r.Body.String(), tc.part) {
			t.Errorf("%v = %d %s, want %d with %q", tc.over, r.Code, r.Body, tc.code, tc.part)
		}
	}
	for _, s := range []int{60, 86400} {
		h.wantCode(t, h.do("POST", sources, gitSource(map[string]any{"name": fmt.Sprintf("s%d", s), "interval_seconds": s})), 201, "")
	}
	if refs := credentialRefs(t, h); len(refs) != 0 {
		t.Errorf("credential refs = %v, want none", refs)
	}
}

func TestCatalogSourcePatch(t *testing.T) {
	h := newHarness(t)
	h.wantCode(t, h.do("POST", sources, gitSource(map[string]any{"token": "one"})), 201, "")
	path := sources + "/platform"
	rv := 1
	patch := func(body map[string]any) map[string]any {
		t.Helper()
		r := h.do("PATCH", path, body, "If-Match", fmt.Sprintf(`"%d"`, rv))
		if r.Code != 200 {
			t.Fatalf("PATCH %v = %d %s", body, r.Code, r.Body)
		}
		rv++
		if etag(r) != fmt.Sprintf(`"%d"`, rv) {
			t.Errorf("ETag = %s, want %d", etag(r), rv)
		}
		return r.json(t)
	}
	token := func() string {
		t.Helper()
		row, err := h.store.GetCatalogSource(t.Context(), "platform")
		if err != nil {
			t.Fatal(err)
		}
		refs := credentialRefs(t, h)
		if row.TokenRef == "" {
			if len(refs) != 0 {
				t.Errorf("a token is left behind: %v", refs)
			}
			return ""
		}
		if len(refs) != 1 || refs[0] != row.TokenRef {
			t.Errorf("refs = %v, want only %s", refs, row.TokenRef)
		}
		v, err := h.creds.Get(t.Context(), row.TokenRef)
		if err != nil {
			t.Fatal(err)
		}
		return string(v)
	}

	h.wantCode(t, h.do("PATCH", path, map[string]any{"path": "x"}), 428, "")
	h.wantCode(t, h.do("PATCH", path, map[string]any{"path": "x"}, "If-Match", `"7"`), 412, "")
	for _, b := range []map[string]any{{"name": "other"}, {"type": "http"}, {"url": "file:///etc"}, {"interval_seconds": 5}, {"path": "../x"}, {"token": "a\n"}} {
		h.wantCode(t, h.do("PATCH", path, b, "If-Match", `"1"`), 422, "")
	}

	if got := patch(map[string]any{"path": "folder", "branch": "dev", "interval_seconds": 60}); got["path"] != "folder" || got["branch"] != "dev" || got["interval_seconds"] != 60.0 || got["has_token"] != true {
		t.Errorf("after a new folder: %v", got)
	}
	if token() != "one" {
		t.Error("a new folder must keep the token")
	}
	// The same URL in another spelling is no new URL.
	patch(map[string]any{"url": "https://git.example.com/c.git/"})
	if token() != "one" {
		t.Error("a '/' at the end of the URL removed the token")
	}
	patch(map[string]any{"token": "two"})
	if token() != "two" {
		t.Error("the new token is not stored")
	}
	if got := patch(map[string]any{"url": "https://evil.example.com/c.git"}); got["has_token"] != false || token() != "" {
		t.Errorf("a new URL kept the token: %v", got)
	}
	patch(map[string]any{"url": "https://git.example.com/c.git", "token": "three"})
	if token() != "three" {
		t.Error("a new URL with a token must store the token")
	}
	if got := patch(map[string]any{"token": ""}); got["has_token"] != false || token() != "" {
		t.Errorf("an empty token must remove the stored one: %v", got)
	}
}

func TestCatalogSourceDelete(t *testing.T) {
	h := newHarness(t)
	h.wantCode(t, h.do("POST", sources, gitSource(map[string]any{"token": "one"})), 201, "")
	seedGitAddon(t, h, "web", "platform")
	storetest.Exec(t, h.store, `INSERT INTO sync_status (kind, name, revision) VALUES ('catalog', 'platform', 'r1'), ('catalog', 'git1', 'r1')`)
	path := sources + "/platform"
	h.wantCode(t, h.do("DELETE", path, nil), 428, "")
	h.wantCode(t, h.do("DELETE", path, nil, "If-Match", `"9"`), 412, "")
	h.wantCode(t, h.do("DELETE", path, nil, "If-Match", `"1"`), 204, "")
	h.wantCode(t, h.do("GET", path, nil), 404, "")
	if refs := credentialRefs(t, h); len(refs) != 0 {
		t.Errorf("credential refs = %v, want none", refs)
	}
	if n := count(t, h, `SELECT count(*) FROM sync_status WHERE name = 'platform'`); n != 0 {
		t.Errorf("status rows = %d, want 0", n)
	}
	// The addon stays, and the API may change it now.
	g := h.do("GET", "/v1/addons/web", nil)
	if g.Code != 200 {
		t.Fatalf("the addon is gone: %d", g.Code)
	}
	h.wantCode(t, h.do("PATCH", "/v1/addons/web", map[string]any{"category": "x"}, "If-Match", etag(g)), 200, `"source":"api"`)
}

// A config source is read only, and a source of the API with its name can only be
// deleted. That delete leaves the config source and its status alone.
func TestCatalogSourceOfTheConfig(t *testing.T) {
	h := newHarness(t)
	const msg = "source git1 is set in the server config; change it there"
	h.wantCode(t, h.do("PATCH", sources+"/git1", map[string]any{"path": "x"}), 409, msg)
	h.wantCode(t, h.do("DELETE", sources+"/git1", nil), 409, msg)
	storetest.Exec(t, h.store, `INSERT INTO sync_status (kind, name, revision) VALUES ('catalog', 'git1', 'r1')`)
	if err := h.store.InTx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.CreateCatalogSource(store.CatalogSource{Name: "git1", Type: "git", URL: "https://git.example.com/c.git", IntervalSeconds: 300})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	g := h.do("GET", sources+"/git1", nil)
	if g.Code != 200 || etag(g) != `"1"` || g.json(t)["hidden"] != true || g.json(t)["revision"] != "" {
		t.Errorf("GET of a hidden source = %d %q %s", g.Code, etag(g), g.Body)
	}
	h.wantCode(t, h.do("PATCH", sources+"/git1", map[string]any{"path": "x"}, "If-Match", `"1"`), 409, msg)
	h.wantCode(t, h.do("DELETE", sources+"/git1", nil, "If-Match", `"1"`), 204, "")
	g = h.do("GET", sources+"/git1", nil)
	if g.json(t)["managed_in"] != "config" || g.json(t)["revision"] != "r1" {
		t.Errorf("the config source = %s", g.Body)
	}
}

func TestCatalogSourceTest(t *testing.T) {
	h := newHarness(t)
	svc := newCatalogService(t, "web", "db", "mine", "left", "system-namespaces")
	svc.raw = []map[string]any{{"name": "broken", "target_namespace": "x", "nope": 1, "versions": []any{}, "overlays": []any{}}}
	seedGitAddon(t, h, "web", "api")
	seedGitAddon(t, h, "db", "git1")
	seedGitAddon(t, h, "mine", "platform")
	seedGitAddon(t, h, "gone", "platform")
	seedGitAddon(t, h, "left", "a-source-that-is-gone")
	before := count(t, h, `SELECT count(*) FROM audit_log`)
	body := map[string]any{"name": "platform", "type": "http", "url": svc.URL, "token": "s3cret-token"}
	r := h.do("POST", sources+":test", body)
	h.wantCode(t, r, 200, "")
	var got struct {
		Revision string
		Gone     []string
		Addons   []struct {
			Name, Error        string
			Versions, Overlays int
		}
	}
	if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, a := range got.Addons {
		e := a.Error
		if a.Name == "broken" && strings.Contains(e, "nope") {
			e = "names the field"
		}
		if a.Name == "system-namespaces" && strings.Contains(e, "is built in") {
			e = "is built in"
		}
		lines = append(lines, fmt.Sprintf("%s %d %d %s", a.Name, a.Versions, a.Overlays, e))
	}
	want := []string{"broken 0 0 names the field", "db 1 1 owned by git1", "left 1 1 ", "mine 1 1 ", "system-namespaces 0 0 is built in", "web 1 1 owned by api"}
	if got.Revision != "r1" || !reflect.DeepEqual(lines, want) || !reflect.DeepEqual(got.Gone, []string{"gone"}) {
		t.Errorf("test = %q gone %v, want %q", lines, got.Gone, want)
	}
	if c := svc.calls(); len(c) != 1 || c[0] != "Bearer s3cret-token" {
		t.Errorf("calls = %d", len(c))
	}
	// Nothing is saved: no source, no token, no audit row, no version change.
	if n := count(t, h, `SELECT count(*) FROM catalog_sources`) + len(credentialRefs(t, h)) + count(t, h, `SELECT count(*) FROM audit_log`) - before +
		count(t, h, `SELECT count(*) FROM addon_versions WHERE status = 'missing'`) + count(t, h, `SELECT count(*) FROM sync_status`); n != 0 {
		t.Errorf("a test wrote %d rows", n)
	}
	// A new source has no name yet.
	delete(body, "name")
	h.wantCode(t, h.do("POST", sources+":test", body), 200, `"gone":[]`)

	h.wantCode(t, h.do("POST", sources+":test", map[string]any{"type": "git", "url": "file:///etc"}), 422, "https://")
	svc.mu.Lock()
	svc.code = 401
	svc.mu.Unlock()
	r = h.do("POST", sources+":test", body)
	h.wantCode(t, r, 422, `"detail":"GET `+svc.URL+`/catalog: the service answered 401`)
	if strings.Contains(r.Body.String(), "s3cret") {
		t.Errorf("the answer holds the token: %s", r.Body)
	}
}

// The stored token goes only to the URL it was stored for.
func TestCatalogSourceTestUsesTheStoredToken(t *testing.T) {
	h := newHarness(t)
	svc, other := newCatalogService(t, "web"), newCatalogService(t, "web")
	h.wantCode(t, h.do("POST", sources, map[string]any{"name": "platform", "type": "http", "url": svc.URL, "token": "s3cret-token"}), 201, "")
	test := func(url string, over map[string]any) {
		t.Helper()
		b := map[string]any{"name": "platform", "type": "http", "url": url}
		for k, v := range over {
			b[k] = v
		}
		h.wantCode(t, h.do("POST", sources+":test", b), 200, "")
	}
	test(svc.URL, nil)
	test(svc.URL+"/", nil)
	test(svc.URL, map[string]any{"token": ""})
	test(svc.URL, map[string]any{"token": "new"})
	test(other.URL, nil)
	if got, want := svc.calls(), []string{"Bearer s3cret-token", "Bearer s3cret-token", "", "Bearer new"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the service got %q, want %q", got, want)
	}
	if got := other.calls(); !reflect.DeepEqual(got, []string{""}) {
		t.Error("the stored token went to another URL")
	}
}

func TestCatalogSourceTestOneAtATime(t *testing.T) {
	h := newHarness(t)
	svc := newCatalogService(t, "web")
	svc.hold = make(chan struct{})
	body := map[string]any{"type": "http", "url": svc.URL}
	raw, _ := json.Marshal(body)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequestWithContext(ctx, "POST", sources+":test", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer admin-token")
		h.h.ServeHTTP(httptest.NewRecorder(), req)
	}()
	eventually(t, 5*time.Second, "the first test to run", func() bool { return len(svc.calls()) == 1 })
	r := h.do("POST", sources+":test", body)
	h.wantCode(t, r, 429, "another test runs now")
	if len(svc.calls()) != 1 {
		t.Error("the second test read the source")
	}
	// The caller goes away: its read stops, and the next test may run.
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the test did not stop with its caller")
	}
	svc.mu.Lock()
	svc.hold = nil
	svc.mu.Unlock()
	h.wantCode(t, h.do("POST", sources+":test", body), 200, "")
}

func TestCatalogSourceTokenStaysSecret(t *testing.T) {
	const secret = "s3cret-token"
	h := newHarness(t)
	svc := newCatalogService(t, "web")
	svc.code = 403 // its body repeats the token
	src := map[string]any{"name": "platform", "type": "http", "url": svc.URL, "token": secret}
	var seen []string
	keep := func(r resp) resp { seen = append(seen, r.Body.String(), fmt.Sprint(r.Header())); return r }
	keep(h.do("POST", sources+":test", src))
	keep(h.do("POST", sources, src))
	if err := h.catSync.Sync(t.Context(), "platform", true); err == nil {
		t.Error("the sync worked")
	} else {
		seen = append(seen, err.Error())
	}
	keep(h.do("PATCH", sources+"/platform", map[string]any{"token": secret + "-2"}, "If-Match", `"1"`))
	keep(h.do("PATCH", sources+"/platform", map[string]any{"token": secret + "\n"}, "If-Match", `"2"`))
	keep(h.do("PATCH", sources+"/platform", map[string]any{"token": []string{secret}}, "If-Match", `"2"`))
	keep(h.do("GET", sources, nil))
	keep(h.do("DELETE", sources+"/platform", nil, "If-Match", `"2"`))
	for _, q := range []string{`SELECT coalesce(string_agg(a::text, ' '), '') FROM audit_log a`, `SELECT coalesce(string_agg(e::text, ' '), '') FROM events e`,
		`SELECT coalesce(string_agg(s::text, ' '), '') FROM sync_status s`, `SELECT coalesce(string_agg(c::text, ' '), '') FROM catalog_sources c`} {
		var s string
		if err := h.store.Pool().QueryRow(t.Context(), q).Scan(&s); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, s)
	}
	seen = append(seen, h.logs.String())
	if n := count(t, h, `SELECT count(*) FROM audit_log WHERE object_kind = 'catalog_source'`); n != 3 {
		t.Errorf("audit rows = %d, want 3 (create, update, delete), so this test proves nothing", n)
	}
	for i, s := range seen {
		if strings.Contains(s, "s3cret") {
			t.Errorf("text %d holds the token: %s", i, s)
		}
	}
}

// A source that is deleted and made again is another source: the ETag of the old
// one must not work, or a token that was typed for the old URL goes to the new one.
func TestCatalogSourceMadeAgainHasAnotherETag(t *testing.T) {
	h := newHarness(t)
	one, two := newCatalogService(t, "web"), newCatalogService(t, "web")
	src := map[string]any{"name": "platform", "type": "http", "url": one.URL}
	h.wantCode(t, h.do("POST", sources, src), 201, "")
	path := sources + "/platform"
	old := etag(h.do("GET", path, nil))
	h.wantCode(t, h.do("DELETE", path, nil, "If-Match", old), 204, "")
	src["url"] = two.URL
	h.wantCode(t, h.do("POST", sources, src), 201, "")
	h.wantCode(t, h.do("PATCH", path, map[string]any{"token": "for-one"}, "If-Match", old), 412, "")
	h.wantCode(t, h.do("DELETE", path, nil, "If-Match", old), 412, "")
	if err := h.catSync.Sync(t.Context(), "platform", true); err != nil {
		t.Fatal(err)
	}
	if got := two.calls(); !reflect.DeepEqual(got, []string{""}) {
		t.Errorf("the new URL got %q, want no token", got)
	}
}

// The call needs no login, so a name that no source can have must not reach the
// database, which would answer with an error.
func TestCatalogSyncOfABadName(t *testing.T) {
	h := newHarness(t)
	for _, n := range []string{"a%00", "%ff", "Bad_Name"} {
		h.wantCode(t, h.as("", "POST", sources+"/"+n+":sync", nil), 404, "")
	}
}

// A write that is saved answers 200, also when the last sync result cannot be read.
func TestCatalogSourceSavedWithNoStatus(t *testing.T) {
	h := newHarness(t)
	h.wantCode(t, h.do("POST", sources, gitSource(nil)), 201, "")
	storetest.Exec(t, h.store, `ALTER TABLE sync_status RENAME TO away`)
	h.wantCode(t, h.do("PATCH", sources+"/platform", map[string]any{"path": "x"}, "If-Match", `"1"`), 200, `"path":"x"`)
	h.wantCode(t, h.do("GET", sources+"/platform", nil), 500, "")
}
