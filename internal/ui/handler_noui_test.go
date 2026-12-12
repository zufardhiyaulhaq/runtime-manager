//go:build !ui

package ui

import (
	"strings"
	"testing"
)

func TestNoUIPlaceholder(t *testing.T) {
	h := Handler(Config{})
	for _, p := range []string{"/", "/clusters/x", "/assets/app.js"} {
		res, body := get(t, h, "GET", p)
		if !strings.Contains(body, "UI not built: run make web") {
			t.Errorf("%s: body = %q", p, body)
		}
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
}
