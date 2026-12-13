package clusterlogin_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/inline"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/satoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/db"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

var ctx = context.Background()

// stub is a strategy that needs no bootstrap. It keeps the input it got and
// lists refs as a RefLister.
type stub struct {
	refs []string
	got  *adapter.LoginInput
}

func (s stub) Name() string         { return "stub" }
func (s stub) NeedsBootstrap() bool { return false }
func (s stub) Refs(adapter.ClusterInfo) []string {
	return s.refs
}
func (s stub) Login(_ context.Context, in adapter.LoginInput) (api.ClusterConfig, error) {
	if s.got != nil {
		*s.got = in
	}
	return api.ClusterConfig{BearerToken: "tok"}, nil
}

func dbCreds(t *testing.T) adapter.CredentialStore {
	t.Helper()
	st := storetest.New(t)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	c, err := db.New(st.Pool(), key)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func cluster(strategy string) store.Cluster {
	return store.Cluster{Name: "c1", AuthStrategy: strategy, AuthConfig: json.RawMessage(`{}`), AccessProvider: "inline", AccessConfig: json.RawMessage(`{}`)}
}

func TestLoginCAFromRef(t *testing.T) {
	creds := dbCreds(t)
	if err := creds.Put(ctx, "db://clusters/c1/ca", []byte("ref-ca-pem")); err != nil {
		t.Fatal(err)
	}
	var got adapter.LoginInput
	d := clusterlogin.Deps{Strategies: map[string]adapter.ClusterAuthStrategy{"stub": stub{got: &got}}, Creds: creds}
	ep := adapter.Endpoint{Server: "https://10.0.0.10:6443", CARef: "db://clusters/c1/ca", ServerName: "c1.example.com", ProxyURL: "http://proxy:3128"}
	res, err := d.Login(ctx, cluster("stub"), ep, clusterlogin.Input{})
	if err != nil {
		t.Fatal(err)
	}
	tls := res.Config.TLSClientConfig
	if string(tls.CAData) != "ref-ca-pem" || tls.ServerName != "c1.example.com" || res.Config.ProxyURL != "http://proxy:3128" || res.Config.BearerToken != "tok" {
		t.Errorf("config = %+v", res.Config)
	}
	if string(got.CA) != "ref-ca-pem" || got.Cluster.Endpoint.CARef != ep.CARef {
		t.Errorf("strategy input CA %q endpoint %+v", got.CA, got.Cluster.Endpoint)
	}
	if res.RefsHash == "" {
		t.Error("refs hash is empty")
	}
}

func TestLoginCADataAndRef422(t *testing.T) {
	d := clusterlogin.Deps{Strategies: map[string]adapter.ClusterAuthStrategy{"stub": stub{}}}
	ep := adapter.Endpoint{Server: "https://10.0.0.10:6443", CAData: "Y2E=", CARef: "db://clusters/c1/ca"}
	_, err := d.Login(ctx, cluster("stub"), ep, clusterlogin.Input{})
	var e *clusterlogin.Error
	if !errors.As(err, &e) || e.Status != 422 {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginNeedsKubeconfig422(t *testing.T) {
	creds := dbCreds(t)
	sa := satoken.New(satoken.Options{TokenWait: time.Second, Clientset: func([]byte) (kubernetes.Interface, error) { return fake.NewSimpleClientset(), nil }})
	d := clusterlogin.Deps{
		Strategies: map[string]adapter.ClusterAuthStrategy{"serviceaccount-token": sa},
		Access:     map[string]adapter.ClusterAccessProvider{"inline": inline.New(creds)},
		Creds:      creds,
	}
	_, err := d.Login(ctx, cluster("serviceaccount-token"), adapter.Endpoint{Server: "https://10.0.0.10:6443"}, clusterlogin.Input{})
	var e *clusterlogin.Error
	if !errors.As(err, &e) || e.Status != 422 || !strings.Contains(e.Msg, "send access.kubeconfig") {
		t.Fatalf("err = %v", err)
	}
}

func TestRefsHashChangesWithRefBytes(t *testing.T) {
	creds := dbCreds(t)
	_ = creds.Put(ctx, "db://clusters/c1/ca", []byte("ca-1"))
	_ = creds.Put(ctx, "db://clusters/c1/token", []byte("token-1"))
	d := clusterlogin.Deps{Strategies: map[string]adapter.ClusterAuthStrategy{"stub": stub{refs: []string{"db://clusters/c1/token"}}}, Creds: creds}
	ep := adapter.Endpoint{Server: "https://10.0.0.10:6443", CARef: "db://clusters/c1/ca"}
	h1, err := d.RefsHash(ctx, cluster("stub"), ep)
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := d.RefsHash(ctx, cluster("stub"), ep)
	if h1 == "" || h1 != h2 {
		t.Fatalf("unchanged refs: %q vs %q", h1, h2)
	}
	_ = creds.Put(ctx, "db://clusters/c1/token", []byte("token-2"))
	h3, _ := d.RefsHash(ctx, cluster("stub"), ep)
	if h3 == h1 {
		t.Error("hash did not change with the token bytes")
	}
	_ = creds.Put(ctx, "db://clusters/c1/ca", []byte("ca-2"))
	if h4, _ := d.RefsHash(ctx, cluster("stub"), ep); h4 == h3 {
		t.Error("hash did not change with the CA bytes")
	}
}

// An adopted cluster has no strategy here: each lookup says so.
func TestAdoptedClusterHasNoLogin(t *testing.T) {
	d := clusterlogin.Deps{Strategies: map[string]adapter.ClusterAuthStrategy{"stub": stub{}}}
	cl := cluster(clusterlogin.StrategyExternal)
	ep := adapter.Endpoint{Server: "https://10.0.0.10:6443"}
	_, loginErr := d.Login(ctx, cl, ep, clusterlogin.Input{})
	_, _, rotateErr := d.Rotate(ctx, cl, ep, clusterlogin.Input{})
	for name, err := range map[string]error{"login": loginErr, "rotate": rotateErr, "config": d.ValidateConfig(clusterlogin.StrategyExternal, nil)} {
		var le *clusterlogin.Error
		if !errors.As(err, &le) || le.Status != 409 || !strings.Contains(le.Msg, "adopted") {
			t.Errorf("%s: %v, want 409 that says adopted", name, err)
		}
	}
	if _, err := d.RefsHash(ctx, cl, ep); err != nil {
		t.Errorf("refs hash: %v, want the hash of no refs", err)
	}
}
