package oidc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/fakeidp"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

// readyIDP starts a fake provider and a Provider that has done discovery.
func readyIDP(t *testing.T) (*fakeidp.IDP, *Provider) {
	t.Helper()
	idp := fakeidp.New(t, "rm")
	p := NewProvider(ProviderOptions{Issuer: idp.Issuer(), Logger: discard})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p.Run(ctx)
	if !p.Ready() {
		t.Fatal("provider is not ready")
	}
	return idp, p
}

// claimsFor returns good claims for our issuer and audience "rm". mod
// changes them.
func claimsFor(idp *fakeidp.IDP, mod func(map[string]any)) map[string]any {
	now := time.Now()
	c := map[string]any{
		"iss": idp.Issuer(), "aud": "rm", "sub": "u1", "email": "alice@example.com",
		"groups": []string{"ops"}, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
	}
	if mod != nil {
		mod(c)
	}
	return c
}

func bearer(tok string) *http.Request {
	r := httptest.NewRequest("GET", "/v1/me", nil)
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	return r
}

func newAuth(p *Provider) adapter.Authenticator {
	return New(Options{Provider: p, Audiences: []string{"rm"}, Claims: Claims{Subject: "email", Groups: "groups"}})
}

func TestBearerConformance(t *testing.T) {
	idp, p := readyIDP(t)
	valid := idp.Sign(claimsFor(idp, nil))
	expired := idp.Sign(claimsFor(idp, func(c map[string]any) { c["exp"] = time.Now().Add(-10 * time.Minute).Unix() }))
	a := newAuth(p)
	if a.Name() != "oidc" {
		t.Errorf("Name() = %q", a.Name())
	}
	conformance.Authenticator(t, a, conformance.AuthFixture{
		Valid:     func() *http.Request { return bearer(valid) },
		Anonymous: func() *http.Request { return bearer("") },
		Invalid:   func() *http.Request { return bearer(expired) },
		Subject:   "user:alice@example.com",
	})
}

func TestBearerPrincipal(t *testing.T) {
	idp, p := readyIDP(t)
	got, ok, err := newAuth(p).Authenticate(bearer(idp.Sign(claimsFor(idp, nil))))
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got.Subject != "user:alice@example.com" || !slices.Equal(got.Groups, []string{"ops"}) || got.CSRFToken != "" {
		t.Errorf("principal %+v", got)
	}
}

func TestBearerAudiences(t *testing.T) {
	idp, p := readyIDP(t)
	a := New(Options{Provider: p, Audiences: []string{"rm", "rm-cli"}, Claims: Claims{Subject: "email", Groups: "groups"}})
	for _, aud := range []any{"rm-cli", []string{"other", "rm"}} {
		tok := idp.Sign(claimsFor(idp, func(c map[string]any) { c["aud"] = aud }))
		if _, ok, err := a.Authenticate(bearer(tok)); !ok || err != nil {
			t.Errorf("aud %v: ok=%v err=%v", aud, ok, err)
		}
	}
	none := New(Options{Provider: p, Claims: Claims{Subject: "email"}})
	if _, ok, err := none.Authenticate(bearer(idp.Sign(claimsFor(idp, nil)))); ok || err == nil {
		t.Errorf("no audiences configured: ok=%v err=%v, want an error", ok, err)
	}
}

