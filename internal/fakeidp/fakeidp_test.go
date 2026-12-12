package fakeidp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const redirectURI = "http://app.test/auth/callback"

func TestDiscoveryAndSignedTokenVerify(t *testing.T) {
	idp := New(t, "rm")
	ctx := context.Background()
	p, err := gooidc.NewProvider(ctx, idp.Issuer())
	if err != nil {
		t.Fatalf("discovery: %v", err)
	}
	now := time.Now()
	raw := idp.Sign(map[string]any{
		"iss": idp.Issuer(), "aud": "rm", "sub": "u1", "email": "alice@example.com",
		"iat": now.Unix(), "exp": now.Add(time.Minute).Unix(),
	})
	tok, err := p.Verifier(&gooidc.Config{ClientID: "rm"}).Verify(ctx, raw)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if tok.Subject != "u1" {
		t.Errorf("subject %q", tok.Subject)
	}
}

func TestSetDown(t *testing.T) {
	idp := New(t, "rm")
	idp.SetDown(true)
	for _, path := range []string{"/.well-known/openid-configuration", "/keys", "/authorize", "/token"} {
		resp, err := http.Get(idp.Issuer() + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("%s: status %d, want 503", path, resp.StatusCode)
		}
	}
	idp.SetDown(false)
	if _, err := gooidc.NewProvider(context.Background(), idp.Issuer()); err != nil {
		t.Fatalf("discovery after up: %v", err)
	}
}

// TestCodeFlow walks the login the way an oauth2 client does: /authorize,
// then /token with the PKCE verifier, then checks the ID token.
func TestCodeFlow(t *testing.T) {
	idp := New(t, "rm")
	idp.SetClaims(map[string]any{"sub": "u2", "email": "bob@example.com", "groups": []string{"ops"}})
	ctx := context.Background()
	p, err := gooidc.NewProvider(ctx, idp.Issuer())
	if err != nil {
		t.Fatal(err)
	}
	cfg := oauth2.Config{ClientID: "rm", ClientSecret: "not-checked", Endpoint: p.Endpoint(),
		RedirectURL: redirectURI, Scopes: []string{gooidc.ScopeOpenID, "email"}}
	verifier := oauth2.GenerateVerifier()
	loc := authorize(t, cfg.AuthCodeURL("st-1", oauth2.S256ChallengeOption(verifier), gooidc.Nonce("n-1")))
	if loc.Query().Get("state") != "st-1" || loc.Query().Get("code") == "" {
		t.Fatalf("redirect %s", loc)
	}
	if got := loc.Scheme + "://" + loc.Host + loc.Path; got != redirectURI {
		t.Fatalf("redirected to %s", got)
	}
	tok, err := cfg.Exchange(ctx, loc.Query().Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	raw, _ := tok.Extra("id_token").(string)
	idt, err := p.Verifier(&gooidc.Config{ClientID: "rm"}).Verify(ctx, raw)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	var c struct {
		Email  string   `json:"email"`
		Groups []string `json:"groups"`
	}
	if err := idt.Claims(&c); err != nil {
		t.Fatal(err)
	}
	if idt.Nonce != "n-1" || idt.Subject != "u2" || c.Email != "bob@example.com" || len(c.Groups) != 1 || c.Groups[0] != "ops" {
		t.Errorf("token nonce=%q sub=%q claims=%+v", idt.Nonce, idt.Subject, c)
	}
}

// TestTokenRejects posts to /token by hand, so each bad field is checked
// on its own.
func TestTokenRejects(t *testing.T) {
	idp := New(t, "rm")
	verifier := "a-verifier-that-is-long-enough-for-pkce-0123456789"
	newCode := func() string {
		sum := sha256.Sum256([]byte(verifier))
		q := url.Values{"response_type": {"code"}, "client_id": {"rm"}, "redirect_uri": {redirectURI},
			"scope": {"openid"}, "state": {"s"}, "code_challenge_method": {"S256"},
			"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}}
		return authorize(t, idp.Issuer()+"/authorize?"+q.Encode()).Query().Get("code")
	}
	post := func(form url.Values) int {
		resp, err := http.PostForm(idp.Issuer()+"/token", form)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	good := func(code string) url.Values {
		return url.Values{"grant_type": {"authorization_code"}, "client_id": {"rm"}, "code": {code},
			"redirect_uri": {redirectURI}, "code_verifier": {verifier}}
	}
	cases := map[string]func(url.Values){
		"wrong verifier":     func(f url.Values) { f.Set("code_verifier", verifier+"x") },
		"no verifier":        func(f url.Values) { f.Del("code_verifier") },
		"wrong client":       func(f url.Values) { f.Set("client_id", "other") },
		"wrong redirect_uri": func(f url.Values) { f.Set("redirect_uri", "http://app.test/other") },
		"unknown code":       func(f url.Values) { f.Set("code", "nope") },
		"wrong grant_type":   func(f url.Values) { f.Set("grant_type", "password") },
	}
	for name, mod := range cases {
		f := good(newCode())
		mod(f)
		if got := post(f); got < 400 || got > 401 {
			t.Errorf("%s: status %d, want 400 or 401", name, got)
		}
	}
	code := newCode()
	if got := post(good(code)); got != http.StatusOK {
		t.Fatalf("good exchange: status %d", got)
	}
	if got := post(good(code)); got != http.StatusBadRequest {
		t.Errorf("second use of a code: status %d, want 400", got)
	}
}

func TestAuthorizeRejects(t *testing.T) {
	idp := New(t, "rm")
	base := url.Values{"response_type": {"code"}, "client_id": {"rm"}, "redirect_uri": {redirectURI},
		"scope": {"openid email"}, "state": {"s"}, "code_challenge_method": {"S256"}, "code_challenge": {"abc"}}
	cases := map[string]func(url.Values){
		"wrong client":       func(q url.Values) { q.Set("client_id", "other") },
		"plain pkce":         func(q url.Values) { q.Set("code_challenge_method", "plain") },
		"no challenge":       func(q url.Values) { q.Del("code_challenge") },
		"no openid scope":    func(q url.Values) { q.Set("scope", "email") },
		"relative redirect":  func(q url.Values) { q.Set("redirect_uri", "/cb") },
		"wrong responsetype": func(q url.Values) { q.Set("response_type", "token") },
	}
	for name, mod := range cases {
		q := url.Values{}
		for k, v := range base {
			q[k] = append([]string(nil), v...)
		}
		mod(q)
		resp, err := noRedirect.Get(idp.Issuer() + "/authorize?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, resp.StatusCode)
		}
	}
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// authorize GETs an /authorize URL and returns where it redirects to.
func authorize(t *testing.T, u string) *url.URL {
	t.Helper()
	resp, err := noRedirect.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize: status %d", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(loc.String(), "http") {
		t.Fatalf("authorize: Location %q", resp.Header.Get("Location"))
	}
	return loc
}
