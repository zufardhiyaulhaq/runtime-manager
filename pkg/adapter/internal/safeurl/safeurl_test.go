package safeurl_test

import (
	"net/url"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/internal/safeurl"
)

func TestShown(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pw@hooks.example.com/a/b/?token=SECRET#frag": "https://hooks.example.com/a/b",
		"http://inv.example.com:8080":                              "http://inv.example.com:8080",
		"https://x.example.com/p%20q":                              "https://x.example.com/p%20q",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := safeurl.Shown(u); got != want {
			t.Errorf("Shown(%s) = %s, want %s", in, got, want)
		}
	}
}
