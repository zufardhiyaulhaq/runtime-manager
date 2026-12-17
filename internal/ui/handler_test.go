package ui

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

const wantCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

func testFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":         {Data: []byte(`<!doctype html><html><head><meta name="rm-config" content="__RM_CONFIG__"></head><body>app</body></html>`)},
		"assets/app-abc.js":  {Data: []byte("console.log(1)")},
		"assets/app-abc.css": {Data: []byte("body{}")},
	}
}

func get(t *testing.T, h http.Handler, method, path string) (*http.Response, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	res := rec.Result()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func TestUIHeaders(t *testing.T) {
	h := newHandler(Config{}, testFS())
	for _, p := range []string{"/", "/clusters/x", "/assets/app-abc.js", "/assets/missing.js"} {
		res, _ := get(t, h, "GET", p)
		if got := res.Header.Get("Content-Security-Policy"); got != wantCSP {
			t.Errorf("%s: CSP = %q", p, got)
		}
		if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: nosniff = %q", p, got)
		}
		if got := res.Header.Get("Referrer-Policy"); got != "same-origin" {
			t.Errorf("%s: referrer = %q", p, got)
		}
	}
	// A refused method carries the headers too.
	res, _ := get(t, h, "POST", "/")
	if res.StatusCode != http.StatusMethodNotAllowed || res.Header.Get("Content-Security-Policy") != wantCSP {
		t.Errorf("POST: %d, CSP %q", res.StatusCode, res.Header.Get("Content-Security-Policy"))
	}
}

func TestSPAFallback(t *testing.T) {
	h := newHandler(Config{}, testFS())
	for _, p := range []string{"/", "/clusters/x", "/admin/addons/a"} {
		res, body := get(t, h, "GET", p)
		if res.StatusCode != 200 || !strings.Contains(body, "<body>app</body>") {
			t.Errorf("%s: %d %q", p, res.StatusCode, body)
		}
		if got := res.Header.Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: Cache-Control = %q", p, got)
		}
		if got := res.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
			t.Errorf("%s: Content-Type = %q", p, got)
		}
	}
}

func TestAssetsCached(t *testing.T) {
	h := newHandler(Config{}, testFS())
	res, body := get(t, h, "GET", "/assets/app-abc.js")
	if res.StatusCode != 200 || body != "console.log(1)" {
		t.Fatalf("asset: %d %q", res.StatusCode, body)
	}
	if got := res.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := res.Header.Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Errorf("Content-Type = %q", got)
	}
	res, body = get(t, h, "GET", "/assets/missing-123.js")
	if res.StatusCode != 404 || strings.Contains(body, "app") {
		t.Errorf("missing asset: %d %q", res.StatusCode, body)
	}
	if res.Header.Get("Cache-Control") == "public, max-age=31536000, immutable" {
		t.Error("a 404 must not be cached as immutable")
	}
	// Path tricks stay inside the asset tree.
	res, _ = get(t, h, "GET", "/assets/../index.html")
	if strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
		t.Error("traversal served as an asset")
	}
}

var metaRe = regexp.MustCompile(`<meta name="rm-config" content="([^"]*)">`)

func TestConfigMetaEscapes(t *testing.T) {
	evil := `"><script>x</script>`
	h := newHandler(Config{Login: true, Version: evil}, testFS())
	_, body := get(t, h, "GET", "/")
	if strings.Contains(body, "<script>") || strings.Contains(body, "__RM_CONFIG__") {
		t.Fatalf("meta not escaped: %s", body)
	}
	m := metaRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no meta tag in %s", body)
	}
	var cfg struct {
		Login   bool   `json:"login"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(html.UnescapeString(m[1])), &cfg); err != nil || !cfg.Login || cfg.Version != evil {
		t.Errorf("config = %q (%v)", html.UnescapeString(m[1]), err)
	}

	for want, cfg := range map[string]Config{
		`{"login":true,"token_login":false,"version":"v1.2.3"}`:  {Login: true, Version: "v1.2.3"},
		`{"login":false,"token_login":true,"version":"v1.2.3"}`:  {TokenLogin: true, Version: "v1.2.3"},
		`{"login":false,"token_login":false,"version":"v1.2.3"}`: {Version: "v1.2.3"},
	} {
		_, body := get(t, newHandler(cfg, testFS()), "GET", "/x")
		m := metaRe.FindStringSubmatch(body)
		if m == nil || html.UnescapeString(m[1]) != want {
			t.Errorf("%+v: meta = %v, want %s", cfg, m, want)
		}
	}
}

func TestHeadHasNoBody(t *testing.T) {
	_, body := get(t, newHandler(Config{}, testFS()), "HEAD", "/")
	if body != "" {
		t.Errorf("HEAD body = %q", body)
	}
}
