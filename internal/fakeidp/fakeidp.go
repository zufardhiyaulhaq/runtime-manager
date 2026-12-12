// Package fakeidp is an OpenID Connect provider for tests. It runs in the
// test process on an httptest server and serves discovery, a JWKS with one
// RS256 key, /authorize and /token (authorization code with PKCE S256).
package fakeidp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// KeyID is the kid of the provider's signing key.
const KeyID = "fake-key-1"

// IDP is a running fake provider.
type IDP struct {
	t        testing.TB
	srv      *httptest.Server
	clientID string
	key      *rsa.PrivateKey
	down     atomic.Bool

	mu     sync.Mutex
	claims map[string]any
	grants map[string]grant
}

// grant is what /authorize saw for one code.
type grant struct {
	redirectURI, nonce, challenge string
	claims                        map[string]any
}

// New starts a fake provider for clientID. It stops when the test ends. The
// identity it logs in starts as sub "user-1", email "user@example.com"
// (verified) with groups ["team-a"]; change it with SetClaims.
func New(t testing.TB, clientID string) *IDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("fakeidp: key: %v", err)
	}
	i := &IDP{t: t, clientID: clientID, key: key, grants: map[string]grant{},
		claims: map[string]any{"sub": "user-1", "email": "user@example.com", "email_verified": true, "groups": []string{"team-a"}}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", i.discovery)
	mux.HandleFunc("GET /keys", i.keys)
	mux.HandleFunc("GET /authorize", i.authorize)
	mux.HandleFunc("POST /token", i.token)
	i.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if i.down.Load() {
			http.Error(w, "provider is down", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(i.srv.Close)
	return i
}

// Issuer is the provider's issuer URL.
func (i *IDP) Issuer() string { return i.srv.URL }

// PublicKey is the public half of the signing key.
func (i *IDP) PublicKey() crypto.PublicKey { return &i.key.PublicKey }

// SetClaims sets the identity that the next /authorize logs in. These claims
// go into the ID token last, so they may also replace iss, aud, exp or nonce.
func (i *IDP) SetClaims(c map[string]any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.claims = maps.Clone(c)
}

// SetDown makes every route answer 503 (true) or work again (false).
func (i *IDP) SetDown(down bool) { i.down.Store(down) }

// Sign returns claims as a JWT signed RS256 with the provider's key.
func (i *IDP) Sign(claims map[string]any) string {
	i.t.Helper()
	s, err := i.sign("RS256", i.key, claims)
	if err != nil {
		i.t.Fatalf("fakeidp: sign: %v", err)
	}
	return s
}

// SignWith returns claims as a JWT signed with alg and key, with the
// provider's kid in the header, to make forged tokens. alg "none" makes an
// unsigned token and ignores key.
func (i *IDP) SignWith(alg string, key any, claims map[string]any) string {
	i.t.Helper()
	s, err := i.sign(alg, key, claims)
	if err != nil {
		i.t.Fatalf("fakeidp: sign with %s: %v", alg, err)
	}
	return s
}

func (i *IDP) sign(alg string, key any, claims map[string]any) (string, error) {
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	if alg == "none" {
		b64 := base64.RawURLEncoding.EncodeToString
		return b64([]byte(`{"alg":"none","typ":"JWT","kid":"`+KeyID+`"}`)) + "." + b64(payload) + ".", nil
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.SignatureAlgorithm(alg), Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", KeyID))
	if err != nil {
		return "", err
	}
	obj, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return obj.CompactSerialize()
}

func (i *IDP) discovery(w http.ResponseWriter, _ *http.Request) {
	iss := i.Issuer()
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                iss,
		"authorization_endpoint":                iss + "/authorize",
		"token_endpoint":                        iss + "/token",
		"jwks_uri":                              iss + "/keys",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      []string{"openid", "email", "profile", "groups"},
	})
}

func (i *IDP) keys(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: &i.key.PublicKey, KeyID: KeyID, Algorithm: "RS256", Use: "sig"},
	}})
}

// authorize logs in the identity set by SetClaims at once and redirects to
// redirect_uri with a code and the state.
func (i *IDP) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	switch {
	case q.Get("client_id") != i.clientID:
		http.Error(w, "unknown client_id", http.StatusBadRequest)
		return
	case q.Get("response_type") != "code":
		http.Error(w, "response_type must be code", http.StatusBadRequest)
		return
	case !slices.Contains(strings.Fields(q.Get("scope")), "openid"):
		http.Error(w, "scope must hold openid", http.StatusBadRequest)
		return
	case q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		http.Error(w, "PKCE S256 is required", http.StatusBadRequest)
		return
	}
	to, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || !to.IsAbs() {
		http.Error(w, "redirect_uri must be an absolute URL", http.StatusBadRequest)
		return
	}
	code := rand.Text()
	i.mu.Lock()
	i.grants[code] = grant{redirectURI: q.Get("redirect_uri"), nonce: q.Get("nonce"),
		challenge: q.Get("code_challenge"), claims: maps.Clone(i.claims)}
	i.mu.Unlock()
	v := to.Query()
	v.Set("code", code)
	if s := q.Get("state"); s != "" {
		v.Set("state", s)
	}
	to.RawQuery = v.Encode()
	http.Redirect(w, r, to.String(), http.StatusFound)
}

// token swaps a code for tokens. A code works once, even when the swap
// fails. The client secret is not checked.
func (i *IDP) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	client := r.PostForm.Get("client_id")
	if user, _, ok := r.BasicAuth(); ok {
		client, _ = url.QueryUnescape(user)
	}
	if client != i.clientID {
		tokenError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	if r.PostForm.Get("grant_type") != "authorization_code" {
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	i.mu.Lock()
	g, ok := i.grants[r.PostForm.Get("code")]
	delete(i.grants, r.PostForm.Get("code"))
	i.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if !ok || r.PostForm.Get("redirect_uri") != g.redirectURI ||
		subtle.ConstantTimeCompare([]byte(challenge), []byte(g.challenge)) != 1 {
		tokenError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	now := time.Now()
	claims := map[string]any{"iss": i.Issuer(), "aud": i.clientID, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
	if g.nonce != "" {
		claims["nonce"] = g.nonce
	}
	maps.Copy(claims, g.claims)
	idToken, err := i.sign("RS256", i.key, claims)
	if err != nil {
		tokenError(w, http.StatusInternalServerError, "server_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": rand.Text(), "token_type": "Bearer", "expires_in": 3600, "id_token": idToken,
	})
}

func tokenError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
