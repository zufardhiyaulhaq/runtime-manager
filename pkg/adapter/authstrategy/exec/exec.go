// Package exec is the exec ClusterAuthStrategy: ArgoCD gets its login by
// running a command (exec_provider_config) or by the AWS IAM flow
// (aws_auth_config). The settings live in auth.config. There is no secret:
// the cluster login happens inside ArgoCD, so material is refused.
package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

type strategy struct{}

// New returns the exec strategy.
func New() adapter.ClusterAuthStrategy { return strategy{} }

func (strategy) Name() string         { return "exec" }
func (strategy) NeedsBootstrap() bool { return false }

type authConfig struct {
	ExecProviderConfig *struct {
		Command     string            `json:"command"`
		Args        []string          `json:"args"`
		Env         map[string]string `json:"env"`
		APIVersion  string            `json:"api_version"`
		InstallHint string            `json:"install_hint"`
	} `json:"exec_provider_config"`
	AWSAuthConfig *struct {
		ClusterName string `json:"cluster_name"`
		RoleARN     string `json:"role_arn"`
		Profile     string `json:"profile"`
	} `json:"aws_auth_config"`
}

// ValidateConfig checks auth.config as Login reads it. The config is stored
// as it is, env included, so it must not hold secrets.
func (strategy) ValidateConfig(config json.RawMessage) error {
	_, err := build(config)
	return err
}

// Login copies auth.config into ArgoCD's camelCase config.
func (strategy) Login(_ context.Context, in adapter.LoginInput) (argocd.ClusterConfig, error) {
	if m := bytes.TrimSpace(in.Material); len(m) > 0 && string(m) != "null" {
		return argocd.ClusterConfig{}, errors.New("exec: this strategy takes no material")
	}
	return build(in.Cluster.AuthConfig)
}

func build(config json.RawMessage) (argocd.ClusterConfig, error) {
	var ac authConfig
	if err := adapter.DecodeConfig(config, &ac); err != nil {
		return argocd.ClusterConfig{}, errors.New("exec: auth.config is not valid: use only exec_provider_config (command, args, env, api_version, install_hint) or aws_auth_config (cluster_name, role_arn, profile)")
	}
	switch {
	case ac.ExecProviderConfig != nil && ac.AWSAuthConfig != nil:
		return argocd.ClusterConfig{}, errors.New("exec: auth.config sets both exec_provider_config and aws_auth_config; set one")
	case ac.ExecProviderConfig != nil:
		p := ac.ExecProviderConfig
		if p.Command == "" {
			return argocd.ClusterConfig{}, errors.New("exec: exec_provider_config.command is required")
		}
		b, err := json.Marshal(argocd.ExecProviderConfig{Command: p.Command, Args: p.Args, Env: p.Env, APIVersion: p.APIVersion, InstallHint: p.InstallHint})
		if err != nil {
			return argocd.ClusterConfig{}, errors.New("exec: exec_provider_config cannot be encoded")
		}
		return argocd.ClusterConfig{ExecProviderConfig: b}, nil
	case ac.AWSAuthConfig != nil:
		a := ac.AWSAuthConfig
		if a.ClusterName == "" {
			return argocd.ClusterConfig{}, errors.New("exec: aws_auth_config.cluster_name is required")
		}
		b, err := json.Marshal(argocd.AWSAuthConfig{ClusterName: a.ClusterName, RoleARN: a.RoleARN, Profile: a.Profile})
		if err != nil {
			return argocd.ClusterConfig{}, errors.New("exec: aws_auth_config cannot be encoded")
		}
		return argocd.ClusterConfig{AWSAuthConfig: b}, nil
	}
	return argocd.ClusterConfig{}, errors.New("exec: auth.config needs exec_provider_config or aws_auth_config")
}
