package validate

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// The URLs that runtime-manager stores are shown to every viewer and stay in
// the audit log, so none may hold a password. The errors here never hold the
// value.

// HTTPURL checks an http or https URL: the API server of a cluster, or ArgoCD.
func HTTPURL(s string) error {
	return checkURL(s, "must be an http or https URL with a host", "http", "https")
}

// ProxyURL checks the URL of a proxy: http, https or socks5.
func ProxyURL(s string) error {
	return checkURL(s, "must be an http, https or socks5 URL with a host", "http", "https", "socks5")
}

// Endpoint checks the URLs of a cluster endpoint that is new or changed. An
// empty proxyURL means no proxy. The error starts with the name of the field.
func Endpoint(server, proxyURL string) error {
	if err := HTTPURL(server); err != nil {
		return fmt.Errorf("server %w", err)
	}
	if proxyURL == "" {
		return nil
	}
	if err := ProxyURL(proxyURL); err != nil {
		return fmt.Errorf("proxy_url %w", err)
	}
	return nil
}

func checkURL(s, form string, schemes ...string) error {
	u, err := url.Parse(s)
	if err != nil || !slices.Contains(schemes, u.Scheme) || u.Hostname() == "" {
		return errors.New(form)
	}
	if u.User != nil {
		return errors.New("must not hold a user or a password: every viewer can read it")
	}
	// url.Parse drops an empty fragment, so look at the text.
	if strings.ContainsAny(s, "?#") {
		return errors.New("must not hold a query or a fragment")
	}
	return nil
}

// ShownURL returns the URL s as a message may show it: with no user, query or
// fragment, because an older build or ArgoCD itself can hold one with a
// password. A URL without them comes back as it is.
func ShownURL(s string) string {
	if !strings.ContainsAny(s, "@?#") {
		return s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "(not a valid URL)"
	}
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}
