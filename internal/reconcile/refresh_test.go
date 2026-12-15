package reconcile_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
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
	storetest.Exec(e.t, e.store, `UPDATE clusters SET auth_strategy = 'provided-token', auth_config = $1, argocd_endpoint = $2, record_servers = '{https://10.0.0.10:6443}' WHERE name = 'c1'`,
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
	if got := e.lastError(); !strings.HasPrefix(got, "credential refresh: ") ||
		!strings.Contains(got, "a ref changed, but this login needs inline material: call PUT argocd-auth with material") {
		t.Errorf("last_error = %q", got)
	}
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

func (e *env) checkedAt() time.Time {
	cl, err := e.store.GetCluster(bg, "c1")
	if err != nil {
		e.t.Fatal(err)
	}
	if cl.RefsCheckedAt == nil {
		return time.Time{}
	}
	return *cl.RefsCheckedAt
}

func (e *env) storedHash() {
	e.t.Helper()
	waitFor(e.t, 5*time.Second, "hash stored", func() bool {
		cl, _ := e.store.GetCluster(bg, "c1")
		return cl.RefsHash != ""
	})
}

func TestRefreshKeepsForeignLastError(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	e.refreshCluster(true)
	e.start()
	e.storedHash()
	const foreign = "new endpoint is live; old record at https://x was not deleted"
	storetest.Exec(t, e.store, `UPDATE clusters SET last_error = $1 WHERE name = 'c1'`, foreign)
	before := e.checkedAt()
	waitFor(t, 5*time.Second, "another check", func() bool { return e.checkedAt().After(before) })
	if got := e.lastError(); got != foreign {
		t.Errorf("last_error = %q, want it unchanged", got)
	}
}

func TestRefreshClearsOwnError(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	e.refreshCluster(true)
	e.start()
	e.storedHash()
	storetest.Exec(t, e.store, `UPDATE clusters SET last_error = $1 WHERE name = 'c1'`, "credential refresh: anything")
	waitFor(t, 5*time.Second, "error cleared", func() bool { return e.lastError() == "" })
}

func TestRefreshSkipsWhenLocked(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	cc := &countingCreds{CredentialStore: e.creds}
	e.deps.Login.Creds = cc
	e.refreshCluster(true)
	e.start()
	e.storedHash()
	unlock, err := e.store.LockCluster(bg, "c1")
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			unlock()
		}
	}()
	if err := e.creds.Put(bg, caRef, []byte("ca-two")); err != nil {
		t.Fatal(err)
	}
	// A pass that finds the old bytes marks the check without the lock, and
	// that is right. So read the time only after such a pass is over. Passes
	// run one after another and each reads 2 refs, the CA first: the second
	// read from here on is of a later pass, which finds the new bytes.
	reads := cc.gets.Load()
	waitFor(t, 5*time.Second, "a pass that sees the new CA", func() bool { return cc.gets.Load() >= reads+2 })
	before := e.checkedAt()
	reads = cc.gets.Load()
	waitFor(t, 10*time.Second, "3 more passes while locked", func() bool { return cc.gets.Load() >= reads+8 })
	if n := e.argo.Calls(postPath); n != 0 {
		t.Errorf("POST %d times while locked", n)
	}
	if got := e.checkedAt(); !got.Equal(before) {
		t.Errorf("refs_checked_at moved from %v to %v while locked", before, got)
	}
	if got := e.lastError(); got != "" {
		t.Errorf("last_error = %q", got)
	}
	unlock()
	released = true
	waitFor(t, 5*time.Second, "new CA in ArgoCD", func() bool { return e.caAtArgoCD() == "ca-two" })
}

// The login of an adopted cluster belongs to the owner of its record: its refs
// are not even read. The strategy of the row does not matter.
func TestRefreshSkipsAdopted(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: time.Millisecond})
	cc := &countingCreds{CredentialStore: e.creds}
	e.deps.Login.Creds = cc
	e.refreshCluster(true)
	storetest.Exec(t, e.store, `UPDATE clusters SET origin = 'adopted', refs_hash = 'of-old-bytes' WHERE name = 'c1'`)
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: "https://10.0.0.10:6443", Config: api.ClusterConfig{BearerToken: "owner"}})
	m := reconcile.New(e.deps)
	client := e.deps.NewArgoCD(adapter.ArgoCDInstance{Name: "a1", URL: e.argo.URL(), Token: "argo-token"})
	cl, err := e.store.GetCluster(bg, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Refresh(bg, client, cl); err != nil {
		t.Fatal(err)
	}
	if n := cc.gets.Load(); n != 0 {
		t.Errorf("%d refs read, want none", n)
	}
	// The pass read the row before the name got its new life: the row that
	// counts is the one under the lock.
	cl.Origin = store.OriginOnboarded
	if err := m.Refresh(bg, client, cl); err != nil {
		t.Fatal(err)
	}
	if calls := e.argo.ClusterCalls(); len(calls) != 0 {
		t.Errorf("calls = %v, want none", calls)
	}
	if got, _ := e.store.GetCluster(bg, "c1"); got.RefsHash != "of-old-bytes" || got.RefsCheckedAt != nil || got.LastError != "" {
		t.Errorf("the refresh wrote the row: hash %q, checked %v, error %q", got.RefsHash, got.RefsCheckedAt, got.LastError)
	}
}