func TestBearerRejectsForged(t *testing.T) {
	idp, p := readyIDP(t)
	a := newAuth(p)

	other := idp.Sign(claimsFor(idp, func(c map[string]any) { c["iss"] = "https://other.example.com" }))
	if _, ok, err := a.Authenticate(bearer(other)); ok || err != nil {
		t.Errorf("another issuer: ok=%v err=%v, want not mine", ok, err)
	}

	der, err := x509.MarshalPKIXPublicKey(idp.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	good := claimsFor(idp, nil)
	cases := map[string]string{
		"alg none":            idp.SignWith("none", nil, good),
		"HS256 by public key": idp.SignWith("HS256", pubPEM, good),
		"wrong aud":           idp.Sign(claimsFor(idp, func(c map[string]any) { c["aud"] = "someone-else" })),
		"expired":             idp.Sign(claimsFor(idp, func(c map[string]any) { c["exp"] = time.Now().Add(-10 * time.Minute).Unix() })),
		"no exp":              idp.Sign(claimsFor(idp, func(c map[string]any) { delete(c, "exp") })),
		"bad signature":       idp.SignWith("RS256", otherKey, good),
		"no subject claim":    idp.Sign(claimsFor(idp, func(c map[string]any) { delete(c, "email") })),
		"groups is a string":  idp.Sign(claimsFor(idp, func(c map[string]any) { c["groups"] = "ops" })),
	}
	for name, tok := range cases {
		_, ok, err := a.Authenticate(bearer(tok))
		if ok || err == nil {
			t.Errorf("%s: ok=%v err=%v, want an error", name, ok, err)
			continue
		}
		if strings.Contains(err.Error(), tok) || strings.Contains(err.Error(), strings.Split(tok, ".")[1]) {
			t.Errorf("%s: error holds the token: %v", name, err)
		}
	}
}

func TestBearerSkewOneMinute(t *testing.T) {
	idp, p := readyIDP(t)
	a := newAuth(p)
	recent := idp.Sign(claimsFor(idp, func(c map[string]any) { c["exp"] = time.Now().Add(-30 * time.Second).Unix() }))
	if _, ok, err := a.Authenticate(bearer(recent)); !ok || err != nil {
		t.Errorf("exp 30 s ago: ok=%v err=%v, want accepted", ok, err)
	}
	old := idp.Sign(claimsFor(idp, func(c map[string]any) { c["exp"] = time.Now().Add(-2 * time.Minute).Unix() }))
	if _, ok, err := a.Authenticate(bearer(old)); ok || err == nil {
		t.Errorf("exp 2 min ago: ok=%v err=%v, want an error", ok, err)
	}
}

func TestBearerProviderNotReady(t *testing.T) {
	idp := fakeidp.New(t, "rm")
	p := NewProvider(ProviderOptions{Issuer: idp.Issuer(), Logger: discard}) // Run never called
	_, ok, err := newAuth(p).Authenticate(bearer(idp.Sign(claimsFor(idp, nil))))
	if ok || err == nil {
		t.Fatalf("ok=%v err=%v, want an error", ok, err)
	}
}

func TestBearerNotJWT(t *testing.T) {
	idp, p := readyIDP(t)
	a := newAuth(p)
	b64 := base64.RawURLEncoding.EncodeToString
	ours := b64([]byte(`{"iss":"` + idp.Issuer() + `"}`))
	cases := map[string]string{
		"one part":         "Bearer abc",
		"two parts":        "Bearer a." + ours,
		"four parts":       "Bearer a." + ours + ".c.d",
		"bad base64":       "Bearer a.!!!.c",
		"not JSON":         "Bearer a." + b64([]byte("not json")) + ".c",
		"iss not string":   "Bearer a." + b64([]byte(`{"iss":1}`)) + ".c",
		"issuer + slash":   "Bearer a." + b64([]byte(`{"iss":"`+idp.Issuer()+`/"}`)) + ".c",
		"basic auth":       "Basic dXNlcjpwYXNz",
		"lowercase scheme": "bearer " + idp.Sign(claimsFor(idp, nil)),
		"empty bearer":     "Bearer ",
	}
	for name, h := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", h)
		if _, ok, err := a.Authenticate(r); ok || err != nil {
			t.Errorf("%s: ok=%v err=%v, want not mine", name, ok, err)
		}
	}
}

// TestIDTokenVerifier checks the login's ID token verifier: the same
// algorithms and skew as the bearer path, and aud must hold the client id.
func TestIDTokenVerifier(t *testing.T) {
	idp, p := readyIDP(t)
	gp, _ := p.Get()
	v := IDTokenVerifier(gp, "rm")
	ctx := context.Background()
	der, err := x509.MarshalPKIXPublicKey(idp.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	good := claimsFor(idp, nil)
	accept := map[string]string{
		"good":         idp.Sign(good),
		"exp 30 s ago": idp.Sign(claimsFor(idp, func(c map[string]any) { c["exp"] = time.Now().Add(-30 * time.Second).Unix() })),
	}
	for name, tok := range accept {
		if _, err := v.Verify(ctx, tok); err != nil {
			t.Errorf("%s: %v, want accepted", name, err)
		}
	}
	refuse := map[string]string{
		"exp 2 min ago":       idp.Sign(claimsFor(idp, func(c map[string]any) { c["exp"] = time.Now().Add(-2 * time.Minute).Unix() })),
		"another client":      idp.Sign(claimsFor(idp, func(c map[string]any) { c["aud"] = "rm-cli" })),
		"alg none":            idp.SignWith("none", nil, good),
		"HS256 by public key": idp.SignWith("HS256", pubPEM, good),
	}
	for name, tok := range refuse {
		if _, err := v.Verify(ctx, tok); err == nil {
			t.Errorf("%s: accepted, want an error", name)
		}
	}
	// No client id is not a "skip the check": every token fails.
	if _, err := IDTokenVerifier(gp, "").Verify(ctx, accept["good"]); err == nil {
		t.Error("empty client id: accepted, want an error")
	}
}
