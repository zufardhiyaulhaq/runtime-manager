// Package clusterlogin builds the ArgoCD login for a cluster and writes the
// ArgoCD cluster record. Onboarding and every later flow that rewrites the
// record use it, so there is one code path (plan decision D1).
//
// Login material sent with a request (Input) lives only in the memory of
// that request. This package never stores it, logs it or puts it in an
// error message.
package clusterlogin

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/kubeconfig"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Deps are the adapters a login needs.
type Deps struct {
	Strategies map[string]adapter.ClusterAuthStrategy
	Creds      adapter.CredentialStore
	// Inventory gives the kubeconfigs that the inventories have. Nil means
	// that there is no inventory.
	Inventory InventoryKubeconfigs
}

// InventoryKubeconfigs gives the admin kubeconfig that an inventory has for one of
// its clusters. It is nil, nil when the inventory has none.
type InventoryKubeconfigs interface {
	Kubeconfig(ctx context.Context, inventory, cluster string) ([]byte, error)
}

// Input is what a request may carry. It is never stored.
type Input struct {
	Kubeconfig []byte          // access.kubeconfig, decoded
	Material   json.RawMessage // auth.material
}

// Result is a login ready to push.
type Result struct {
	Config   api.ClusterConfig
	RefsHash string
	// Kubeconfig is the admin kubeconfig the login used, if any. It is held
	// in memory only.
	Kubeconfig []byte
}

// StrategyExternal is the auth strategy of an adopted cluster: whoever made
// its ArgoCD record owns the login. It is never in Deps.Strategies. It is only
// a name to show: CheckOwner decides by the origin.
const StrategyExternal = "external"

// CheckOwner refuses, with a 409 *Error, every read or change of the login of
// an adopted cluster, and every write of its ArgoCD record: both belong to
// whoever made the record. Each path that ends in such a write calls it, at
// its start and again where the write happens (Login, Rotate and Push).
func CheckOwner(cl store.Cluster) error {
	if cl.Origin == store.OriginAdopted {
		return fail(http.StatusConflict, "cluster %s is adopted: its ArgoCD login belongs to the record's owner", cl.Name)
	}
	return nil
}

// Error is a login failure with its HTTP status: 422 for bad or missing
// input, 409 for an adopted cluster, 502 when the cluster failed.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

func fail(status int, format string, a ...any) *Error {
	return &Error{Status: status, Msg: fmt.Sprintf(format, a...)}
}

// strategy looks up an auth strategy by name.
func (d Deps) strategy(name string) (adapter.ClusterAuthStrategy, error) {
	st, ok := d.Strategies[name]
	if !ok {
		return nil, fail(http.StatusUnprocessableEntity, "auth strategy %q is not available", name)
	}
	return st, nil
}

// ValidateConfig checks an auth config before it is stored: it must be a
// JSON object (or empty or null), and a strategy that implements
// adapter.ConfigValidator must accept it. The error is a 422 and names no
// value from the config.
func (d Deps) ValidateConfig(strategy string, config json.RawMessage) error {
	st, err := d.strategy(strategy)
	if err != nil {
		return err
	}
	if err := adapter.DecodeConfig(config, &map[string]json.RawMessage{}); err != nil {
		return fail(http.StatusUnprocessableEntity, "auth.config must be a JSON object")
	}
	if v, ok := st.(adapter.ConfigValidator); ok {
		if err := v.ValidateConfig(config); err != nil {
			return fail(http.StatusUnprocessableEntity, "%v", err)
		}
	}
	return nil
}

// builtin is the inventory of a cluster whose request gave its data.
const builtin = "builtin"

// ErrUnknownInventory means no inventory has the name.
var ErrUnknownInventory = errors.New("no such inventory")

// fromInventory reports whether an inventory has the data of cl.
func fromInventory(cl store.Cluster) bool {
	return cl.InventorySource != "" && cl.InventorySource != builtin
}

// NoKubeconfig says why Deps.Kubeconfig gave nothing for cl.
func NoKubeconfig(cl store.Cluster) string {
	if fromInventory(cl) {
		return fmt.Sprintf("inventory %s has none for the cluster", cl.InventorySource)
	}
	return "nothing gives one for the cluster"
}

// ErrNotRotator means the cluster's strategy cannot rotate its token. Callers
// map it to 409.
var ErrNotRotator = errors.New("auth strategy has no token rotation")