func TestRefreshKeepsLeftoverError(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	e.refreshCluster(true)
	e.start()
	e.storedHash()
	const other = "https://10.0.0.99:6443"
	storetest.Exec(t, e.store, `UPDATE clusters SET record_servers = record_servers || $1`, []string{other})
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: other})
	e.argo.FailClusterDelete(other)
	if err := e.creds.Put(bg, caRef, []byte("ca-two")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "leftover error", func() bool {
		return strings.Contains(e.lastError(), "old record at "+other+" was not deleted")
	})
	if got := e.lastError(); strings.HasPrefix(got, "credential refresh: ") {
		t.Errorf("last_error = %q, must not be a refresh error", got)
	}
	if e.caAtArgoCD() != "ca-two" {
		t.Errorf("CA at ArgoCD = %q", e.caAtArgoCD())
	}
	want := e.lastError()
	before := e.checkedAt()
	waitFor(t, 5*time.Second, "later check", func() bool { return e.checkedAt().After(before) })
	time.Sleep(200 * time.Millisecond)
	if got := e.lastError(); got != want {
		t.Errorf("last_error = %q, want %q kept", got, want)
	}
}

func TestRefreshDoesNotOverwriteNewerRow(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	e.refreshCluster(true)
	m := reconcile.New(e.deps)
	snap, err := e.store.GetCluster(bg, "c1") // refs_hash is empty here
	if err != nil {
		t.Fatal(err)
	}
	err = e.store.InTx(bg, func(tx *store.Tx) error {
		if _, err := tx.SetClusterLogin("c1", snap.Endpoint, snap.AuthConfig, "newer-hash"); err != nil {
			return err
		}
		_, err := tx.SetClusterError("c1", "an error from another flow")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Refresh(bg, nil, snap); err != nil {
		t.Fatal(err)
	}
	cur, _ := e.store.GetCluster(bg, "c1")
	if cur.RefsHash != "newer-hash" || cur.LastError != "an error from another flow" {
		t.Errorf("row = hash %q, last_error %q; the stale snapshot overwrote it", cur.RefsHash, cur.LastError)
	}
}

// ArgoCD answers 504 with its own error body when it cannot reach a target
// while saving a cluster record. That is one cluster's problem: the refresh
// shows it on that cluster, and the worker goes on with the other clusters.
func TestRefreshUnreachableTargetIsPerCluster(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	e.refreshCluster(true)
	storetest.Exec(t, e.store, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state, labels) VALUES ('c2', 'a1', 'serviceaccount-token', 'READY', '{}')`)
	e.addon("a", "cascade")
	e.put("a", nil)
	e.start()
	e.storedHash()
	waitFor(t, 5*time.Second, "c1-a applied", func() bool { _, ok := e.app("c1-a"); return ok })
	e.healthy("c1-a")
	waitFor(t, 5*time.Second, "c1 a READY", func() bool {
		a, _ := e.store.GetInstance(bg, "c1", "a")
		return a.State == store.StateReady
	})

	e.argo.UnreachableServer("https://10.0.0.10:6443")
	if err := e.creds.Put(bg, caRef, []byte("ca-two")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "c1 last_error from the refresh", func() bool {
		msg := e.lastError()
		return strings.HasPrefix(msg, "credential refresh: ") && strings.Contains(msg, "server version")
	})
	// The worker still runs: an install on c2 after the failure is applied.
	_, _, _, err := e.svc.Put(bg, admin, "c2", "a", instances.PutRequest{Addon: "a"}, nil, instances.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "c2-a applied", func() bool { _, ok := e.app("c2-a"); return ok })
	// And ArgoCD was not treated as down: c1's instance kept its state.
	if a, _ := e.store.GetInstance(bg, "c1", "a"); a.State != store.StateReady || a.Health == "Unknown" {
		t.Fatalf("c1 a = %s/%s, want READY and not Unknown", a.State, a.Health)
	}
}

// A failed refresh must not overwrite an error another flow set, such as the
// D11 leftover message. Otherwise the next good check clears the refresh
// error and the leftover signal is gone.
func TestRefreshFailureKeepsLeftoverMessage(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	e.refreshCluster(true)
	e.start()
	e.storedHash()
	leftover := clusterlogin.LeftoverMessage([]string{"https://10.0.0.99:6443"}, nil)
	storetest.Exec(t, e.store, `UPDATE clusters SET last_error = $1 WHERE name = 'c1'`, leftover)
	// The CA ref goes away: the refs cannot be read, so the refresh fails.
	if err := e.creds.Delete(bg, caRef); err != nil {
		t.Fatal(err)
	}
	before := e.checkedAt()
	waitFor(t, 5*time.Second, "failed check", func() bool { return e.checkedAt().After(before) })
	if got := e.lastError(); got != leftover {
		t.Errorf("after a failed refresh last_error = %q, want the leftover message", got)
	}
	// The ref comes back with the same bytes: the next check succeeds.
	if err := e.creds.Put(bg, caRef, []byte("ca-one")); err != nil {
		t.Fatal(err)
	}
	before = e.checkedAt()
	waitFor(t, 5*time.Second, "good check", func() bool { return e.checkedAt().After(before) })
	time.Sleep(200 * time.Millisecond)
	if got := e.lastError(); got != leftover {
		t.Errorf("after a good refresh last_error = %q, want the leftover message", got)
	}
}

// A pushed CA leaves the record of someone else with the same name, and says
// that it is there. Later checks keep the message until that record is gone.
func TestRefreshKeepsForeignRecord(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	e.refreshCluster(true)
	const team = "https://10.0.0.99:6443"
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: "https://10.0.0.10:6443"})
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: team, Config: api.ClusterConfig{BearerToken: "team"}})
	e.start()
	e.storedHash()
	if err := e.creds.Put(bg, caRef, []byte("ca-two")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "new CA in ArgoCD", func() bool {
		return string(e.argo.Clusters()["https://10.0.0.10:6443"].Config.TLSClientConfig.CAData) == "ca-two"
	})
	const want = "cluster record: another ArgoCD record named c1 is at " + team + "; runtime-manager cannot prove that it made it, so it leaves it there; Applications that use the name can fail until one of them is gone; if nobody else uses that record, for example because an endpoint change that failed made it, delete it in ArgoCD by its server"
	waitFor(t, 5*time.Second, "the message", func() bool { return e.lastError() == want })
	if got := e.argo.Clusters()[team]; got.Config.BearerToken != "team" {
		t.Errorf("the team's record changed (there: %v)", got.Server != "")
	}
	before := e.checkedAt()
	waitFor(t, 5*time.Second, "later check", func() bool { return e.checkedAt().After(before) })
	if got := e.lastError(); got != want {
		t.Errorf("last_error = %q", got)
	}
	client := e.deps.NewArgoCD(adapter.ArgoCDInstance{Name: "a1", URL: e.argo.URL(), Token: "argo-token"})
	if err := client.DeleteClusterByServer(bg, team); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "no message", func() bool { return e.lastError() == "" })
}

// Someone else's record with our name at our server: the push is refused and
// the cluster says why.
func TestRefreshRefusesForeignRecordAtOurServer(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: 50 * time.Millisecond})
	e.refreshCluster(true)
	storetest.Exec(t, e.store, `UPDATE clusters SET record_servers = '{}', refs_hash = 'of-old-bytes'`)
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: "https://10.0.0.10:6443", Config: api.ClusterConfig{BearerToken: "team"}})
	e.start()
	waitFor(t, 5*time.Second, "the refusal", func() bool {
		return strings.HasPrefix(e.lastError(), "credential refresh: ") && strings.Contains(e.lastError(), "cannot prove")
	})
	if n := e.argo.Calls(postPath); n != 0 || e.argo.Clusters()["https://10.0.0.10:6443"].Config.BearerToken != "team" {
		t.Errorf("%d creates sent, want none and the record unchanged", n)
	}
}

// The check for such a record reads the cluster list of an ArgoCD instance
// once per pass, not once per cluster, and not before it is due again.
func TestForeignRecordCheckReadsOneList(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: time.Hour})
	advance := e.clock()
	for i := range 5 {
		storetest.Exec(t, e.store, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ($1, 'a1', 'provided-token', 'READY')`, fmt.Sprintf("d%d", i))
	}
	// The read of the version filters by server.
	storetest.Exec(t, e.store, `UPDATE clusters SET k8s_version = '1.31', k8s_version_checked_at = now() + interval '1 day'`)
	m := reconcile.New(e.deps)
	for i, want := range []int{1, 1, 2} {
		if i == 2 {
			advance(2 * time.Hour)
		}
		e.pass(m)
		if n := e.argo.Calls("GET /api/v1/clusters"); n != want {
			t.Errorf("after pass %d: %d lists, want %d", i+1, n, want)
		}
	}
}

