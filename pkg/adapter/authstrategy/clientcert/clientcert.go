// Package clientcert is the client-cert ClusterAuthStrategy: ArgoCD logs in
// to the cluster with a client certificate and key. The pair comes from the
// request (material) or from a PEM bundle in a credential store.
package clientcert

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

type strategy struct{}

// New returns the client-cert strategy.
func New() adapter.ClusterAuthStrategy { return strategy{} }

func (strategy) Name() string         { return "client-cert" }
func (strategy) NeedsBootstrap() bool { return false }

// Refs is the client cert bundle ref, when the endpoint sets one.
func (strategy) Refs(c adapter.ClusterInfo) []string {
	if c.Endpoint.ClientCertRef == "" {
		return nil
	}
	return []string{c.Endpoint.ClientCertRef}
}

// ValidateConfig refuses any field: client-cert has no auth config. The
// bundle ref is argocd_endpoint.client_cert_ref.
func (strategy) ValidateConfig(config json.RawMessage) error {
	if err := adapter.DecodeConfig(config, &struct{}{}); err != nil {
		return errors.New("client-cert: auth.config must be empty; set argocd_endpoint.client_cert_ref or send material")
	}
	return nil
}

type material struct {
	CertData string `json:"cert_data"`
	KeyData  string `json:"key_data"`
}

// Login checks the pair and returns it. Errors name the field or source that
// is wrong and never carry its value.
func (s strategy) Login(ctx context.Context, in adapter.LoginInput) (argocd.ClusterConfig, error) {
	if err := s.ValidateConfig(in.Cluster.AuthConfig); err != nil {
		return argocd.ClusterConfig{}, err
	}
	ref := in.Cluster.Endpoint.ClientCertRef
	hasMaterial := len(bytes.TrimSpace(in.Material)) > 0 && string(bytes.TrimSpace(in.Material)) != "null"
	if hasMaterial && ref != "" {
		return argocd.ClusterConfig{}, errors.New(`client-cert: argocd_endpoint.client_cert_ref is set, so material is not used; to switch from the ref to material, PATCH argocd-endpoint with "client_cert_ref": "" and the material`)
	}
	if !hasMaterial && ref == "" {
		return argocd.ClusterConfig{}, errors.New("client-cert: give either material (cert_data and key_data) or argocd_endpoint.client_cert_ref, exactly one")
	}
	var cert, key []byte
	if hasMaterial {
		var m material
		if err := json.Unmarshal(in.Material, &m); err != nil {
			return argocd.ClusterConfig{}, errors.New("client-cert: material must be a JSON object with cert_data and key_data")
		}
		var err error
		if cert, err = base64.StdEncoding.DecodeString(m.CertData); err != nil || len(cert) == 0 {
			return argocd.ClusterConfig{}, errors.New("client-cert: material.cert_data is not base64 PEM")
		}
		if key, err = base64.StdEncoding.DecodeString(m.KeyData); err != nil || len(key) == 0 {
			return argocd.ClusterConfig{}, errors.New("client-cert: material.key_data is not base64 PEM")
		}
	} else {
		if in.Credentials == nil {
			return argocd.ClusterConfig{}, errors.New("client-cert: no credential store to read client_cert_ref")
		}
		bundle, err := in.Credentials.Get(ctx, ref)
		if err != nil {
			return argocd.ClusterConfig{}, fmt.Errorf("client-cert: read %s: %w", ref, err)
		}
		if cert, key = splitBundle(bundle); len(cert) == 0 || len(key) == 0 {
			return argocd.ClusterConfig{}, fmt.Errorf("client-cert: %s must hold a PEM certificate and a PEM private key", ref)
		}
	}
	if _, err := tls.X509KeyPair(cert, key); err != nil {
		return argocd.ClusterConfig{}, errors.New("client-cert: cert and key do not match or are not valid PEM")
	}
	return argocd.ClusterConfig{TLSClientConfig: argocd.TLSClientConfig{CertData: cert, KeyData: key}}, nil
}

// splitBundle separates the certificate blocks from the private key blocks of
// a PEM bundle, in any order.
func splitBundle(b []byte) (cert, key []byte) {
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			return cert, key
		}
		switch {
		case blk.Type == "CERTIFICATE":
			cert = append(cert, pem.EncodeToMemory(blk)...)
		case strings.HasSuffix(blk.Type, "PRIVATE KEY"):
			key = append(key, pem.EncodeToMemory(blk)...)
		}
	}
}
