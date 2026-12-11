package conformance

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// fakeAuth is a configurable Authenticator for the self-tests.
type fakeAuth struct {
	name string
	fn   func(r *http.Request) (adapter.Principal, bool, error)
}

func (a fakeAuth) Name() string { return a.name }
func (a fakeAuth) Authenticate(r *http.Request) (adapter.Principal, bool, error) {
	return a.fn(r)
}

func req(h string) func() *http.Request {
	return func() *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		if h != "" {
			r.Header.Set("Authorization", h)
		}
		return r
	}
}

var authFix = AuthFixture{Valid: req("Bearer good"), Anonymous: req(""), Invalid: req("Bearer bad"), Subject: "user:a"}

// goodAuth accepts only "Bearer good".
func goodAuth() fakeAuth {
	return fakeAuth{name: "fake", fn: func(r *http.Request) (adapter.Principal, bool, error) {
		if r.Header.Get("Authorization") == "Bearer good" {
			return adapter.Principal{Subject: "user:a"}, true, nil
		}
		return adapter.Principal{}, false, nil
	}}
}

func TestAuthChecksPassOnGoodAdapter(t *testing.T) {
	a := goodAuth()
	for name, err := range map[string]error{
		"name": checkAuthName(a), "valid": checkAuthValid(a, authFix),
		"anonymous": checkAuthAnonymous(a, authFix), "invalid": checkAuthInvalid(a, authFix),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAuthChecksCatchBrokenAdapters(t *testing.T) {
	ok := func(sub string) func(*http.Request) (adapter.Principal, bool, error) {
		return func(*http.Request) (adapter.Principal, bool, error) {
			return adapter.Principal{Subject: sub}, true, nil
		}
	}
	errFn := func(*http.Request) (adapter.Principal, bool, error) {
		return adapter.Principal{}, false, http.ErrNoCookie
	}
	cases := []struct {
		name  string
		a     adapter.Authenticator
		check func(adapter.Authenticator, AuthFixture) error
	}{
		{"empty name", fakeAuth{name: "", fn: goodAuth().fn}, func(a adapter.Authenticator, _ AuthFixture) error { return checkAuthName(a) }},
		{"accepts invalid", fakeAuth{name: "x", fn: ok("user:a")}, checkAuthInvalid},
		{"accepts anonymous", fakeAuth{name: "x", fn: ok("user:a")}, checkAuthAnonymous},
		{"anonymous is an error", fakeAuth{name: "x", fn: errFn}, checkAuthAnonymous},
		{"valid refused", fakeAuth{name: "x", fn: errFn}, checkAuthValid},
		{"wrong subject", fakeAuth{name: "x", fn: ok("user:other")}, checkAuthValid},
	}
	for _, c := range cases {
		if err := c.check(c.a, authFix); err == nil {
			t.Errorf("%s: check returned no error", c.name)
		}
	}
}

func TestAuthenticatorSuiteRunsOnGoodAdapter(t *testing.T) {
	Authenticator(t, goodAuth(), authFix)
}