// A move that ended after the pass read the row changes which records are
// ours. The check then says nothing: it would call our own record foreign.
func TestForeignRecordCheckSkipsAChangedRow(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: time.Hour})
	const old, next = "https://10.0.0.10:6443", "https://10.0.0.11:6443"
	storetest.Exec(t, e.store, `UPDATE clusters SET argocd_endpoint = $1, record_servers = $2`, `{"server":"`+old+`"}`, []string{next})
	snap, err := e.store.GetCluster(bg, "c1")
	if err != nil {
		t.Fatal(err)
	}
	snap.RecordServers = []string{old}
	m := reconcile.New(e.deps)
	check := func(cl store.Cluster) string {
		t.Helper()
		list := func() ([]api.Cluster, error) {
			return []api.Cluster{{Name: "c1", Server: next}, {Name: "c1", Server: old}}, nil
		}
		if err := m.CheckRecords(bg, list, cl); err != nil {
			t.Fatal(err)
		}
		return e.lastError()
	}
	if got := check(snap); got != "" {
		t.Errorf("last_error = %q, want none", got)
	}
	snap.RecordServers = []string{next}
	if got := check(snap); strings.Contains(got, "another ArgoCD record") || !strings.Contains(got, "(record_servers) has "+next+" and not "+old+",") {
		t.Errorf("the record at the cluster's own server: last_error = %q, want the gap in record_servers", got)
	}
}

