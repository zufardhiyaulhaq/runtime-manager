//go:build ui

package ui

import (
	"regexp"
	"strings"
	"testing"
)

// TestEmbeddedBuild checks the real built files: the page has its config and
// every script and style it names is served as a cached asset.
func TestEmbeddedBuild(t *testing.T) {
	h := Handler(Config{Login: true, Version: "v1.0.0"})
	res, body := get(t, h, "GET", "/clusters/c1")
	if res.StatusCode != 200 || strings.Contains(body, placeholder) || !strings.Contains(body, `&#34;version&#34;:&#34;v1.0.0&#34;`) {
		t.Fatalf("index: %d %s", res.StatusCode, body)
	}
	refs := regexp.MustCompile(`(?:src|href)="(/assets/[^"]+)"`).FindAllStringSubmatch(body, -1)
	if len(refs) == 0 {
		t.Fatal("index names no asset")
	}
	for _, m := range refs {
		res, _ := get(t, h, "GET", m[1])
		if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
			t.Errorf("%s: %d %q", m[1], res.StatusCode, res.Header.Get("Cache-Control"))
		}
	}
}
