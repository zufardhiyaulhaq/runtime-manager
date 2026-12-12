package oidc

import (
	"fmt"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Claims names the token claims that hold the subject and the groups. An
// empty name means the default: "email" and "groups".
type Claims struct {
	Subject, Groups string
}

// Principal builds the principal from verified token claims. The subject is
// "user:" + the subject claim, which must be a non-empty string; there is no
// fallback to "sub". When the subject claim is "email", email_verified false
// fails (absent is accepted). The groups claim is an array of strings, or
// absent (or null) for no groups; any other type fails. Errors name the
// claim, never its value.
func Principal(claims map[string]any, names Claims) (adapter.Principal, error) {
	sn, gn := names.Subject, names.Groups
	if sn == "" {
		sn = "email"
	}
	if gn == "" {
		gn = "groups"
	}
	s, ok := claims[sn].(string)
	if !ok || strings.TrimSpace(s) == "" {
		return adapter.Principal{}, fmt.Errorf("claim %q is missing or is not a string", sn)
	}
	if sn == "email" {
		if v, ok := claims["email_verified"]; ok && (v == false || v == "false") {
			return adapter.Principal{}, fmt.Errorf("claim %q is false", "email_verified")
		}
	}
	var groups []string
	switch g := claims[gn].(type) {
	case nil:
	case []any:
		groups = make([]string, 0, len(g))
		for _, v := range g {
			s, ok := v.(string)
			if !ok {
				return adapter.Principal{}, fmt.Errorf("claim %q must be an array of strings", gn)
			}
			groups = append(groups, s)
		}
	default:
		return adapter.Principal{}, fmt.Errorf("claim %q must be an array of strings", gn)
	}
	return adapter.Principal{Subject: "user:" + s, Groups: groups}, nil
}
