package inventory

import (
	"errors"
	"net/url"
	"strings"

	invhttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/inventory/http"
)

// Spec describes an http inventory of the API.
type Spec struct {
	Name, URL, Token string
}

// Build makes the inventory of a spec. It does not reach the service.
func (s Spec) Build() (*invhttp.Inventory, error) {
	return invhttp.New(invhttp.Options{Name: s.Name, URL: s.URL, Token: s.Token})
}

// Check applies the rules for an inventory that comes from the API, and removes a
// "/" at the end of the URL. It does not check the name. It is stricter than the
// config, because every viewer can read the URL. The error is for the user, and
// never holds the token or the URL.
func (s *Spec) Check() error {
	if s.URL == "" {
		return errors.New("url is required")
	}
	u, err := url.Parse(s.URL)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https"):
		return errors.New("url must start with http:// or https://")
	case u.Hostname() == "":
		return errors.New("url needs a host")
	case u.User != nil:
		return errors.New("url must not hold a user or password; use the token field")
	case strings.ContainsAny(s.URL, "?#"):
		return errors.New("url must not hold a query or a fragment")
	case strings.ContainsFunc(s.Token, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return errors.New("token holds a control character, such as a newline at its end")
	}
	s.URL = strings.TrimRight(s.URL, "/")
	if _, err := s.Build(); err != nil {
		return errors.New(noPrefix(err))
	}
	return nil
}

// noPrefix is the text of an error of the http inventory without its start, the
// type and the name, which the user knows.
func noPrefix(err error) string {
	if _, msg, ok := strings.Cut(err.Error(), ": "); ok && strings.HasPrefix(err.Error(), "inventory http ") {
		return msg
	}
	return err.Error()
}

// shownURL is a URL of the config without a login or a query. Every viewer can read
// it.
func shownURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment = nil, "", false, ""
	return u.String()
}
