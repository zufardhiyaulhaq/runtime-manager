package exec_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/exec"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

func login(t *testing.T, authConfig, material string) (map[string]any, error) {
	t.Helper()
	in := adapter.LoginInput{Cluster: adapter.ClusterInfo{AuthConfig: json.RawMessage(authConfig)}}
	if material != "" {
		in.Material = json.RawMessage(material)
	}
	cfg, err := exec.New().Login(context.Background(), in)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out, nil
}

func TestExecProviderConfigKeys(t *testing.T) {
	s := exec.New()
	if s.Name() != "exec" || s.NeedsBootstrap() {
		t.Fatalf("name=%q bootstrap=%v", s.Name(), s.NeedsBootstrap())
	}
	out, err := login(t, `{"exec_provider_config":{"command":"argocd-k8s-auth","args":["token"],"env":{"A":"b"},"api_version":"client.authentication.k8s.io/v1beta1","install_hint":"install it"}}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out["awsAuthConfig"]; ok {
		t.Error("awsAuthConfig must not be set")
	}
	p, _ := out["execProviderConfig"].(map[string]any)
	if p == nil {
		t.Fatalf("execProviderConfig missing: %v", out)
	}
	if p["command"] != "argocd-k8s-auth" || p["apiVersion"] != "client.authentication.k8s.io/v1beta1" || p["installHint"] != "install it" {
		t.Errorf("provider = %v", p)
	}
	if args, _ := p["args"].([]any); len(args) != 1 || args[0] != "token" {
		t.Errorf("args = %v", p["args"])
	}
	if env, _ := p["env"].(map[string]any); env["A"] != "b" {
		t.Errorf("env = %v", p["env"])
	}
	for _, bad := range []string{"api_version", "install_hint"} {
		if _, ok := p[bad]; ok {
			t.Errorf("snake_case key %q was sent to ArgoCD", bad)
		}
	}
}

func TestExecAWSKeys(t *testing.T) {
	out, err := login(t, `{"aws_auth_config":{"cluster_name":"eks-1","role_arn":"arn:aws:iam::1:role/x","profile":"p"}}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out["execProviderConfig"]; ok {
		t.Error("execProviderConfig must not be set")
	}
	a, _ := out["awsAuthConfig"].(map[string]any)
	if a == nil {
		t.Fatalf("awsAuthConfig missing: %v", out)
	}
	if a["clusterName"] != "eks-1" || a["roleARN"] != "arn:aws:iam::1:role/x" || a["profile"] != "p" {
		t.Errorf("aws = %v", a)
	}
}

func TestExecRefusesMaterial(t *testing.T) {
	const secret = "SENTINEL-SECRET-VALUE"
	_, err := login(t, `{"exec_provider_config":{"command":"x"}}`, `{"token":"`+secret+`"}`)
	if err == nil || !strings.Contains(err.Error(), "material") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Error("error leaks material")
	}
}

func TestExecConfigErrors(t *testing.T) {
	for name, c := range map[string]string{
		"none":        ``,
		"empty":       `{}`,
		"both":        `{"exec_provider_config":{"command":"x"},"aws_auth_config":{"cluster_name":"c"}}`,
		"no command":  `{"exec_provider_config":{"args":["a"]}}`,
		"no cluster":  `{"aws_auth_config":{"role_arn":"r"}}`,
		"bad json":    `{"exec_provider_config":`,
		"unknown key": `{"exec_provider_config":{"command":"x","bogus":1}}`,
	} {
		if _, err := login(t, c, ""); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestValidateConfigIsStrict(t *testing.T) {
	v, ok := exec.New().(adapter.ConfigValidator)
	if !ok {
		t.Fatal("not a ConfigValidator")
	}
	if err := v.ValidateConfig(json.RawMessage(`{"exec_provider_config":{"command":"x","env":{"A":"b"}}}`)); err != nil {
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

func TestExecConformance(t *testing.T) {
	conformance.ClusterAuthStrategy(t, exec.New(), conformance.StrategyFixture{
		Input: adapter.LoginInput{Cluster: adapter.ClusterInfo{
			Name:       "c1",
			AuthConfig: json.RawMessage(`{"exec_provider_config":{"command":"argocd-k8s-auth","args":["token"]}}`),
		}},
		BadConfig: json.RawMessage(`{"command":"x"}`),
	})
}