// While a server of record_servers is not the one of the cluster, ArgoCD can save
// a record there at any time, so every pass looks. A push that ends this changes
// record_servers, and then the next pass looks once more.
func TestLeftoverRecordCheck(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: time.Hour})
	e.clock() // it stands still
	const own, other, team = "https://10.0.0.10:6443", "https://10.0.0.11:6443", "https://10.0.0.99:6443"
	storetest.Exec(t, e.store, `UPDATE clusters SET argocd_endpoint = $1`, `{"server":"`+own+`/"}`)
	m := reconcile.New(e.deps)
	lists := 0
	check := func(servers []string, at ...string) string {
		t.Helper()
		storetest.Exec(t, e.store, `UPDATE clusters SET record_servers = $1`, servers)
		cl, err := e.store.GetCluster(bg, "c1")
		if err != nil {
			t.Fatal(err)
		}
		list := func() ([]api.Cluster, error) {
			lists++
			recs := []api.Cluster{{Name: "c2", Server: "https://10.0.0.50:6443"}}
			for _, s := range at {
				recs = append(recs, api.Cluster{Name: "c1", Server: s})
			}
			return recs, nil
		}
		if err := m.CheckRecords(bg, list, cl); err != nil {
			t.Fatal(err)
		}
		return e.lastError()
	}
	const two = "cluster record: there are 2 records named c1 in ArgoCD, at " + own + " and " + other + ";"
	if got := check([]string{own}, own); got != "" {
		t.Errorf("one record: last_error = %q", got)
	}
	const reserved = "cluster record: an endpoint change to " + other + " did not finish, and ArgoCD shows no record there;"
	if got := check([]string{own, other}, own); !strings.HasPrefix(got, reserved) {
		t.Errorf("no leftover yet: last_error = %q, want %q", got, reserved)
	}
	// A list that does not even show the record of the cluster itself.
	if got, hidden := check([]string{own, other}), strings.TrimSuffix(reserved, ";")+", or the ArgoCD token may not read it;"; !strings.HasPrefix(got, hidden) {
		t.Errorf("no record at all: last_error = %q, want %q", got, hidden)
	}
	if got := check([]string{own, other, team}, own, other); !strings.HasPrefix(got, two) || !strings.Contains(got, "; an endpoint change to "+team+" did not finish") {
		t.Errorf("a leftover and a reserved server: last_error = %q", got)
	}
	leftover := check([]string{own, other}, own, other)
	if !strings.HasPrefix(leftover, two) {
		t.Errorf("last_error = %q, want %q", leftover, two)
	}
	both := check([]string{own, other}, own, other, team)
	if !strings.HasPrefix(both, leftover+"; another ArgoCD record named c1 is at "+team) {
		t.Errorf("last_error = %q, want both problems", both)
	}
	if got := check([]string{own, other}, own, other); got != leftover {
		t.Errorf("after the other team's record is gone: last_error = %q", got)
	}
	note := leftover + "; token rotated; the old token Secret x was kept"
	storetest.Exec(t, e.store, `UPDATE clusters SET last_error = $1`, note)
	if got := check([]string{own, other}, own, other); got != note {
		t.Errorf("the note of a rotation: last_error = %q", got)
	}
	if got := check([]string{own}, own); got != "" {
		t.Errorf("after a push: last_error = %q", got)
	}
	before := lists
	if check([]string{own}, own); lists != before {
		t.Error("a check that is not due read the list")
	}
}

