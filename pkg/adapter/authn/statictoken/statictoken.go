// Package statictoken authenticates bearer tokens from the config file.
package statictoken

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Token is one configured token.
type Token struct {
	Name   string
	Token  string
	Groups []string
}

// Authenticator checks "Authorization: Bearer <token>".
type Authenticator struct{ tokens []Token }

// New returns an Authenticator for tokens.
func New(tokens []Token) *Authenticator { return &Authenticator{tokens: tokens} }

func (a *Authenticator) Name() string { return "static-token" }

// Authenticate compares in constant time against every token.
func (a *Authenticator) Authenticate(r *http.Request) (adapter.Principal, bool, error) {
	h := r.Header.Get("Authorization")
	got, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || got == "" {
		return adapter.Principal{}, false, nil
	}
	var match *Token
	for i := range a.tokens {
		if subtle.ConstantTimeCompare([]byte(got), []byte(a.tokens[i].Token)) == 1 {
			match = &a.tokens[i]
		}
	}
	if match == nil {
		return adapter.Principal{}, false, nil
	}
	return adapter.Principal{Subject: "token:" + match.Name, Groups: append([]string(nil), match.Groups...)}, true, nil
}
