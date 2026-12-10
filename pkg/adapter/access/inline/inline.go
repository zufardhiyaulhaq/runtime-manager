// Package inline is the default ClusterAccessProvider: the admin kubeconfig
// comes with the request (memory only) or from a CredentialStore ref.
package inline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

type provider struct{ creds adapter.CredentialStore }

// New returns the provider; creds resolves kubeconfig_ref.
func New(creds adapter.CredentialStore) adapter.ClusterAccessProvider { return &provider{creds: creds} }

func (p *provider) Name() string { return "inline" }

// AdminKubeconfig returns the request's kubeconfig, else the one at
// access_config.kubeconfig_ref.
func (p *provider) AdminKubeconfig(ctx context.Context, c adapter.ClusterInfo) ([]byte, error) {
	if len(c.BootstrapKubeconfig) > 0 {
		return c.BootstrapKubeconfig, nil
	}
	var ac struct {
		KubeconfigRef string `json:"kubeconfig_ref"`
	}
	if len(c.AccessConfig) > 0 {
		if err := json.Unmarshal(c.AccessConfig, &ac); err != nil {
			return nil, fmt.Errorf("inline access: %w", err)
		}
	}
	if ac.KubeconfigRef == "" {
		return nil, errors.New("inline access: send the kubeconfig in the request or set access.kubeconfig_ref")
	}
	return p.creds.Get(ctx, ac.KubeconfigRef)
}
