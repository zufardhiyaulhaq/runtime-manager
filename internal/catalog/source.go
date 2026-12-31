package catalog

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	catgit "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/git"
	cathttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/http"
)

// Spec describes a catalog source of a built-in type.
type Spec struct {
	Name string
	// Type is git or http.
	Type string
	URL  string
	// Branch and Path are for git only.
	Branch string
	Path   string
	Token  string
}

// Build makes the source of a spec. It does not reach the source. Its errors
// never hold the token or the URL.
func Build(s Spec) (adapter.CatalogSource, error) {
	switch s.Type {
	case "git":
		return catgit.New(catgit.Options{Name: s.Name, URL: s.URL, Branch: s.Branch, Path: s.Path, Token: s.Token})
	case "http":
		return cathttp.New(cathttp.Options{Name: s.Name, URL: s.URL, Token: s.Token})
	}
	return nil, fmt.Errorf("catalog source %q: type must be git or http", s.Name)
}

// Check applies the rules for a source that comes from the API, and cleans
// it: a "/" at the end of the URL and around the path goes away, and the
// branch of a git source is main when it is empty. It does not check the
// name. It is stricter than the config: a user of the API may not make the
// server read its own disk, so file:// is refused. The error is for that
// user, and never holds the token or the URL.
func (s *Spec) Check() error {
	if s.Type != "git" && s.Type != "http" {
		return errors.New("type must be git or http")
	}
	if s.URL == "" {
		return errors.New("url is required")
	}
	u, err := url.Parse(s.URL)
	switch {
	case s.Type == "git" && (err != nil || u.Scheme != "https"):
		return errors.New("url must start with https:// (file, ssh and http are not supported)")
	case s.Type == "http" && (err != nil || (u.Scheme != "http" && u.Scheme != "https")):
		return errors.New("url must start with http:// or https://")
	case u.Hostname() == "":
		return errors.New("url needs a host")
	case u.User != nil:
		return errors.New("url must not hold a user or password; use the token field")
	case s.Type == "http" && (s.Branch != "" || s.Path != ""):
		return errors.New("branch and path are only for type git")
	case hasControl(s.Path):
		return errors.New("path holds a control character")
	case hasControl(s.Token):
		return errors.New("token holds a control character, such as a newline at its end")
	}
	s.URL = strings.TrimRight(s.URL, "/")
	if s.Type == "git" {
		if s.Path, err = catgit.CleanPath(s.Path); err != nil {
			return err
		}
		if s.Branch == "" {
			s.Branch = "main"
		}
	}
	// The source has the rest of the rules.
	if _, err := Build(*s); err != nil {
		return errors.New(noPrefix(err))
	}
	return nil
}

// noPrefix is the text of an error of a source without its start, the type and
// the name of the source, which the user knows.
func noPrefix(err error) string {
	if _, msg, ok := strings.Cut(err.Error(), ": "); ok {
		return msg
	}
	return err.Error()
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}
