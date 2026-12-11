package statictoken

import (
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStaticTokenMatch(t *testing.T) {
	a := New([]Token{{Name: "ci", Token: "s3cret", Groups: []string{"admins"}}})
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer s3cret")
	p, ok, err := a.Authenticate(r)
	if err != nil || !ok || p.Subject != "token:ci" || p.Groups[0] != "admins" {
		t.Fatalf("p=%+v ok=%v err=%v", p, ok, err)
	}
	r.Header.Set("Authorization", "Bearer wrong")
	if _, ok, err := a.Authenticate(r); ok || err != nil {
		t.Errorf("wrong token: ok=%v err=%v", ok, err)
	}
	r.Header.Del("Authorization")
	if _, ok, _ := a.Authenticate(r); ok {
		t.Error("no header matched")
	}
}

func TestStaticTokenConformance(t *testing.T) {
	a := New([]Token{{Name: "ci", Token: "s3cret"}})
	req := func(h string) func() *http.Request {
		return func() *http.Request {
			r := httptest.NewRequest("GET", "/", nil)
			if h != "" {
				r.Header.Set("Authorization", h)
			}
			return r
		}
	}
	conformance.Authenticator(t, a, conformance.AuthFixture{
		Valid: req("Bearer s3cret"), Anonymous: req(""), Invalid: req("Bearer wrong"), Subject: "token:ci",
	})
}