// A refresh while the token may not read or write cluster records fails, and
// the next one works: the cluster still knows its record.
func TestRefreshWithoutPermissionsKeepsRecord(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: time.Hour})
	advance := e.clock()
	e.refreshCluster(true)
	const server = "https://10.0.0.10:6443"
	storetest.Exec(t, e.store, `UPDATE clusters SET refs_hash = 'of-old-bytes'`)
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: server})
	m := reconcile.New(e.deps)
	e.argo.HideClusters(true)
	e.argo.FailNextWith(postPath, 403, 7)
	e.pass(m)
	if got := e.lastError(); !strings.HasPrefix(got, "credential refresh: ArgoCD cluster record: ") {
		t.Errorf("last_error = %q", got)
	}
	if cl, _ := e.store.GetCluster(bg, "c1"); !slices.Equal(cl.RecordServers, []string{server}) {
		t.Errorf("record_servers = %v", cl.RecordServers)
	}
	e.argo.HideClusters(false)
	advance(2 * time.Hour)
	e.pass(m)
	if got := e.lastError(); got != "" || e.caAtArgoCD() != "ca-one" {
		t.Errorf("with the permissions back: last_error %q, CA %q", got, e.caAtArgoCD())
	}
}

// When the list for the check of other records fails, the next pass tries
// again, and one pass logs it once for all clusters.
func TestForeignRecordCheckTriesAgain(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: time.Hour})
	e.clock() // it stands still
	var logs bytes.Buffer
	e.deps.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	for i := range 5 {
		storetest.Exec(t, e.store, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ($1, 'a1', 'provided-token', 'READY')`, fmt.Sprintf("d%d", i))
	}
	storetest.Exec(t, e.store, `UPDATE clusters SET k8s_version = '1.31', k8s_version_checked_at = now() + interval '1 day'`)
	const team = "https://10.0.0.99:6443"
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: team})
	m := reconcile.New(e.deps)
	e.argo.FailNext("GET /api/v1/clusters", 503)
	e.pass(m)
	if n := strings.Count(logs.String(), "injected failure"); n != 1 {
		t.Errorf("the failure is logged %d times, want once", n)
	}
	if got := e.lastError(); got != "" {
		t.Errorf("last_error = %q", got)
	}
	e.pass(m)
	if got := e.lastError(); !strings.HasPrefix(got, "cluster record: ") || !strings.Contains(got, team) {
		t.Errorf("after the next pass: last_error = %q", got)
	}
	before := e.argo.Calls("GET /api/v1/clusters")
	e.pass(m)
	if n := e.argo.Calls("GET /api/v1/clusters"); n != before {
		t.Error("a check that worked ran again before it was due")
	}
}

// The client of a pass can be older than a change of the url. Its login must not go
// to the old address and count as pushed.
func TestRefreshWhileURLChanges(t *testing.T) {
	e := newEnv(t, config.Reconcile{CredentialRefresh: time.Millisecond})
	e.refreshCluster(true)
	storetest.Exec(t, e.store, `UPDATE clusters SET refs_hash = 'of-old-bytes' WHERE name = 'c1'`)
	client := e.deps.NewArgoCD(adapter.ArgoCDInstance{Name: "a1", URL: e.argo.URL(), Token: "argo-token"})
	storetest.Exec(t, e.store, `UPDATE argocd_instances SET url = 'https://argocd.example.com'`)
	cl, err := e.store.GetCluster(bg, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if err := reconcile.New(e.deps).Refresh(bg, client, cl); err == nil || !strings.Contains(err.Error(), "the url of ArgoCD instance a1 changed") {
		t.Errorf("err = %v", err)
	}
	if calls := e.argo.ClusterCalls(); len(calls) != 0 {
		t.Errorf("calls = %v, want none", calls)
	}
	if got, _ := e.store.GetCluster(bg, "c1"); got.RefsHash != "of-old-bytes" || got.LastError != "" {
		t.Errorf("hash %q, error %q: the next pass must try again", got.RefsHash, got.LastError)
	}
}
