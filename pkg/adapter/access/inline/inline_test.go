package inline

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

type memStore map[string][]byte

func (m memStore) Scheme() string { return "mem" }
func (m memStore) Get(_ context.Context, ref string) ([]byte, error) {
	v, ok := m[ref]
	if !ok {
		return nil, context.Canceled
	}
	return v, nil
}
func (m memStore) Put(_ context.Context, ref string, v []byte) error { m[ref] = v; return nil }
func (m memStore) Delete(_ context.Context, ref string) error        { delete(m, ref); return nil }

func TestInlinePrefersRequest(t *testing.T) {
	store := memStore{"mem://k": []byte("stored")}
	p := New(store)
	ac, _ := json.Marshal(map[string]string{"kubeconfig_ref": "mem://k"})
	got, err := p.AdminKubeconfig(context.Background(), adapter.ClusterInfo{BootstrapKubeconfig: []byte("request"), AccessConfig: ac})
	if err != nil || string(got) != "request" {
		t.Fatalf("got %q err %v", got, err)
	}
	got, err = p.AdminKubeconfig(context.Background(), adapter.ClusterInfo{AccessConfig: ac})
	if err != nil || string(got) != "stored" {
		t.Fatalf("from ref: got %q err %v", got, err)
	}
	if _, err := p.AdminKubeconfig(context.Background(), adapter.ClusterInfo{}); err == nil {
		t.Fatal("neither: want error")
	}
}

// byName lets the suite find a cluster by name: it sets the access config
// that points at the kubeconfig the factory stored.
type byName struct{ adapter.ClusterAccessProvider }

func (b byName) AdminKubeconfig(ctx context.Context, c adapter.ClusterInfo) ([]byte, error) {
	c.AccessConfig, _ = json.Marshal(map[string]string{"kubeconfig_ref": "mem://" + c.Name})
	return b.ClusterAccessProvider.AdminKubeconfig(ctx, c)
}

func TestInlineConformance(t *testing.T) {
	conformance.ClusterAccessProvider(t, func(_ *testing.T, kubeconfigs map[string][]byte) adapter.ClusterAccessProvider {
		store := ctxStore{}
		for name, kc := range kubeconfigs {
			store["mem://"+name] = kc
		}
		return byName{New(store)}
	})
}

// ctxStore is a memStore that stops on a cancelled context.
type ctxStore map[string][]byte

func (m ctxStore) Scheme() string { return "mem" }
func (m ctxStore) Get(ctx context.Context, ref string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v, ok := m[ref]
	if !ok {
		return nil, errors.New("not found")
	}
	return v, nil
}
func (m ctxStore) Put(_ context.Context, ref string, v []byte) error { m[ref] = v; return nil }
func (m ctxStore) Delete(_ context.Context, ref string) error        { delete(m, ref); return nil }
