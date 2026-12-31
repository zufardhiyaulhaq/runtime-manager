package catalog_test

import (
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
)

func TestSpecCheck(t *testing.T) {
	const host = "git.example.com"
	for name, tc := range map[string]struct {
		in   catalog.Spec
		want string // a part of the error; "" means that the spec is good
	}{
		"git":                 {catalog.Spec{Type: "git", URL: "https://" + host + "/c.git"}, ""},
		"http":                {catalog.Spec{Type: "http", URL: "http://" + host + "/api"}, ""},
		"unknown type":        {catalog.Spec{Type: "x", URL: "https://" + host}, "type must be git or http"},
		"no type":             {catalog.Spec{URL: "https://" + host}, "type must be git or http"},
		"no url":              {catalog.Spec{Type: "git"}, "url is required"},
		"file":                {catalog.Spec{Type: "git", URL: "file:///srv/" + host}, "url must start with https://"},
		"file in capitals":    {catalog.Spec{Type: "git", URL: "FILE:///srv/" + host}, "url must start with https://"},
		"ssh":                 {catalog.Spec{Type: "git", URL: "ssh://git@" + host + "/c.git"}, "url must start with https://"},
		"git over http":       {catalog.Spec{Type: "git", URL: "http://" + host + "/c.git"}, "url must start with https://"},
		"http over file":      {catalog.Spec{Type: "http", URL: "file:///srv/" + host}, "url must start with http:// or https://"},
		"no host":             {catalog.Spec{Type: "git", URL: "https:///c.git"}, "host"},
		"user in url":         {catalog.Spec{Type: "git", URL: "https://me:pw@" + host + "/c.git"}, "url must not hold a user or password; use the token field"},
		"user in http url":    {catalog.Spec{Type: "http", URL: "https://me:pw@" + host}, "url must not hold a user or password; use the token field"},
		"query":               {catalog.Spec{Type: "git", URL: "https://" + host + "/c.git?a=b"}, "query"},
		"http query":          {catalog.Spec{Type: "http", URL: "https://" + host + "/?a=b"}, "query"},
		"branch with http":    {catalog.Spec{Type: "http", URL: "https://" + host, Branch: "main"}, "branch and path are only for type git"},
		"path with http":      {catalog.Spec{Type: "http", URL: "https://" + host, Path: "a"}, "branch and path are only for type git"},
		"bad branch":          {catalog.Spec{Type: "git", URL: "https://" + host, Branch: "a..b"}, "branch"},
		"dots in path":        {catalog.Spec{Type: "git", URL: "https://" + host, Path: "a/../b"}, "path must be a folder"},
		"NUL in path":         {catalog.Spec{Type: "git", URL: "https://" + host, Path: "a\x00b"}, "path holds a control character"},
		"newline in token":    {catalog.Spec{Type: "git", URL: "https://" + host, Token: "s3cret-token\n"}, "token holds a control character"},
		"newline, http token": {catalog.Spec{Type: "http", URL: "https://" + host, Token: "s3cret-token\n"}, "token holds a control character"},
	} {
		t.Run(name, func(t *testing.T) {
			s := tc.in
			s.Name = "platform"
			err := s.Check()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Check = %v, want no error", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Check = %v, want an error with %q", err, tc.want)
			}
			for _, bad := range []string{host, "s3cret", "me:pw", "token_env", "config"} {
				if strings.Contains(err.Error(), bad) {
					t.Errorf("the error holds %q: %v", bad, err)
				}
			}
		})
	}
}

func TestSpecCheckCleans(t *testing.T) {
	s := catalog.Spec{Name: "p", Type: "git", URL: "https://git.example.com/c.git/", Path: "/catalog/"}
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if s.Branch != "main" || s.Path != "catalog" || s.URL != "https://git.example.com/c.git" {
		t.Errorf("cleaned = %+v", s)
	}
	h := catalog.Spec{Name: "p", Type: "http", URL: "https://c.example.com/api//"}
	if err := h.Check(); err != nil {
		t.Fatal(err)
	}
	if h.Branch != "" || h.URL != "https://c.example.com/api" {
		t.Errorf("cleaned = %+v", h)
	}
}

func TestBuild(t *testing.T) {
	for _, s := range []catalog.Spec{
		{Name: "a", Type: "git", URL: "file:///srv/catalog"}, // the config may use file://
		{Name: "a", Type: "http", URL: "https://c.example.com"},
	} {
		src, err := catalog.Build(s)
		if err != nil || src.Name() != "a" {
			t.Errorf("Build(%+v) = %v, %v", s, src, err)
		}
	}
	if _, err := catalog.Build(catalog.Spec{Name: "a", Type: "x", URL: "https://c.example.com"}); err == nil {
		t.Error("Build made a source of an unknown type")
	}
}
