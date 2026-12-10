package inline

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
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