// prepared is a strategy with the input it needs to run.
type prepared struct {
	strategy adapter.ClusterAuthStrategy
	li       adapter.LoginInput
	ca       []byte
}

func (d Deps) prepare(ctx context.Context, cl store.Cluster, ep adapter.Endpoint, in Input) (prepared, error) {
	if err := CheckOwner(cl); err != nil {
		return prepared{}, err
	}
	strategy, err := d.strategy(cl.AuthStrategy)
	if err != nil {
		return prepared{}, err
	}
	ca, err := d.ca(ctx, ep)
	if err != nil {
		return prepared{}, err
	}
	info := cl.Info()
	info.Endpoint = ep
	li := adapter.LoginInput{Cluster: info, Credentials: d.Creds, Material: in.Material, CA: ca}
	if strategy.NeedsBootstrap() {
		kc, err := d.Kubeconfig(ctx, cl, in)
		var e *Error
		if errors.As(err, &e) {
			return prepared{}, fail(e.Status, "%s; send access.kubeconfig", e.Msg)
		}
		if err != nil {
			return prepared{}, err
		}
		if len(kc) == 0 {
			return prepared{}, fail(http.StatusUnprocessableEntity, "admin kubeconfig: %s; send access.kubeconfig", NoKubeconfig(cl))
		}
		li.Kubeconfig = kc
	}
	return prepared{strategy: strategy, li: li, ca: ca}, nil
}

// strategyErr maps a strategy failure to a status. A strategy that needs no
// bootstrap reads only its config, its refs and the material, so its failure
// is bad input. One that bootstraps failed on the cluster, unless it refused the
// kubeconfig.
func (p prepared) strategyErr(err error) error {
	status := http.StatusUnprocessableEntity
	var bad *kubeconfig.Error
	if p.strategy.NeedsBootstrap() && !errors.As(err, &bad) {
		status = http.StatusBadGateway
	}
	return fail(status, "cluster login: %v", err)
}

func (d Deps) result(ctx context.Context, cl store.Cluster, ep adapter.Endpoint, p prepared, cfg api.ClusterConfig) (Result, error) {
	cfg.TLSClientConfig.ServerName = ep.ServerName
	cfg.ProxyURL = ep.ProxyURL
	if p.ca != nil {
		cfg.TLSClientConfig.CAData = p.ca
	}
	hash, err := d.RefsHash(ctx, cl, ep)
	if err != nil {
		return Result{}, err
	}
	return Result{Config: cfg, RefsHash: hash, Kubeconfig: p.li.Kubeconfig}, nil
}

// Login builds the ArgoCD login for cl at endpoint ep. ep may differ from
// cl.Endpoint when the endpoint is about to change.
func (d Deps) Login(ctx context.Context, cl store.Cluster, ep adapter.Endpoint, in Input) (Result, error) {
	p, err := d.prepare(ctx, cl, ep, in)
	if err != nil {
		return Result{}, err
	}
	cfg, err := p.strategy.Login(ctx, p.li)
	if err != nil {
		return Result{}, p.strategyErr(err)
	}
	return d.result(ctx, cl, ep, p, cfg)
}

// Rotate is Login for a strategy that is a TokenRotator: it makes a new token
// and returns the login that uses it. The caller calls finish only after
// ArgoCD accepted the login. A strategy without rotation gives ErrNotRotator.
// shared becomes adapter.LoginInput.Shared: see store.SharedServer.
func (d Deps) Rotate(ctx context.Context, cl store.Cluster, ep adapter.Endpoint, in Input, shared string) (Result, adapter.FinishRotation, error) {
	p, err := d.prepare(ctx, cl, ep, in)
	if err != nil {
		return Result{}, nil, err
	}
	rot, ok := p.strategy.(adapter.TokenRotator)
	if !ok {
		return Result{}, nil, ErrNotRotator
	}
	p.li.Shared = shared
	cfg, finish, err := rot.Rotate(ctx, p.li)
	if err != nil {
		return Result{}, nil, p.strategyErr(err)
	}
	res, err := d.result(ctx, cl, ep, p, cfg)
	if err != nil {
		return Result{}, nil, err
	}
	return res, finish, nil
}

