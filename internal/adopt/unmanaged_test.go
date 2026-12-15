package adopt_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adopt"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

type reg struct{ fake *argocdfake.Server }

func (r reg) List(context.Context) ([]adapter.ArgoCDInstance, error) { return nil, nil }
func (r reg) Get(_ context.Context, name string) (adapter.ArgoCDInstance, error) {
	if name != "a1" {
		return adapter.ArgoCDInstance{}, store.ErrNotFound
	}
	return adapter.ArgoCDInstance{Name: name, URL: r.fake.URL(), Token: "argo-token"}, nil
}

func newService(t *testing.T) (*adopt.Service, *argocdfake.Server, *store.Store) {
	t.Helper()
	st := storetest.New(t)
	fake := argocdfake.New("argo-token")
	t.Cleanup(fake.Close)
	return &adopt.Service{Store: st, Registry: reg{fake}, NewArgoCD: func(i adapter.ArgoCDInstance) *argocd.Client {
		return argocd.New(i, http.DefaultClient)
	}}, fake, st
}

func status(err error) int {
	var e *adopt.Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// Find gives the record, with the same verdict the list gives it.
func TestFind(t *testing.T) {
	svc, fake, st := newService(t)
	ctx := context.Background()
	err := st.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.CreateArgoCDInstance(store.ArgoCDInstance{Name: "a1", URL: fake.URL()}); err != nil {
			return err
		}
		_, err := tx.UpsertCluster(store.Cluster{Name: "live", ArgoCDInstance: "a1", Endpoint: adapter.Endpoint{Server: "https://10.0.0.1:6443"}, AuthStrategy: "external", State: store.ClusterReady})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	fake.PutCluster(api.Cluster{Name: "live", Server: "https://10.0.0.1:6443"})
	fake.PutCluster(api.Cluster{Name: "free", Server: "https://10.0.0.2:6443", Labels: map[string]string{"env": "prod"}})

	r, err := svc.Find(ctx, "a1", "free")
	if err != nil || !r.Adoptable || r.Cluster.Labels["env"] != "prod" {
		t.Errorf("free: %+v, %v", r, err)
	}
	if _, err := svc.Find(ctx, "a1", "live"); status(err) != 409 {
		t.Errorf("managed: %v, want 409", err)
	}
	if _, err := svc.Find(ctx, "a1", "missing"); status(err) != 404 {
		t.Errorf("missing: %v, want 404", err)
	}
	if _, err := svc.Find(ctx, "nope", "free"); status(err) != 404 {
		t.Errorf("unknown instance: %v, want 404", err)
	}
}

// The row of a half-done adopt does not stop Find, so the next call can finish
// it. It still hides the record from the list. Every other live row stops it.
func TestFindHalfDoneAdopt(t *testing.T) {
	svc, fake, st := newService(t)
	ctx := context.Background()
	put := func(state, origin string) {
		t.Helper()
		if err := st.InTx(ctx, func(tx *store.Tx) error {
			_, err := tx.UpsertCluster(store.Cluster{Name: "c1", ArgoCDInstance: "a1", Endpoint: adapter.Endpoint{Server: "https://10.0.0.1:6443"}, AuthStrategy: "external", State: state, Origin: origin})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.InTx(ctx, func(tx *store.Tx) error {
		_, err := tx.CreateArgoCDInstance(store.ArgoCDInstance{Name: "a1", URL: fake.URL()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fake.PutCluster(api.Cluster{Name: "c1", Server: "https://10.0.0.1:6443"})
	put(store.ClusterOnboarding, store.OriginAdopted)
	if r, err := svc.Find(ctx, "a1", "c1"); err != nil || !r.Adoptable {
		t.Errorf("half-done adopt: %+v, %v", r.Candidate, err)
	}
	if items, err := svc.Unmanaged(ctx, "a1"); err != nil || len(items) != 0 {
		t.Errorf("list = %v, %v, want it hidden", items, err)
	}
	// An onboarding that made no record owns nothing: free to adopt. Once it
	// may have made one, it is live.
	put(store.ClusterOnboarding, store.OriginOnboarded)
	if r, err := svc.Find(ctx, "a1", "c1"); err != nil || !r.Adoptable {
		t.Errorf("onboarding with no record: %+v, %v", r.Candidate, err)
	}
	if items, err := svc.Unmanaged(ctx, "a1"); err != nil || len(items) != 1 || !items[0].Adoptable {
		t.Errorf("list = %v, %v, want c1 adoptable", items, err)
	}
	c1, err := st.GetCluster(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetRecordServers(ctx, c1, []string{"https://10.0.0.1:6443"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{store.ClusterOnboarding, store.OriginOnboarded}, {store.ClusterReady, store.OriginAdopted}} {
		put(c[0], c[1])
		if _, err := svc.Find(ctx, "a1", "c1"); status(err) != 409 {
			t.Errorf("%v: %v, want 409", c, err)
		}
	}
}
