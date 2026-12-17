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

// SubjectPrefix starts the subject of every static token.
const SubjectPrefix = "token:"

// Principal is the caller that the token stands for.
func (t Token) Principal() adapter.Principal {
	return adapter.Principal{Subject: SubjectPrefix + t.Name, Groups: append([]string(nil), t.Groups...)}
}

// Authenticator checks "Authorization: Bearer <token>".
type Authenticator struct{ tokens []Token }

// New returns an Authenticator for tokens.
func New(tokens []Token) *Authenticator { return &Authenticator{tokens: tokens} }

func (a *Authenticator) Name() string { return "static-token" }

// Match finds the token with this value. It compares in constant time against
// every token. An empty value matches nothing.
func (a *Authenticator) Match(value string) (Token, bool) {
	var match *Token
	for i := range a.tokens {
		if subtle.ConstantTimeCompare([]byte(value), []byte(a.tokens[i].Token)) == 1 {
			match = &a.tokens[i]
		}
	}
	if match == nil || value == "" {
		return Token{}, false
	}
	return *match, true
}

// Authenticate reads the bearer token of the request.
func (a *Authenticator) Authenticate(r *http.Request) (adapter.Principal, bool, error) {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return adapter.Principal{}, false, nil
	}
	t, ok := a.Match(got)
	if !ok {
		return adapter.Principal{}, false, nil
	}
	return t.Principal(), true, nil
}