// DecodeCA reads the ca_data of an endpoint. Its error starts with the name of
// the field and never holds the value.
func DecodeCA(caData string) ([]byte, error) {
	ca, err := base64.StdEncoding.DecodeString(caData)
	if err != nil {
		return nil, errors.New("ca_data is not base64")
	}
	return ca, nil
}

// ca resolves the endpoint CA: ca_data or ca_ref, not both. nil means the
// endpoint sets none.
func (d Deps) ca(ctx context.Context, ep adapter.Endpoint) ([]byte, error) {
	switch {
	case ep.CAData != "" && ep.CARef != "":
		return nil, fail(http.StatusUnprocessableEntity, "argocd_endpoint: set ca_data or ca_ref, not both")
	case ep.CAData != "":
		ca, err := DecodeCA(ep.CAData)
		if err != nil {
			return nil, fail(http.StatusUnprocessableEntity, "argocd_endpoint.%v", err)
		}
		return ca, nil
	case ep.CARef != "":
		ca, err := d.get(ctx, ep.CARef)
		if err != nil {
			return nil, fail(http.StatusUnprocessableEntity, "argocd_endpoint.ca_ref: %v", err)
		}
		return ca, nil
	}
	return nil, nil
}

func (d Deps) get(ctx context.Context, ref string) ([]byte, error) {
	if d.Creds == nil {
		return nil, fmt.Errorf("no credential store for %s", ref)
	}
	return d.Creds.Get(ctx, ref)
}

// Kubeconfig returns the cluster's admin kubeconfig from the first source that is
// there: the request, the stored kubeconfig_ref, the inventory of the cluster. A
// source that is there and fails is an error, so a broken ref never hides behind
// the inventory. It is nil, nil when no source has one (see NoKubeconfig).
func (d Deps) Kubeconfig(ctx context.Context, cl store.Cluster, in Input) ([]byte, error) {
	if len(in.Kubeconfig) > 0 {
		return in.Kubeconfig, nil
	}
	var access struct {
		KubeconfigRef string `json:"kubeconfig_ref"`
	}
	if len(cl.AccessConfig) > 0 {
		if err := json.Unmarshal(cl.AccessConfig, &access); err != nil {
			return nil, fmt.Errorf("the stored access config of cluster %s: %w", cl.Name, err)
		}
	}
	if access.KubeconfigRef != "" {
		kc, err := d.get(ctx, access.KubeconfigRef)
		if err != nil {
			return nil, fail(http.StatusUnprocessableEntity, "admin kubeconfig: %v", err)
		}
		return kc, nil
	}
	if !fromInventory(cl) || d.Inventory == nil {
		return nil, nil
	}
	kc, err := d.Inventory.Kubeconfig(ctx, cl.InventorySource, cl.Name)
	if errors.Is(err, ErrUnknownInventory) {
		return nil, fail(http.StatusUnprocessableEntity, "admin kubeconfig: %v", err)
	}
	if err != nil {
		return nil, fail(http.StatusBadGateway, "admin kubeconfig: %v", err)
	}
	return kc, nil
}

// RefsHash is a SHA-256 over the sorted refs the login of cl at ep reads
// (ca_ref, client_cert_ref and the strategy's own refs) and the bytes behind
// each one. It changes when any of those bytes change.
func (d Deps) RefsHash(ctx context.Context, cl store.Cluster, ep adapter.Endpoint) (string, error) {
	set := map[string]bool{}
	for _, r := range []string{ep.CARef, ep.ClientCertRef} {
		if r != "" {
			set[r] = true
		}
	}
	if l, ok := d.Strategies[cl.AuthStrategy].(adapter.RefLister); ok {
		info := cl.Info()
		info.Endpoint = ep
		for _, r := range l.Refs(info) {
			if r != "" {
				set[r] = true
			}
		}
	}
	refs := make([]string, 0, len(set))
	for r := range set {
		refs = append(refs, r)
	}
	sort.Strings(refs)
	h := sha256.New()
	for _, r := range refs {
		v, err := d.get(ctx, r)
		if err != nil {
			return "", fail(http.StatusUnprocessableEntity, "read %s: %v", r, err)
		}
		writeField(h, []byte(r))
		writeField(h, v)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeField writes a length-prefixed field, so "ab"+"c" and "a"+"bc" differ.
func writeField(w io.Writer, b []byte) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(b)))
	_, _ = w.Write(n[:])
	_, _ = w.Write(b)
}
