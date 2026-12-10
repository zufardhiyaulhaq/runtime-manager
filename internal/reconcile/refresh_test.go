package reconcile_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

const (
	caRef    = "db://clusters/c1/ca"
	tokenRef = "db://clusters/c1/token"
	postPath = "POST /api/v1/clusters"
)

// countingCreds counts Get calls.
type countingCreds struct {
	adapter.CredentialStore
	gets atomic.Int64
}

func (c *countingCreds) Get(ctx context.Context, ref string) ([]byte, error) {
	c.gets.Add(1)
	return c.CredentialStore.Get(ctx, ref)
}

// refreshCluster makes c1 a provided-token cluster whose CA is a ref. With
// refToken the token is a ref too; without it, the login needs inline material.
func (e *env) refreshCluster(refToken bool) {
	e.t.Helper()
	if err := e.creds.Put(bg, caRef, []byte("ca-one")); err != nil {
		e.t.Fatal(err)
	}
	cfg := `{}`
	if refToken {
		if err := e.creds.Put(bg, tokenRef, []byte("tok-one")); err != nil {
			e.t.Fatal(err)
		}
		cfg = `{"token_ref":"` + tokenRef + `"}`
	}
	storetest.Exec(e.t, e.store, `UPDATE clusters SET auth_strategy = 'provided-token', auth_config = $1, argocd_endpoint = $2 WHERE name = 'c1'`,
		cfg, `{"server":"https://10.0.0.10:6443","ca_ref":"`+caRef+`"}`)
}

func (e *env) caAtArgoCD() string {
	for _, c := range e.argo.ClustersNamed("c1") {
		return string(c.Config.TLSClientConfig.CAData)
	}
	return ""
}

func (e *env) lastError() string {
	cl, err := e.store.GetCluster(bg, "c1")
	if err != nil {
		e.t.Fatal(err)
	}
	return cl.LastError
}

func TestRefreshPushesChangedCA(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	e.refreshCluster(true)
	e.start()
	// The first pass stores the hash of the M1-style row and pushes nothing.
	waitFor(t, 5*time.Second, "hash stored", func() bool {
		cl, _ := e.store.GetCluster(bg, "c1")
		return cl.RefsHash != ""
	})
	if e.argo.Calls(postPath) != 0 {
		t.Fatalf("first pass pushed: %v", e.argo.ClusterCalls())
	}
	if err := e.creds.Put(bg, caRef, []byte("ca-two")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "new CA in ArgoCD", func() bool { return e.caAtArgoCD() == "ca-two" })
	waitFor(t, 5*time.Second, "audit row", func() bool {
		rows, _, err := e.store.ListAudit(bg, store.AuditFilter{Object: "cluster/c1"}, store.Page{})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Action == "refresh-login" && r.Actor == "system:refresh" {
				return true
			}
		}
		return false
	})
}

func TestRefreshNoChangeNoPush(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 10 * time.Millisecond})
	e.refreshCluster(true)
	e.start()
	waitFor(t, 5*time.Second, "hash stored", func() bool {
		cl, _ := e.store.GetCluster(bg, "c1")
		return cl.RefsHash != ""
	})
	time.Sleep(600 * time.Millisecond) // several passes, each one due
	if n := e.argo.Calls(postPath); n != 0 {
		t.Errorf("POST %d times, want 0: %v", n, e.argo.ClusterCalls())
	}
}

func TestRefreshCannotRebuildLogin(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	e.refreshCluster(false)
	e.addon("grafana", "cascade")
	e.start()
	waitFor(t, 5*time.Second, "hash stored", func() bool {
		cl, _ := e.store.GetCluster(bg, "c1")
		return cl.RefsHash != ""
	})
	old, _ := e.store.GetCluster(bg, "c1")
	if err := e.creds.Put(bg, caRef, []byte("ca-two")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "last_error", func() bool {
		return strings.Contains(e.lastError(), "call PUT argocd-auth with material")
	})
	cur, _ := e.store.GetCluster(bg, "c1")
	if cur.RefsHash != old.RefsHash {
		t.Error("refs_hash changed; the error would go away")
	}
	if n := e.argo.Calls(postPath); n != 0 {
		t.Errorf("POST %d times, want 0", n)
	}
	// Instances of the cluster still reconcile.
	e.put("grafana", nil)
	waitFor(t, 5*time.Second, "application", func() bool { _, ok := e.app("c1-grafana"); return ok })
}

func TestRefreshRespectsInterval(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: time.Hour})
	cc := &countingCreds{CredentialStore: e.creds}
	e.deps.Login.Creds = cc
	e.refreshCluster(true)
	e.start()
	waitFor(t, 5*time.Second, "hash stored", func() bool {
		cl, _ := e.store.GetCluster(bg, "c1")
		return cl.RefsHash != ""
	})
	first := cc.gets.Load()
	time.Sleep(600 * time.Millisecond) // about 5 more passes
	if got := cc.gets.Load(); got != first || first != 2 {
		t.Errorf("refs read %d times then %d, want 2 (ca and token) once", first, got)
	}
}
