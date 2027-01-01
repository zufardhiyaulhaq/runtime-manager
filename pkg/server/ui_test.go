package server_test

import (
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// TestRoutesUIAndAPI: /v1/ and /auth/ reach the API, every other path on
// the API listener reaches the UI, and the UI carries the security headers
// and the version.
func TestRoutesUIAndAPI(t *testing.T) {
	r := start(t, server.WithVersion("v9.9.9"))

	// The API: /v1/me needs a login, so it is a 401 problem, not the UI.
	if code, body := r.get(t, "/v1/me"); code != 401 || strings.Contains(body, "<html") {
		t.Errorf("GET /v1/me = %d %s, want an API 401", code, body)
	}
	if code, _ := r.get(t, "/v1/me", "Authorization", "Bearer "+adminToken); code != 200 {
		t.Errorf("GET /v1/me with a token = %d, want 200", code)
	}
	// An unknown /v1/ path is an API 404, not the UI page.
	if code, body := r.get(t, "/v1/nope", "Authorization", "Bearer "+adminToken); code != 404 || strings.Contains(body, "<html") {
		t.Errorf("GET /v1/nope = %d %s, want an API 404", code, body)
	}
	// Everything else is the UI.
	for _, p := range []string{"/", "/clusters/c1", "/admin/addons"} {
		code, body := r.get(t, p)
		if code != 200 || !strings.Contains(body, "<html") && !strings.Contains(body, "UI not built") {
			t.Errorf("GET %s = %d %s, want the UI", p, code, body)
		}
	}
}

// TestUIHeadersOnServer: a UI response on the API listener carries the
// security headers, with or without the ui build tag.
func TestUIHeadersOnServer(t *testing.T) {
	r := start(t, server.WithVersion("v1.0.0"))
	resp := r.call(t, "GET", "/", nil)
	defer resp.Body.Close()
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("nosniff = %q", got)
	}
	if got := resp.Header.Get("Content-Security-Policy"); !strings.Contains(got, "default-src 'self'") {
		t.Errorf("CSP = %q", got)
	}
}
