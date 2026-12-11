package clientcert_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/clientcert"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

// pair makes a self-signed cert and its key, both PEM.
func pair(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "argocd"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})
}

type store map[string][]byte

func (s store) Scheme() string { return "mem" }
func (s store) Get(_ context.Context, ref string) ([]byte, error) {
	if v, ok := s[ref]; ok {
		return v, nil
	}
	return nil, errors.New("not found")
}
func (s store) Put(context.Context, string, []byte) error { return nil }
func (s store) Delete(context.Context, string) error      { return nil }

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func material(t *testing.T, cert, key string) json.RawMessage {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"cert_data": cert, "key_data": key})
	return b
}

func input(ref string, m json.RawMessage, s adapter.CredentialStore) adapter.LoginInput {
	return adapter.LoginInput{
		Cluster:     adapter.ClusterInfo{Name: "c1", Endpoint: adapter.Endpoint{Server: "https://10.0.0.1:6443", ClientCertRef: ref}},
		Credentials: s,
		Material:    m,
	}
}

func TestClientCertInline(t *testing.T) {
	cert, key := pair(t)
	s := clientcert.New()
	if s.Name() != "client-cert" || s.NeedsBootstrap() {
		t.Fatalf("name=%q bootstrap=%v", s.Name(), s.NeedsBootstrap())
	}
	cfg, err := s.Login(context.Background(), input("", material(t, b64(cert), b64(key)), nil))
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg.TLSClientConfig.CertData) != string(cert) || string(cfg.TLSClientConfig.KeyData) != string(key) {
		t.Error("cert or key not set")
	}
	l, ok := s.(adapter.RefLister)
	if !ok {
		t.Fatal("strategy is not a RefLister")
	}
	if refs := l.Refs(input("", nil, nil).Cluster); len(refs) != 0 {
		t.Errorf("Refs = %v, want none", refs)
	}
}

func TestClientCertFromRef(t *testing.T) {
	cert, key := pair(t)
	ref := "mem://c1/client"
	bundle := append(append([]byte{}, key...), cert...)
	cfg, err := clientcert.New().Login(context.Background(), input(ref, nil, store{ref: bundle}))
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg.TLSClientConfig.CertData) != string(cert) || string(cfg.TLSClientConfig.KeyData) != string(key) {
		t.Errorf("cert=%q key=%q", cfg.TLSClientConfig.CertData, cfg.TLSClientConfig.KeyData)
	}
	l := clientcert.New().(adapter.RefLister)
	if refs := l.Refs(input(ref, nil, nil).Cluster); len(refs) != 1 || refs[0] != ref {
		t.Errorf("Refs = %v, want [%s]", refs, ref)
	}
}

func TestClientCertBothOrNeither(t *testing.T) {
	cert, key := pair(t)
	ref := "mem://c1/client"
	st := store{ref: append(append([]byte{}, cert...), key...)}
	s := clientcert.New()
	for name, in := range map[string]adapter.LoginInput{
		"both":    input(ref, material(t, b64(cert), b64(key)), st),
		"neither": input("", nil, st),
	} {
		_, err := s.Login(context.Background(), in)
		if err == nil || !strings.Contains(err.Error(), "material") || !strings.Contains(err.Error(), "client_cert_ref") {
			t.Errorf("%s: err = %v, want one naming material and client_cert_ref", name, err)
		}
	}
}

func TestClientCertBadPair(t *testing.T) {
	cert, _ := pair(t)
	_, otherKey := pair(t)
	_, err := clientcert.New().Login(context.Background(), input("", material(t, b64(cert), b64(otherKey)), nil))
	if err == nil || !strings.Contains(err.Error(), "cert and key do not match") {
		t.Errorf("err = %v", err)
	}
}

func TestClientCertErrorsLeakNothing(t *testing.T) {
	const secret = "SENTINEL-SECRET-VALUE"
	ref := "mem://c1/client"
	s := clientcert.New()
	cases := map[string]adapter.LoginInput{
		"key not base64":  input("", material(t, b64([]byte("x")), secret+"!!"), nil),
		"cert not base64": input("", material(t, secret+"!!", b64([]byte("x"))), nil),
		"not pem":         input("", material(t, b64([]byte(secret)), b64([]byte(secret))), nil),
		"bad json":        input("", json.RawMessage(`{"cert_data":"`+secret+`",`), nil),
		"unknown field":   input("", json.RawMessage(`{"`+secret+`":"v"}`), nil),
		"ref not pem":     input(ref, nil, store{ref: []byte(secret)}),
	}
	for name, in := range cases {
		_, err := s.Login(context.Background(), in)
		if err == nil {
			t.Errorf("%s: want an error", name)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: error leaks the secret: %v", name, err)
		}
	}
}

func TestValidateConfigIsStrict(t *testing.T) {
	v, ok := clientcert.New().(adapter.ConfigValidator)
	if !ok {
		t.Fatal("not a ConfigValidator")
	}
	if err := v.ValidateConfig(json.RawMessage(`{}`)); err != nil {
		t.Errorf("valid config: %v", err)
	}
	for _, bad := range []string{`{"token":"SENTINEL"}`, `["SENTINEL"]`, `"SENTINEL"`} {
		err := v.ValidateConfig(json.RawMessage(bad))
		if err == nil {
			t.Errorf("%s: accepted", bad)
		} else if strings.Contains(err.Error(), "SENTINEL") {
			t.Errorf("%s: error holds the value: %v", bad, err)
		}
	}
}

// Material while the endpoint holds client_cert_ref is refused (Ruling 22),
// and the error names the one call that switches from the ref to material.
func TestMaterialWithRefNamesTheFix(t *testing.T) {
	cert, key := pair(t)
	m, _ := json.Marshal(map[string]string{"cert_data": base64.StdEncoding.EncodeToString(cert), "key_data": base64.StdEncoding.EncodeToString(key)})
	in := adapter.LoginInput{Cluster: adapter.ClusterInfo{Endpoint: adapter.Endpoint{ClientCertRef: "db://bundle"}}, Material: m}
	_, err := clientcert.New().Login(context.Background(), in)
	if err == nil || !strings.Contains(err.Error(), `PATCH argocd-endpoint with "client_cert_ref": "" and the material`) {
		t.Fatalf("err = %v, want it to name the PATCH fix", err)
	}
}

func TestClientCertConformance(t *testing.T) {
	cert, key := pair(t)
	conformance.ClusterAuthStrategy(t, clientcert.New(), conformance.StrategyFixture{
		Input:     input("", material(t, b64(cert), b64(key)), nil),
		BadConfig: json.RawMessage(`{"cert_data":"x"}`),
	})
}
