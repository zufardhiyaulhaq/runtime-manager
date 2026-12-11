// Package safeurl turns a configured URL into text that is safe to put in an
// error or a log line.
package safeurl

import (
	"net/url"
	"strings"
)

// Shown returns scheme://host/path of u, with no trailing "/". It drops the
// user and password, the query and the fragment, because any of them can
// hold a token.
func Shown(u *url.URL) string {
	return strings.TrimRight((&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String(), "/")
}
