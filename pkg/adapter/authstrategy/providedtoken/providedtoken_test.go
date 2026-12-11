package providedtoken_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/providedtoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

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

func input(authConfig string, m string, s adapter.CredentialStore) adapter.LoginInput {
	in := adapter.LoginInput{Credentials: s}
	if authConfig != "" {
		in.Cluster.AuthConfig = json.RawMessage(authConfig)
	}
	if m != "" {
		in.Material = json.RawMessage(m)
	}
	return in
}

func TestProvidedTokenInlineAndRef(t *testing.T) {
	s := providedtoken.New()
	if s.Name() != "provided-token" || s.NeedsBootstrap() {
		t.Fatalf("name=%q bootstrap=%v", s.Name(), s.NeedsBootstrap())
	}
	ctx := context.Background()

	cfg, err := s.Login(ctx, input("", `{"token":"abc"}`, nil))
	if err != nil || cfg.BearerToken != "abc" {
		t.Fatalf("inline: %q, %v", cfg.BearerToken, err)
	}

	ref := "mem://c1/token"
	st := store{ref: []byte("from-ref\n")}
	cfg, err = s.Login(ctx, input(`{"token_ref":"`+ref+`"}`, "", st))
	if err != nil || cfg.BearerToken != "from-ref" {
		t.Fatalf("ref: %q, %v", cfg.BearerToken, err)
	}
	l := s.(adapter.RefLister)
	if refs := l.Refs(input(`{"token_ref":"`+ref+`"}`, "", nil).Cluster); len(refs) != 1 || refs[0] != ref {
		t.Errorf("Refs = %v", refs)
	}
	if refs := l.Refs(input("", "", nil).Cluster); len(refs) != 0 {
		t.Errorf("Refs without token_ref = %v", refs)
	}

	if _, err := s.Login(ctx, input(`{"token_ref":"`+ref+`"}`, `{"token":"abc"}`, st)); err == nil {
		t.Error("both sources: want an error")
	}
	if _, err := s.Login(ctx, input("", "", st)); err == nil {
		t.Error("no source: want an error")
	}
	if _, err := s.Login(ctx, input("", `{"token":""}`, nil)); err == nil {
		t.Error("empty token: want an error")
	}
}

func TestProvidedTokenErrorsLeakNothing(t *testing.T) {
	const secret = "SENTINEL-SECRET-VALUE"
	s := providedtoken.New()
	ref := "mem://c1/token"
	cases := map[string]adapter.LoginInput{
		"bad json":      input("", `{"token":"`+secret+`",`, nil),
		"unknown field": input("", `{"`+secret+`":"v"}`, nil),
		"both":          input(`{"token_ref":"`+ref+`"}`, `{"token":"`+secret+`"}`, store{ref: []byte(secret)}),
		"empty ref":     input(`{"token_ref":"`+ref+`"}`, "", store{ref: []byte("  \n")}),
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
	v, ok := providedtoken.New().(adapter.ConfigValidator)
	if !ok {
		t.Fatal("not a ConfigValidator")
	}
	if err := v.ValidateConfig(json.RawMessage(`{"token_ref":"db://x"}`)); err != nil {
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

func TestProvidedTokenConformance(t *testing.T) {
	conformance.ClusterAuthStrategy(t, providedtoken.New(), conformance.StrategyFixture{
		Input:     input("", `{"token":"abc"}`, nil),
		BadConfig: json.RawMessage(`{"token":"abc"}`),
	})
}
