package api_test

import (
	"strings"
	"testing"
)

// TestMe: with a bearer token /v1/me has only csrf_token, and it is null. The
// session case is in internal/login.
func TestMe(t *testing.T) {
	h := newHarness(t)
	r := h.do("GET", "/v1/me", nil)
	if r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"csrf_token":null}` || r.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("/v1/me = %d %s, Cache-Control %q", r.Code, r.Body, r.Header().Get("Cache-Control"))
	}
}
