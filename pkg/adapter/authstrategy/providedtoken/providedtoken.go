// Package providedtoken is the provided-token ClusterAuthStrategy: ArgoCD
// logs in with a bearer token the caller already has. The token comes from
// the request (material) or from a credential store ref.
package providedtoken

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

type strategy struct{}

// New returns the provided-token strategy.
func New() adapter.ClusterAuthStrategy { return strategy{} }

func (strategy) Name() string         { return "provided-token" }
func (strategy) NeedsBootstrap() bool { return false }

type authConfig struct {
	TokenRef string `json:"token_ref"`
}

func parseConfig(config json.RawMessage) (authConfig, error) {
	var ac authConfig
	if err := adapter.DecodeConfig(config, &ac); err != nil {
		return ac, errors.New("provided-token: auth.config must be a JSON object with only token_ref (a string); send the token itself as material")
	}
	return ac, nil
}

func tokenRef(c adapter.ClusterInfo) (string, error) {
	ac, err := parseConfig(c.AuthConfig)
	return ac.TokenRef, err
}

// ValidateConfig refuses any field but token_ref.
func (strategy) ValidateConfig(config json.RawMessage) error {
	_, err := parseConfig(config)
	return err
}

// Refs is auth.config.token_ref, when set.
func (strategy) Refs(c adapter.ClusterInfo) []string {
	if ref, err := tokenRef(c); err == nil && ref != "" {
		return []string{ref}
	}
	return nil
}

// Login returns the token. Errors name the source and never carry the token.
func (strategy) Login(ctx context.Context, in adapter.LoginInput) (argocd.ClusterConfig, error) {
	ref, err := tokenRef(in.Cluster)
	if err != nil {
		return argocd.ClusterConfig{}, err
	}
	m := bytes.TrimSpace(in.Material)
	hasMaterial := len(m) > 0 && string(m) != "null"
	if hasMaterial == (ref != "") {
		return argocd.ClusterConfig{}, errors.New("provided-token: give either material (token) or auth.config.token_ref, exactly one")
	}
	var token string
	if hasMaterial {
		var mt struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(in.Material, &mt); err != nil {
			return argocd.ClusterConfig{}, errors.New("provided-token: material must be a JSON object with token")
		}
		token = mt.Token
	} else {
		if in.Credentials == nil {
			return argocd.ClusterConfig{}, errors.New("provided-token: no credential store to read token_ref")
		}
		b, err := in.Credentials.Get(ctx, ref)
		if err != nil {
			return argocd.ClusterConfig{}, fmt.Errorf("provided-token: read %s: %w", ref, err)
		}
		token = string(b)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return argocd.ClusterConfig{}, errors.New("provided-token: the token is empty")
	}
	return argocd.ClusterConfig{BearerToken: token}, nil
}
