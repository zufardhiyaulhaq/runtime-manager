package reconcile_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/metrics"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/registry"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/providedtoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authz/roles"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/db"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/driver/argocdhelm"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

var bg = context.Background()

var admin = adapter.Principal{Subject: "test", Groups: []string{"admins"}}

type env struct {
	creds adapter.CredentialStore
	t     *testing.T
	store *store.Store
	argo  *argocdfake.Server
	svc   *instances.Service
	deps  reconcile.Deps
}

func newEnv(t *testing.T, cfg config.Reconcile) *env {
	t.Helper()
	return newEnvIn(t, storetest.New(t), cfg)
}

// newEnvIn is newEnv in a store that is migrated and empty.
func newEnvIn(t *testing.T, st *store.Store, cfg config.Reconcile) *env {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	creds, err := db.New(st.Pool(), key)
	if err != nil {
		t.Fatal(err)
	}
	argo := argocdfake.New("argo-token")
	t.Cleanup(argo.Close)
	if err := creds.Put(bg, registry.TokenRef("a1"), []byte("argo-token")); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `INSERT INTO argocd_instances (name, url, token_ref) VALUES ('a1', $1, $2)`, argo.URL(), registry.TokenRef("a1"))
	storetest.Exec(t, st, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state, labels) VALUES ('c1', 'a1', 'serviceaccount-token', 'READY', '{"env":"prod"}')`)
	drivers := map[string]adapter.Driver{"argocd-helm": argocdhelm.New()}
	svc := &instances.Service{Store: st, Drivers: drivers, Authorizer: roles.New([]string{"admins"}, nil, nil), NamespaceChart: testChart}
	if cfg.Interval == 0 {
		cfg.Interval = 100 * time.Millisecond
	}
	if cfg.OperationTimeout == 0 {
		cfg.OperationTimeout = time.Minute
	}
	if cfg.MaxBackoff == 0 {
		cfg.MaxBackoff = 200 * time.Millisecond
	}
	e := &env{t: t, store: st, argo: argo, svc: svc, creds: creds}
	e.deps = reconcile.Deps{
		Store: st, Registry: registry.NewBuiltin(st, creds), Instances: svc,
		NewArgoCD: func(i adapter.ArgoCDInstance) *argocd.Client { return argocd.New(i, http.DefaultClient) },
		Login:     clusterlogin.Deps{Strategies: map[string]adapter.ClusterAuthStrategy{"provided-token": providedtoken.New()}, Creds: creds},
		Config:    cfg, Metrics: metrics.New(prometheus.NewRegistry()),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), LeaderRetry: 100 * time.Millisecond,
	}
	return e
}

// addon creates an addon with one default version.
func (e *env) addon(name, policy string, dependsOn ...string) {
	e.t.Helper()
	err := e.store.InTx(bg, func(tx *store.Tx) error {
		if _, err := tx.CreateAddon(store.Addon{Name: name, TargetNamespace: name, UninstallPolicy: policy, DependsOn: dependsOn}); err != nil {
			return err
		}
		_, err := tx.CreateAddonVersion(store.AddonVersion{Addon: name, Version: "1.0.0", Status: "default",
			Artifact: store.Artifact{RepoURL: "https://charts.example.com", Chart: name, TargetRevision: "1.0.0"}})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) put(name string, vals map[string]any) *store.Operation {
	e.t.Helper()
	var ifMatch *int64
	if cur, err := e.store.GetInstance(bg, "c1", name); err == nil {
		ifMatch = &cur.RV
	}
	_, op, _, err := e.svc.Put(bg, admin, "c1", name, instances.PutRequest{Addon: name, Values: vals}, ifMatch, instances.PutOptions{})
	if err != nil {
		e.t.Fatal(err)
	}
	return op
}

func (e *env) start() *reconcile.Manager {
	e.t.Helper()
	m := reconcile.New(e.deps)
	ctx, cancel := context.WithCancel(bg)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _ = m.Run(ctx) }()
	e.t.Cleanup(func() { cancel(); wg.Wait() })
	return m
}

func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (e *env) app(name string) (api.Application, bool) {
	a, ok := e.argo.Apps()[name]
	return a, ok
}

// healthy makes ArgoCD report the app as synced to its current source.
func (e *env) healthy(name string) {
	a, _ := e.app(name)
	e.argo.SetStatus(name, api.ApplicationStatus{
		Sync:   api.SyncStatus{Status: "Synced", ComparedTo: api.ComparedTo{Source: a.Spec.Source}},
		Health: api.HealthStatus{Status: "Healthy"},
	})
}

func (e *env) op(id string) store.Operation {
	o, err := e.store.GetOperation(bg, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return o
}

func TestOnlyOneLeader(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	m1 := reconcile.New(e.deps)
	m2 := reconcile.New(e.deps)
	ctx1, cancel1 := context.WithCancel(bg)
	ctx2, cancel2 := context.WithCancel(bg)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = m1.Run(ctx1) }()
	go func() { defer wg.Done(); _ = m2.Run(ctx2) }()
	defer func() { cancel2(); wg.Wait() }()
	waitFor(t, 5*time.Second, "a leader", func() bool { return m1.IsLeader() || m2.IsLeader() })
	time.Sleep(300 * time.Millisecond)
	if m1.IsLeader() && m2.IsLeader() {
		t.Fatal("two leaders")
	}
	if !m1.IsLeader() {
		m1, m2 = m2, m1
		cancel1, cancel2 = cancel2, cancel1
	}
	cancel1()
	waitFor(t, 10*time.Second, "the other manager to lead", m2.IsLeader)
}

func TestNotifyWakesWorker(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: time.Hour})
	e.addon("a", "cascade")
	m := e.start()
	waitFor(t, 5*time.Second, "leader", m.IsLeader)
	time.Sleep(300 * time.Millisecond) // let the first pass finish
	e.put("a", nil)
	waitFor(t, 2*time.Second, "application c1-a", func() bool { _, ok := e.app("c1-a"); return ok })
	if _, ok := e.argo.Projects()["addons-c1"]; !ok {
		t.Error("project addons-c1 not created")
	}
}

func TestInstallSucceeds(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	op := e.put("a", map[string]any{"replicas": 2})
	e.start()
	waitFor(t, 3*time.Second, "application", func() bool { _, ok := e.app("c1-a"); return ok })
	a, _ := e.app("c1-a")
	if a.Spec.Destination.Name != "c1" || a.Spec.Source.Helm.ValuesObject["replicas"] != float64(2) {
		t.Errorf("app spec = %+v", a.Spec)
	}
	e.healthy("c1-a")
	waitFor(t, 3*time.Second, "SUCCEEDED", func() bool { return e.op(op.ID).State == store.OpSucceeded })
	i, _ := e.store.GetInstance(bg, "c1", "a")
	if i.ObservedGeneration != 1 || i.State != store.StateReady || i.Health != "Healthy" {
		t.Errorf("instance = %+v", i)
	}
}

func TestNoEarlySuccessOnStaleComparedTo(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	op := e.put("a", nil)
	e.start()
	waitFor(t, 3*time.Second, "application", func() bool { _, ok := e.app("c1-a"); return ok })
	a, _ := e.app("c1-a")
	old := a.Spec.Source
	old.TargetRevision = "0.9.0"
	e.argo.SetStatus("c1-a", api.ApplicationStatus{Sync: api.SyncStatus{Status: "Synced", ComparedTo: api.ComparedTo{Source: old}}, Health: api.HealthStatus{Status: "Healthy"}})
	time.Sleep(600 * time.Millisecond)
	if s := e.op(op.ID).State; s != store.OpRunning {
		t.Fatalf("op state = %s, want RUNNING", s)
	}
	if i, _ := e.store.GetInstance(bg, "c1", "a"); i.State == store.StateReady {
		t.Error("instance READY on a stale comparison")
	}
}

func TestWaitsForDependency(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	e.addon("b", "cascade", "a")
	e.put("a", nil)
	opB := e.put("b", nil)
	e.start()
	waitFor(t, 3*time.Second, "c1-a", func() bool { _, ok := e.app("c1-a"); return ok })
	e.argo.SetStatus("c1-a", api.ApplicationStatus{Health: api.HealthStatus{Status: "Progressing"}})
	time.Sleep(400 * time.Millisecond)
	if _, ok := e.app("c1-b"); ok {
		t.Fatal("c1-b created before a is healthy")
	}
	if msg := e.op(opB.ID).Message; !strings.Contains(msg, "waiting for a") {
		t.Errorf("op message = %q", msg)
	}
	e.healthy("c1-a")
	waitFor(t, 3*time.Second, "c1-b", func() bool { _, ok := e.app("c1-b"); return ok })
}

func TestOperationTimeout(t *testing.T) {
	e := newEnv(t, config.Reconcile{OperationTimeout: time.Second})
	e.addon("a", "cascade")
	op := e.put("a", nil)
	e.start()
	waitFor(t, 3*time.Second, "application", func() bool { _, ok := e.app("c1-a"); return ok })
	e.argo.SetStatus("c1-a", api.ApplicationStatus{Health: api.HealthStatus{Status: "Degraded", Message: "image pull failed"}})
	waitFor(t, 5*time.Second, "FAILED", func() bool { return e.op(op.ID).State == store.OpFailed })
	if msg := e.op(op.ID).Message; !strings.Contains(msg, "image pull failed") {
		t.Errorf("message = %q", msg)
	}
}

func TestDriftRewritesApplication(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	e.put("a", map[string]any{"replicas": 2})
	e.start()
	waitFor(t, 3*time.Second, "application", func() bool { _, ok := e.app("c1-a"); return ok })
	a, _ := e.app("c1-a")
	a.Spec.Source.Helm.ValuesObject = map[string]any{"replicas": float64(9)}
	e.argo.PutApp(a)
	waitFor(t, 3*time.Second, "values restored", func() bool {
		a, _ := e.app("c1-a")
		return a.Spec.Source.Helm.ValuesObject["replicas"] == float64(2)
	})
}

func TestUninstallCascadeAndOrphan(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	e.addon("o", "orphan")
	e.put("a", nil)
	e.put("o", nil)
	e.start()
	waitFor(t, 3*time.Second, "apps", func() bool { return len(e.argo.Apps()) == 2 })
	var ops []*store.Operation
	for _, n := range []string{"a", "o"} {
		i, _ := e.store.GetInstance(bg, "c1", n)
		_, op, err := e.svc.Delete(bg, admin, "c1", n, i.RV)
		if err != nil {
			t.Fatal(err)
		}
		ops = append(ops, op)
	}
	waitFor(t, 3*time.Second, "both deleted", func() bool { return len(e.argo.Apps()) == 0 })
	want := map[string]bool{"c1-a": true, "c1-o": false}
	for _, d := range e.argo.Deletes() {
		if want[d.Name] != d.Cascade {
			t.Errorf("delete %s cascade = %v", d.Name, d.Cascade)
		}
	}
	for _, op := range ops {
		waitFor(t, 3*time.Second, "uninstall SUCCEEDED", func() bool { return e.op(op.ID).State == store.OpSucceeded })
	}
	i, _ := e.store.GetInstance(bg, "c1", "a")
	if i.State != store.StateDisabled || i.Desired {
		t.Errorf("instance = %+v", i)
	}
}

// A 404 from something in front of ArgoCD does not finish an uninstall.
func TestUninstallWaitsForProxy404(t *testing.T) {
	for _, tc := range []struct{ name, prefix, call string }{
		{"every call", "/", "GET /api/v1/clusters"},
		{"application", "/api/v1/applications/", "GET /api/v1/applications/c1-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, config.Reconcile{})
			e.addon("a", "cascade")
			install := e.put("a", nil)
			e.start()
			waitFor(t, 3*time.Second, "application", func() bool { _, ok := e.app("c1-a"); return ok })
			e.healthy("c1-a")
			waitFor(t, 3*time.Second, "installed", func() bool { return e.op(install.ID).State == store.OpSucceeded })

			e.argo.ProxyNotFound(tc.prefix)
			i, _ := e.store.GetInstance(bg, "c1", "a")
			_, op, err := e.svc.Delete(bg, admin, "c1", "a", i.RV)
			if err != nil {
				t.Fatal(err)
			}
			start := e.argo.Calls(tc.call)
			waitFor(t, 5*time.Second, "3 passes", func() bool {
				return e.argo.Calls(tc.call) >= start+3 || e.op(op.ID).State != store.OpRunning
			})
			if got := e.op(op.ID); got.State != store.OpRunning {
				t.Errorf("operation = %s %q, want RUNNING", got.State, got.Message)
			}
			if _, ok := e.app("c1-a"); !ok || len(e.argo.Deletes()) != 0 {
				t.Errorf("application there %v, deletes %v", ok, e.argo.Deletes())
			}

			e.argo.EndProxyNotFound()
			waitFor(t, 5*time.Second, "uninstall SUCCEEDED", func() bool { return e.op(op.ID).State == store.OpSucceeded })
			if _, ok := e.app("c1-a"); ok || len(e.argo.Deletes()) != 1 {
				t.Errorf("application there %v, deletes %v, want it gone after 1 delete", ok, e.argo.Deletes())
			}
		})
	}
}

// logLines is a log writer that the manager and the test share.
type logLines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// A 404 on the record list is an error, not "no record yet".
func TestRecordList404IsAnError(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	logs := &logLines{}
	e.deps.Logger = slog.New(slog.NewTextHandler(logs, nil))
	e.argo.FailNextWith("GET /api/v1/clusters", http.StatusNotFound, 5)
	e.start()
	waitFor(t, 3*time.Second, "2 passes", func() bool { return e.argo.Calls("GET /api/v1/projects/addons-c1") >= 2 })
	if got := logs.String(); !strings.Contains(got, "404: injected failure") {
		t.Errorf("the failed list is not reported: %q", got)
	}
}

func TestNeverDeletesUnknownApp(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.argo.PutApp(api.Application{Metadata: api.ObjectMeta{Name: "c1-stray", Namespace: "argocd"}, Spec: api.ApplicationSpec{Project: "addons-c1"}})
	e.start()
	time.Sleep(500 * time.Millisecond)
	if _, ok := e.app("c1-stray"); !ok || len(e.argo.Deletes()) != 0 {
		t.Errorf("stray app touched; deletes = %v", e.argo.Deletes())
	}
}

func TestArgoCDDownMarksUnknown(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	e.put("a", nil)
	e.start()
	waitFor(t, 3*time.Second, "application", func() bool { _, ok := e.app("c1-a"); return ok })
	e.argo.Close()
	waitFor(t, 3*time.Second, "UNKNOWN", func() bool {
		i, _ := e.store.GetInstance(bg, "c1", "a")
		return i.State == store.StateUnknown
	})
	e.addon("b", "cascade")
	_, _, _, err := e.svc.Put(bg, admin, "c1", "b", instances.PutRequest{Addon: "b"}, nil, instances.PutOptions{})
	if err != nil {
		t.Fatalf("write while ArgoCD is down: %v", err)
	}
}

func TestBackoffCapped(t *testing.T) {
	max := 5 * time.Minute
	prev := time.Duration(0)
	for n := 0; n < 20; n++ {
		d := reconcile.Backoff(n, max)
		if d > max || d < prev {
			t.Fatalf("backoff(%d) = %s", n, d)
		}
		prev = d
	}
	if reconcile.Backoff(19, max) != max {
		t.Errorf("backoff does not reach the max")
	}
}

func TestIncompatibleWarning(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	e.put("a", nil)
	err := e.store.InTx(bg, func(tx *store.Tx) error {
		v, err := e.store.GetAddonVersion(bg, "a", "1.0.0")
		if err != nil {
			return err
		}
		v.K8sMin = "1.30"
		_, err = tx.UpdateAddonVersion(v, v.RV)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.start()
	waitFor(t, 3*time.Second, "argocd cluster record", func() bool { return true })
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: "https://10.0.0.10:6443"})
	e.argo.SetClusterInfo("c1", api.ClusterInfo{ServerVersion: "1.28", ConnectionState: api.ConnectionState{Status: "Successful"}})
	waitFor(t, 3*time.Second, "incompatible warning", func() bool {
		i, _ := e.store.GetInstance(bg, "c1", "a")
		b, _ := json.Marshal(i.Warnings)
		return strings.Contains(string(b), "incompatible")
	})
	if c, _ := e.store.GetCluster(bg, "c1"); c.K8sVersion != "1.28" {
		t.Errorf("k8s_version = %q", c.K8sVersion)
	}
}

func TestPurgeOldOperations(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	storetest.Exec(t, e.store, `INSERT INTO operations (kind, cluster, state, finished_at, created_at) VALUES
		('install', 'c1', 'SUCCEEDED', now() - interval '91 days', now() - interval '91 days'),
		('install', 'c1', 'FAILED', now() - interval '89 days', now() - interval '89 days'),
		('install', 'c1', 'RUNNING', NULL, now() - interval '200 days')`)
	m := reconcile.New(e.deps)
	if err := m.Housekeep(bg); err != nil {
		t.Fatal(err)
	}
	var states []string
	rows, _ := e.store.Pool().Query(bg, `SELECT state FROM operations ORDER BY state`)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		states = append(states, s)
	}
	rows.Close()
	if strings.Join(states, ",") != "FAILED,RUNNING" {
		t.Errorf("left = %v", states)
	}
}

func TestVersionReadUsesList(t *testing.T) {
	// The check for other records with the name reads the whole list, once for
	// all clusters. It runs in the first pass and is not due again here.
	e := newEnv(t, config.Reconcile{CredentialRefresh: time.Hour})
	const server = "https://10.0.0.10:6443"
	storetest.Exec(t, e.store, `UPDATE clusters SET argocd_endpoint = $1 WHERE name = 'c1'`, `{"server":"`+server+`"}`)
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: server})
	e.argo.SetClusterInfo("c1", api.ClusterInfo{ServerVersion: "1.31"})
	// Many other clusters: the version read of c1 must not list them all.
	for i := range 3 {
		e.argo.PutCluster(api.Cluster{Name: "other", Server: "https://10.0.1." + string(rune('1'+i)) + ":6443"})
	}
	e.start()
	waitFor(t, 3*time.Second, "k8s version from ArgoCD", func() bool {
		c, _ := e.store.GetCluster(bg, "c1")
		return c.K8sVersion == "1.31"
	})
	calls := e.argo.ClusterCalls()
	list, whole := false, 0
	for _, c := range calls {
		// A list filtered by server: the server is the record key, so
		// ArgoCD returns at most one record.
		if c == "GET /api/v1/clusters?server="+url.QueryEscape(server) {
			list = true
		}
		if c == "GET /api/v1/clusters" {
			whole++
		}
		if strings.HasPrefix(c, "GET /api/v1/clusters/") {
			t.Errorf("GET by name sent: %s", c)
		}
	}
	if !list {
		t.Errorf("no cluster list by server; calls = %v", calls)
	}
	if whole > 1 {
		t.Errorf("the whole list was read for one cluster's version: %v", calls)
	}
}

// fakeEvents counts passes and the most passes that ran at the same time.
type fakeEvents struct {
	passes, running, most atomic.Int32
}

func (f *fakeEvents) Pass(ctx context.Context) error {
	n := f.running.Add(1)
	defer f.running.Add(-1)
	if n > f.most.Load() {
		f.most.Store(n)
	}
	time.Sleep(30 * time.Millisecond) // longer than the interval
	f.passes.Add(1)
	return nil
}

func TestLeaderRunsEventPasses(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: time.Hour})
	ev := &fakeEvents{}
	e.deps.Events = ev
	e.deps.EventsInterval = 10 * time.Millisecond
	m := reconcile.New(e.deps)
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { defer close(done); _ = m.Run(ctx) }()
	waitFor(t, 5*time.Second, "3 event passes", func() bool { return ev.passes.Load() >= 3 })
	if most := ev.most.Load(); most != 1 {
		t.Errorf("%d passes ran at the same time, want 1", most)
	}
	cancel()
	<-done
	after := ev.passes.Load()
	time.Sleep(100 * time.Millisecond)
	if ev.passes.Load() != after || ev.running.Load() != 0 {
		t.Error("event passes go on after the leader stopped")
	}
}

// fakeResync counts the re-reads of each inventory.
type fakeResync struct {
	mu    sync.Mutex
	calls map[string]int
	loops map[string]store.SyncLoop
}

func (f *fakeResync) Resync(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[name]++
	return errors.New("inventory down")
}

func (f *fakeResync) Loops(context.Context) (map[string]store.SyncLoop, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.loops), nil
}

func (f *fakeResync) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func TestLeaderResyncsInventories(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: time.Hour})
	rs := &fakeResync{calls: map[string]int{}, loops: map[string]store.SyncLoop{"fast": {Every: 10 * time.Millisecond}, "slow": {Every: time.Hour}}}
	e.deps.Inventory = rs
	m := reconcile.New(e.deps)
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { defer close(done); _ = m.Run(ctx) }()
	// Each inventory is read once when the leader starts, then on its own
	// interval; an error does not stop the loop.
	waitFor(t, 5*time.Second, "3 re-reads of fast", func() bool { return rs.count("fast") >= 3 })
	waitFor(t, 5*time.Second, "1 re-read of slow", func() bool { return rs.count("slow") >= 1 })
	time.Sleep(50 * time.Millisecond)
	if n := rs.count("slow"); n != 1 {
		t.Errorf("slow re-reads = %d, want 1", n)
	}
	// An inventory that is new, changed or gone needs no restart.
	set := func(loops map[string]store.SyncLoop) {
		rs.mu.Lock()
		rs.loops = loops
		rs.mu.Unlock()
		if _, err := e.store.Pool().Exec(bg, `SELECT pg_notify('runtime_manager', $1)`, store.InventoriesPayload); err != nil {
			t.Fatal(err)
		}
	}
	fast := store.SyncLoop{Every: 10 * time.Millisecond}
	set(map[string]store.SyncLoop{"fast": fast, "slow": {Every: time.Hour, Key: "2"}, "new": {Every: time.Hour}})
	waitFor(t, 5*time.Second, "a re-read of the changed inventory", func() bool { return rs.count("slow") == 2 })
	waitFor(t, 5*time.Second, "a re-read of the new inventory", func() bool { return rs.count("new") == 1 })
	cancel()
	<-done
	after := rs.count("fast")
	time.Sleep(100 * time.Millisecond)
	if rs.count("fast") != after {
		t.Error("re-reads go on after the leader stopped")
	}
}

func TestArgoMessageConditions(t *testing.T) {
	cond := func(typ, msg string) api.Condition { return api.Condition{Type: typ, Message: msg} }
	cases := []struct {
		name string
		st   api.ApplicationStatus
		want string
	}{
		{"condition alone", api.ApplicationStatus{Conditions: []api.Condition{cond("ComparisonError", "rpc error: x")}}, "ComparisonError: rpc error: x"},
		{"health message first", api.ApplicationStatus{Health: api.HealthStatus{Message: "bad pod"}, Conditions: []api.Condition{cond("ComparisonError", "rpc error: x")}}, "bad pod; ComparisonError: rpc error: x"},
		{"warning alone", api.ApplicationStatus{Conditions: []api.Condition{cond("SharedResourceWarning", "shared")}}, ""},
		{"two errors keep order", api.ApplicationStatus{Conditions: []api.Condition{cond("SyncError", "one"), cond("InvalidSpecError", "two")}}, "SyncError: one; InvalidSpecError: two"},
		{"none", api.ApplicationStatus{}, ""},
	}
	for _, c := range cases {
		if got := reconcile.ArgoMessage(c.st); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestProgressMessageShowsCondition(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	op := e.put("a", nil)
	e.start()
	waitFor(t, 3*time.Second, "application", func() bool { _, ok := e.app("c1-a"); return ok })
	e.argo.SetStatus("c1-a", api.ApplicationStatus{
		Sync:   api.SyncStatus{Status: "Unknown"},
		Health: api.HealthStatus{Status: "Healthy"},
	})
	e.argo.SetConditions("c1-a", []api.Condition{{Type: "ComparisonError", Message: "rpc error: x"}})
	want := "sync Unknown, health Healthy: ComparisonError: rpc error: x"
	waitFor(t, 3*time.Second, "message", func() bool { return e.op(op.ID).Message == want })
}
