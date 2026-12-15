package api_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// front is another address of an ArgoCD. It records the Authorization header of
// every request that it gets.
type front struct {
	*httptest.Server
	mu   sync.Mutex
	auth []string
	// hold, when set, runs before each request goes on.
	hold func(*http.Request)
}

func newFront(t *testing.T, target string) *front {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	f := &front{}
	proxy := httputil.NewSingleHostReverseProxy(u)
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		hold := f.hold
		f.mu.Unlock()
		if hold != nil {
			hold(r)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *front) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.auth)
}

func (h *harness) patchArgoCD(name string, body map[string]any) resp {
	h.t.Helper()
	path := "/v1/argocd-instances/" + name
	return h.do("PATCH", path, body, "If-Match", etag(h.do("GET", path, nil)))
}

func (h *harness) moveArgoCD(name, url string) {
	h.t.Helper()
	if r := h.patchArgoCD(name, map[string]any{"url": url}); r.Code != 200 {
		h.t.Fatalf("patch url: %d %s", r.Code, r.Body)
	}
}

func (h *harness) putToken(name, token string) resp {
	h.t.Helper()
	return h.do("PUT", "/v1/argocd-instances/"+name+"/credentials", map[string]any{"token": token})
}

// wantToken checks whether instance name has a token, in the API and in the
// credential store, which must hold nothing else of it.
func (h *harness) wantToken(name string, want bool) {
	h.t.Helper()
	if got := h.do("GET", "/v1/argocd-instances/"+name, nil).json(h.t)["has_credentials"]; got != want {
		h.t.Errorf("has_credentials = %v, want %v", got, want)
	}
	n := h.count(`SELECT count(*) FROM credentials WHERE ref LIKE 'db://argocd/' || $1 || '/%'`, name)
	if (want && n != 1) || (!want && n != 0) {
		h.t.Errorf("%d stored tokens of %s, want one: %v", n, name, want)
	}
}

const noTokenMsg = "ArgoCD instance a1 has no credentials; PUT /v1/argocd-instances/a1/credentials"

func TestChangedURLGetsNoOldToken(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.startReconciler(config.Reconcile{})
	h.install("a", true)
	next := newFront(t, h.argo.URL())

	// The same address with a '/' at the end is no change.
	h.moveArgoCD("a1", h.argo.URL()+"/")
	h.wantToken("a1", true)
	h.moveArgoCD("a1", next.URL)
	h.wantToken("a1", false)

	wantError(t, h.as("viewer-token", "GET", "/v1/argocd-instances/a1/unmanaged-clusters", nil), 422, noTokenMsg)
	time.Sleep(300 * time.Millisecond) // some ticks of the reconciler
	if got := next.seen(); len(got) != 0 {
		t.Errorf("the new address got requests with %q", got)
	}
	if s := h.logs.String() + h.rlogs.String(); strings.Contains(s, "argo-token") {
		t.Error("a log shows the token")
	}
}

// keepCreds is a credential store that cannot delete.
type keepCreds struct{ adapter.CredentialStore }

func (keepCreds) Delete(context.Context, string) error { return errors.New("the store is down") }

// The row does not use the old token any more, also when it cannot be deleted.
func TestChangedURLWhenDeleteFails(t *testing.T) {
	h := newHarness(t, func(d *api.Deps) { d.Creds = keepCreds{d.Creds} })
	h.seedArgoCD("a1")
	h.moveArgoCD("a1", "https://argocd.example.com")
	if got := h.do("GET", "/v1/argocd-instances/a1", nil).json(t)["has_credentials"]; got != false {
		t.Errorf("has_credentials = %v", got)
	}
	if _, err := h.rdeps.Registry.Get(t.Context(), "a1"); err == nil || !strings.Contains(err.Error(), noTokenMsg) {
		t.Errorf("err = %v", err)
	}
	if s := h.logs.String(); !strings.Contains(s, "could not delete ArgoCD token") || strings.Contains(s, "argo-token") {
		t.Errorf("log = %s", s)
	}
}

// The new address is the same ArgoCD: PATCH, then PUT credentials, and what was
// running goes on.
func TestMoveToNewAddressOfSameArgoCD(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.startReconciler(config.Reconcile{})
	h.waitOp(h.install("a", true), store.OpSucceeded)
	next := newFront(t, h.argo.URL())
	h.moveArgoCD("a1", next.URL+"/")
	id := h.offboardOp(h.offboard("c1", "uninstall"))
	eventually(t, 5*time.Second, "a message that says what is missing", func() bool {
		return strings.Contains(h.op(id).Message, "ArgoCD instance a1 has no token")
	})
	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		t.Fatalf("credentials: %d %s", r.Code, r.Body)
	}
	h.wantToken("a1", true)
	h.waitOp(id, store.OpSucceeded)
	h.checkOffboarded("c1")
	if len(next.seen()) == 0 {
		t.Error("the new address got no request")
	}
}

func TestUninstallNeverEndsOnAnotherArgoCD(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.startReconciler(config.Reconcile{})
	h.waitOp(h.install("a", true), store.OpSucceeded)
	h.argo.SlowCascadeDelete()
	cur := h.do("GET", "/v1/clusters/c1/instances/a", nil)
	r := h.do("DELETE", "/v1/clusters/c1/instances/a", nil, "If-Match", etag(cur))
	if r.Code != 202 {
		t.Fatalf("uninstall: %d %s", r.Code, r.Body)
	}
	id := r.json(t)["id"].(string)
	eventually(t, 5*time.Second, "the delete", func() bool { return len(h.argo.Deletes()) == 1 })

	// Another ArgoCD that takes the same token, as with one login for both.
	other := argocdfake.New("argo-token")
	t.Cleanup(other.Close)
	first := h.argo.URL()
	h.moveArgoCD("a1", other.URL())
	wantError(t, h.putToken("a1", "argo-token"), 409, "this ArgoCD has no record of the clusters of instance a1: it looks like another ArgoCD; check the url")
	h.wantToken("a1", false)
	time.Sleep(300 * time.Millisecond)
	if op := h.op(id); op.State != store.OpRunning {
		t.Fatalf("operation = %+v, want it to wait", op)
	}
	if i := h.instance("a"); i.State == store.StateDisabled {
		t.Errorf("instance = %+v", i)
	}

	h.moveArgoCD("a1", first)
	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		t.Fatalf("credentials: %d %s", r.Code, r.Body)
	}
	h.argo.FinishDeletes()
	h.waitOp(id, store.OpSucceeded)
}

func TestCredentialsNeedTheSameArgoCD(t *testing.T) {
	const s1, s2 = "https://10.0.0.1:6443", "https://10.0.0.2:6443"
	ours := map[string]string{onboard.LabelManagedBy: onboard.ManagedBy}
	project := func(cluster string, labels map[string]string) func(*harness) {
		return func(h *harness) {
			h.argo.PutProject(argoapi.AppProject{Metadata: argoapi.ObjectMeta{Name: "addons-" + cluster, Labels: labels}})
		}
	}
	recordServers := func(servers ...string) func(*harness) {
		return func(h *harness) {
			if err := h.store.SetRecordServers(t.Context(), h.cluster("c1"), servers); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		rows   [][3]string // name, server, state
		recs   [][2]string // name, server
		change func(*harness)
		want   []string // parts of the 409; none: 204
	}{
		"no cluster":       {},
		"only onboarding":  {rows: [][3]string{{"c1", s1, store.ClusterOnboarding}}},
		"only offboarded":  {rows: [][3]string{{"c1", s1, store.ClusterOffboarded}}},
		"ready":            {rows: [][3]string{{"c1", s1 + "/", store.ClusterReady}}, recs: [][2]string{{"c1", s1}}},
		"offboarding":      {rows: [][3]string{{"c1", s1, store.ClusterOffboarding}}, recs: [][2]string{{"c1", s1}}},
		"one of 2 is left": {rows: [][3]string{{"c1", s1, store.ClusterReady}, {"c2", s2, store.ClusterReady}}, recs: [][2]string{{"c2", s2}}},
		// A move that could not delete the old record left it as the only one.
		"at a recorded server": {rows: [][3]string{{"c1", s1, store.ClusterReady}}, recs: [][2]string{{"c1", s2}}, change: recordServers(s1, s2)},
		"at a recorded server that every ArgoCD has": {rows: [][3]string{{"c1", s1, store.ClusterReady}}, recs: [][2]string{{"c1", inClusterServer}}, change: recordServers(s1, inClusterServer),
			want: []string{"project addons-c1"}},
		"other records": {rows: [][3]string{{"c1", s1, store.ClusterReady}}, recs: [][2]string{{"x", s2}, {"y", s1}},
			want: []string{"Looked for c1 at " + s1 + ".", "The token sees only other records (2).", "with the same name and server"}},
		"another server": {rows: [][3]string{{"c1", s1, store.ClusterOffboarding}}, recs: [][2]string{{"c1", "https://svc:CANARY@10.0.0.9:6443"}},
			want: []string{"Looked for c1 at " + s1 + " (it is at https://10.0.0.9:6443)."}},
		"no record at all": {rows: [][3]string{{"c1", s1, store.ClusterReady}},
			want: []string{"The token sees no cluster record", "clusters, get"}},
		"a token with fewer permissions": {rows: [][3]string{{"c1", s1, store.ClusterReady}}, recs: [][2]string{{"c1", s1}},
			change: func(h *harness) { h.argo.HideClusters(true) }, want: []string{"clusters, get"}},
		"many clusters": {rows: [][3]string{{"c1", s1, store.ClusterReady}, {"c2", s2, store.ClusterReady}, {"c3", "https://10.0.0.3", store.ClusterReady},
			{"c4", "https://10.0.0.4", store.ClusterReady}, {"c5", "https://10.0.0.5", store.ClusterReady}}, want: []string{"c3 at https://10.0.0.3 and 2 more."}},
		// Every ArgoCD can have a record at this server, so it proves nothing.
		"in-cluster": {rows: [][3]string{{"in-cluster", inClusterServer, store.ClusterReady}}, recs: [][2]string{{"in-cluster", inClusterServer}},
			want: []string{"Every ArgoCD can have a record at " + inClusterServer, "the record in-cluster", "project addons-in-cluster", onboard.LabelManagedBy + "=" + onboard.ManagedBy}},
		"in-cluster, someone else's project": {rows: [][3]string{{"in-cluster", inClusterServer, store.ClusterReady}}, recs: [][2]string{{"in-cluster", inClusterServer}},
			change: project("in-cluster", nil), want: []string{"project addons-in-cluster"}},
		"in-cluster with our project": {rows: [][3]string{{"in-cluster", inClusterServer, store.ClusterReady}}, recs: [][2]string{{"in-cluster", inClusterServer}},
			change: project("in-cluster", ours)},
		"the name in-cluster at its own server": {rows: [][3]string{{"in-cluster", s1, store.ClusterReady}}, recs: [][2]string{{"in-cluster", s1}}},
		"a hub with its own name": {rows: [][3]string{{"hub", inClusterServer + "/", store.ClusterReady}}, recs: [][2]string{{"hub", inClusterServer}},
			want: []string{"the record hub", "project addons-hub"}},
		"a hub with our project": {rows: [][3]string{{"hub", inClusterServer, store.ClusterReady}}, recs: [][2]string{{"hub", inClusterServer}},
			change: project("hub", ours)},
		"a hub and a normal cluster": {rows: [][3]string{{"c1", s1, store.ClusterReady}, {"a-hub", inClusterServer, store.ClusterReady}}, recs: [][2]string{{"a-hub", inClusterServer}, {"c1", s1}}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			if r := h.do("POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": h.argo.URL()}); r.Code != 201 {
				t.Fatalf("create: %d %s", r.Code, r.Body)
			}
			for _, r := range c.rows {
				h.putRow(r[0], "a1", r[1], r[2])
			}
			for _, r := range c.recs {
				h.argo.PutCluster(rec(r[0], r[1]))
			}
			if c.change != nil {
				c.change(h)
			}
			r := h.putToken("a1", "argo-token")
			if len(c.want) == 0 {
				if r.Code != 204 {
					t.Errorf("%d %s, want 204", r.Code, r.Body)
				}
				h.wantToken("a1", true)
				return
			}
			wantError(t, r, 409, append(c.want, "has no record of the clusters of instance a1", "Nothing was stored")...)
			h.wantToken("a1", false)
			h.noCanary("the answer", r.Body.String())
		})
	}
}

// The way out when somebody deleted the only record: register it again.
func TestCredentialsAfterRecordWasDeleted(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.ownerDeletes(argoServer)
	// A refused token does not touch the one that is stored.
	wantError(t, h.putToken("a1", "argo-token"), 409, "register one of these clusters")
	h.wantToken("a1", true)
	h.argo.PutCluster(rec("c1", argoServer))
	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		t.Errorf("credentials: %d %s", r.Code, r.Body)
	}
	h.wantToken("a1", true)
}

func TestCredentialsListFails(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.argo.FailNext("GET /api/v1/clusters", 503)
	wantError(t, h.putToken("a1", "argo-token"), 502, "ArgoCD cluster records")
	h.wantToken("a1", true)
}

// heldToken starts a PUT credentials that waits inside its check of the token,
// at f. finish lets it go on and returns its answer.
func (h *harness) heldToken(f *front, token string) (finish func() resp) {
	h.t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.mu.Lock()
	f.hold = func(r *http.Request) {
		if r.URL.Path == "/api/v1/session/userinfo" {
			once.Do(func() { close(entered); <-release })
		}
	}
	f.mu.Unlock()
	out := make(chan resp, 1)
	go func() { out <- h.putToken("a1", token) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		h.t.Fatal("the check of the token never reached ArgoCD")
	}
	return func() resp { close(release); return <-out }
}

// A token that was checked against one url is never stored for another one.
func TestCredentialsWhileURLChanges(t *testing.T) {
	for _, had := range []bool{false, true} {
		t.Run(fmt.Sprintf("had a token: %v", had), func(t *testing.T) {
			h := newHarness(t)
			old := newFront(t, h.argo.URL())
			if r := h.do("POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": old.URL}); r.Code != 201 {
				t.Fatalf("create: %d %s", r.Code, r.Body)
			}
			if had {
				if r := h.putToken("a1", "argo-token"); r.Code != 204 {
					t.Fatalf("credentials: %d %s", r.Code, r.Body)
				}
			}
			finish := h.heldToken(old, "argo-token")
			other := argocdfake.New("other-token")
			t.Cleanup(other.Close)
			h.moveArgoCD("a1", other.URL())
			if r := finish(); r.Code != 412 {
				t.Errorf("credentials = %d %s, want 412", r.Code, r.Body)
			}
			h.wantToken("a1", false)

			// The token of the new url is already there when the old call ends.
			h.moveArgoCD("a1", old.URL)
			finish = h.heldToken(old, "argo-token")
			h.moveArgoCD("a1", other.URL())
			if r := h.putToken("a1", "other-token"); r.Code != 204 {
				t.Fatalf("credentials: %d %s", r.Code, r.Body)
			}
			if r := finish(); r.Code != 412 {
				t.Errorf("credentials = %d %s, want 412", r.Code, r.Body)
			}
			h.wantToken("a1", true)
			inst, err := h.rdeps.Registry.Get(t.Context(), "a1")
			if err != nil || inst.URL != other.URL() || inst.Token != "other-token" {
				t.Errorf("the url of the second ArgoCD has the token of the first: %v", err)
			}
		})
	}
}

func TestNamespaceOfUsedArgoCD(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	for i, state := range []string{store.ClusterReady, store.ClusterOnboarding, store.ClusterOffboarding, store.ClusterOffboarded} {
		h.putRow(fmt.Sprintf("c%d", i), "a1", fmt.Sprintf("https://10.0.0.%d:6443", i+1), state)
	}
	wantError(t, h.patchArgoCD("a1", map[string]any{"namespace": "gitops"}), 409, "namespace of ArgoCD instance a1 cannot change", "3 clusters that are not OFFBOARDED")
	// The same namespace, also as the default, is no change.
	for _, ns := range []string{"argocd", ""} {
		if r := h.patchArgoCD("a1", map[string]any{"namespace": ns, "status": "draining"}); r.Code != 200 {
			t.Errorf("namespace %q: %d %s", ns, r.Code, r.Body)
		}
	}
	for _, c := range []string{"c0", "c1", "c2"} {
		h.setState(c, store.ClusterOffboarded)
	}
	if r := h.patchArgoCD("a1", map[string]any{"namespace": "gitops"}); r.Code != 200 || r.json(t)["namespace"] != "gitops" {
		t.Errorf("no live cluster: %d %s", r.Code, r.Body)
	}
	h.wantToken("a1", true)
}

// Without a token, each call that needs ArgoCD is refused before it changes
// anything: in the database, on the cluster or in ArgoCD.
func TestNoTokenChangesNothing(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.argo.PutCluster(owned("c3", ownerServer, map[string]string{"env": "prod"}))
	// c2 has a login that PUT argocd-auth can change.
	h.putRow("c2", "a1", newServer, store.ClusterReady)
	storetest.Exec(t, h.store, `UPDATE clusters SET auth_strategy = $1, record_servers = $2 WHERE name = 'c2'`, testMaterialStrategy, []string{newServer})
	next := newFront(t, h.argo.URL())
	h.moveArgoCD("a1", next.URL)

	state := func() string {
		return h.tableText(t, "clusters") + h.tableText(t, "operations") + h.tableText(t, "audit_log") + strings.Join(h.tokenSecrets(t), ",")
	}
	before := state()
	c1, c2 := h.do("GET", "/v1/clusters/c1", nil), h.do("GET", "/v1/clusters/c2", nil)
	for what, call := range map[string]func() resp{
		"rotate": func() resp {
			return h.do("POST", "/v1/clusters/c1:rotate-token", map[string]any{"access": map[string]any{"kubeconfig": "a3ViZWNvbmZpZw=="}}, "If-Match", etag(c1))
		},
		"login": func() resp {
			return h.put("/v1/clusters/c2/argocd-auth", map[string]any{"material": map[string]any{"token": "t"}}, c2)
		},
		"endpoint": func() resp { return h.patchEndpoint("c2", map[string]any{"server": "https://10.0.0.50:6443"}, c2) },
		"onboard":  func() resp { return h.do("POST", "/v1/clusters", onboardBodyAt("c4", "https://10.0.0.51:6443")) },
		"adopt":    func() resp { return h.adopt("c3", map[string]any{"argocd_instance": "a1"}) },
		"dry run": func() resp {
			return h.do("POST", "/v1/clusters/c3:adopt?dry_run=true", map[string]any{"argocd_instance": "a1"})
		},
		"unmanaged": func() resp { return h.do("GET", "/v1/argocd-instances/a1/unmanaged-clusters", nil) },
	} {
		r := call()
		if r.Code != 422 || !strings.Contains(r.Body.String(), noTokenMsg) {
			t.Errorf("%s: %d %s", what, r.Code, r.Body)
		}
		if state() != before {
			t.Fatalf("%s changed something", what)
		}
	}
	if got := next.seen(); len(got) != 0 {
		t.Errorf("ArgoCD got requests: %q", got)
	}
}

func onboardBodyAt(name, server string) map[string]any {
	b := onboardBody(name, "a1")
	b["argocd_endpoint"] = map[string]any{"server": server}
	return b
}

// The reconciler without a token: an install, an offboard and the hourly refresh
// wait. Nothing fails, and all of it ends when the token is there again.
func TestReconcilerWaitsForToken(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.startReconciler(config.Reconcile{CredentialRefresh: time.Millisecond})
	h.waitOp(h.install("a", true), store.OpSucceeded)
	h.putRow("c2", "a1", newServer, store.ClusterReady)
	storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $1 WHERE name = 'c2'`, []string{newServer})
	h.argo.PutCluster(rec("c2", newServer))
	h.moveArgoCD("a1", newFront(t, h.argo.URL()).URL)

	r := put(h, "free", map[string]any{"addon": "free"})
	if r.Code != 201 {
		t.Fatalf("install: %d %s", r.Code, r.Body)
	}
	ops := []string{opOf(t, r)["id"].(string), h.offboardOp(h.offboard("c2", ""))}
	// The refs of c1 look changed, so a refresh would push or save an error.
	storetest.Exec(t, h.store, `UPDATE clusters SET refs_hash = 'old', refs_checked_at = now() - interval '2 hours' WHERE name = 'c1'`)
	time.Sleep(400 * time.Millisecond)
	for _, id := range ops {
		if op := h.op(id); op.State != store.OpRunning || !strings.Contains(op.Message, "PUT /v1/argocd-instances/a1/credentials") {
			t.Errorf("operation = %+v, want RUNNING with what to do", op)
		}
	}
	if c := h.cluster("c1"); c.LastError != "" || c.RefsHash != "old" || c.State != store.ClusterReady {
		t.Errorf("c1 = %+v", c)
	}
	if c := h.cluster("c2"); c.State != store.ClusterOffboarding || !slices.Equal(c.RecordServers, []string{newServer}) {
		t.Errorf("c2 = %+v", c)
	}

	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		t.Fatalf("credentials: %d %s", r.Code, r.Body)
	}
	h.healthy("c1-free")
	for _, id := range ops {
		h.waitOp(id, store.OpSucceeded)
	}
}

// An approved move that meets an instance without a token stays RUNNING. It stops
// before the login: here that would fail, and end the Operation.
func TestApprovedMoveWaitsForToken(t *testing.T) {
	h := gatedCluster(t)
	op := h.approveEndpoint()
	h.moveArgoCD("a1", h.argo.URL()+"/argo")
	if err := h.creds.Delete(t.Context(), "db://t1"); err != nil {
		t.Fatal(err)
	}
	if err := h.cops.RunEndpoint(t.Context(), h.op(op.ID)); err == nil || !strings.Contains(err.Error(), noTokenMsg) {
		t.Errorf("err = %v", err)
	}
	if got := h.op(op.ID); got.State != store.OpRunning {
		t.Errorf("operation = %+v, want RUNNING", got)
	}
	if err := h.creds.Put(t.Context(), "db://t1", []byte("tok-1")); err != nil {
		t.Fatal(err)
	}
	// A new request is refused at once.
	wantError(t, h.gatedPatch(map[string]any{"argocd_endpoint": map[string]any{"server": "https://10.0.0.60:6443"}}), 422, noTokenMsg)

	h.moveArgoCD("a1", h.argo.URL())
	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		t.Fatalf("credentials: %d %s", r.Code, r.Body)
	}
	h.startReconciler(config.Reconcile{})
	h.waitOp(op.ID, store.OpSucceeded)
}

// An onboarding that was running when the url changed wrote to the old ArgoCD, so
// it does not make the cluster READY on the new one.
func TestOnboardWhileURLChanges(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	entered, release := h.argo.HoldNextClusterCreate()
	defer release()
	out := make(chan resp, 1)
	go func() { out <- h.do("POST", "/v1/clusters", onboardBody("c1", "a1")) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the cluster create never reached ArgoCD")
	}
	other := argocdfake.New("other-token")
	t.Cleanup(other.Close)
	h.moveArgoCD("a1", other.URL())
	if r := h.putToken("a1", "other-token"); r.Code != 204 {
		t.Fatalf("credentials: %d %s", r.Code, r.Body)
	}
	release()
	wantError(t, <-out, 409, "the url of ArgoCD instance a1 changed during this call")
	if c := h.cluster("c1"); c.State != store.ClusterOnboarding {
		t.Errorf("state = %s", c.State)
	}
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("onboard again: %d %s", r.Code, r.Body)
	}
	if got := other.ClustersNamed("c1"); len(got) != 1 {
		t.Errorf("records in the new ArgoCD = %+v", got)
	}
}

// The same for an adopt: the project is made in the old ArgoCD.
func TestAdoptWhileURLChanges(t *testing.T) {
	h := newHarness(t)
	old := newFront(t, h.argo.URL())
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	if r := h.do("POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": old.URL}); r.Code != 201 {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		t.Fatalf("credentials: %d %s", r.Code, r.Body)
	}
	var once sync.Once
	old.mu.Lock()
	old.hold = func(r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects" {
			once.Do(func() {
				storetest.Exec(t, h.store, `UPDATE argocd_instances SET url = 'https://argocd.example.com', token_ref = '', rv = rv + 1`)
			})
		}
	}
	old.mu.Unlock()
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 409, "the url of ArgoCD instance a1 changed during this call")
	if c := h.cluster("c1"); c.State != store.ClusterOnboarding {
		t.Errorf("state = %s", c.State)
	}
}

// holdAudit makes the transaction that writes an audit row with this action wait
// before its commit. entered waits until one does, and release lets it go on.
func (h *harness) holdAudit(action string) (entered, release func()) {
	h.t.Helper()
	const key = `4242, hashtext(current_schema())`
	storetest.Exec(h.t, h.store, `CREATE FUNCTION hold_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(`+key+`); RETURN NEW; END $$`)
	storetest.Exec(h.t, h.store, `CREATE TRIGGER hold_audit BEFORE INSERT ON audit_log FOR EACH ROW WHEN (NEW.action = '`+action+`') EXECUTE FUNCTION hold_audit()`)
	conn, err := h.store.Pool().Acquire(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := conn.Exec(h.t.Context(), `SELECT pg_advisory_lock(`+key+`)`); err != nil {
		h.t.Fatal(err)
	}
	release = sync.OnceFunc(func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(`+key+`)`)
		conn.Release()
	})
	h.t.Cleanup(release)
	entered = func() {
		h.t.Helper()
		eventually(h.t, 5*time.Second, "the transaction of "+action, func() bool {
			return h.count(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted AND classid = 4242 AND objid::bigint = hashtext(current_schema())::bigint & 4294967295`) == 1
		})
	}
	return entered, release
}

// async runs call and returns its answer on a channel.
func async(call func() resp) <-chan resp {
	out := make(chan resp, 1)
	go func() { out <- call() }()
	return out
}

// startCalls are the calls that make a cluster live: for a new name, and for a row
// that is OFFBOARDED. Postgres locks the instance by itself only for a new name.
func startCalls(h *harness) map[string]func() resp {
	return map[string]func() resp{
		"onboard-start": func() resp { return h.do("POST", "/v1/clusters", onboardBodyAt("c1", ownerServer)) },
		"adopt-start":   func() resp { return h.adopt("c1", map[string]any{"argocd_instance": "a1"}) },
	}
}

func forEachStart(t *testing.T, f func(t *testing.T, h *harness, action string, start func() resp)) {
	for _, action := range []string{"onboard-start", "adopt-start"} {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, OFFBOARDED row: %v", action, again), func(t *testing.T) {
				h := newHarness(t)
				h.seedArgoCD("a1")
				if action == "adopt-start" {
					h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
				}
				if again {
					h.putRow("c1", "a1", ownerServer, store.ClusterOffboarded)
				}
				f(t, h, action, startCalls(h)[action])
			})
		}
	}
}

// The cluster is not committed yet when the namespace change comes: the change
// waits for it, and is refused.
func TestNamespaceChangeDuringStart(t *testing.T) {
	forEachStart(t, func(t *testing.T, h *harness, action string, start func() resp) {
		entered, release := h.holdAudit(action)
		started := async(start)
		entered()
		changed := async(func() resp { return h.patchArgoCD("a1", map[string]any{"namespace": "gitops"}) })
		time.Sleep(150 * time.Millisecond) // the change reaches the row lock
		release()
		wantError(t, <-changed, 409, "namespace of ArgoCD instance a1 cannot change")
		if r := <-started; r.Code != 201 {
			t.Errorf("start: %d %s", r.Code, r.Body)
		}
		if ns := h.do("GET", "/v1/argocd-instances/a1", nil).json(t)["namespace"]; ns != "argocd" {
			t.Errorf("namespace = %v", ns)
		}
	})
}

// The other order: the namespace change is not committed yet when the cluster
// comes. An adopt made its checks before, so it stores nothing and can be sent
// again. An onboarding reads the instance after its first write.
func TestStartDuringNamespaceChange(t *testing.T) {
	forEachStart(t, func(t *testing.T, h *harness, action string, start func() resp) {
		entered, release := h.holdAudit("update")
		changed := async(func() resp { return h.patchArgoCD("a1", map[string]any{"namespace": "gitops"}) })
		entered()
		started := async(start)
		time.Sleep(150 * time.Millisecond) // the call reaches its first write
		if n := h.count(`SELECT count(*) FROM clusters WHERE state <> 'OFFBOARDED'`); n != 0 {
			t.Errorf("the cluster was stored before the namespace change ended")
		}
		release()
		if r := <-changed; r.Code != 200 {
			t.Errorf("namespace: %d %s", r.Code, r.Body)
		}
		r := <-started
		if action == "adopt-start" {
			wantError(t, r, 409, "the namespace of ArgoCD instance a1 changed during this call")
			r = start()
		}
		if r.Code != 201 {
			t.Errorf("start: %d %s", r.Code, r.Body)
		}
	})
}

// putCreds runs onPut after it stored a token, with its ref.
type putCreds struct {
	adapter.CredentialStore
	onPut func(ref string)
}

func (c *putCreds) Put(ctx context.Context, ref string, v []byte) error {
	err := c.CredentialStore.Put(ctx, ref, v)
	if c.onPut != nil {
		c.onPut(ref)
	}
	return err
}

// A save of the row that fails leaves no token behind, unless the row uses it.
func TestCredentialsSaveFails(t *testing.T) {
	setup := func(t *testing.T) (*harness, *putCreds) {
		c := &putCreds{}
		h := newHarness(t, func(d *api.Deps) { c.CredentialStore = d.Creds; d.Creds = c })
		h.seedArgoCD("a1")
		return h, c
	}
	tokens := func(h *harness) int {
		return h.count(`SELECT count(*) FROM credentials WHERE ref LIKE 'db://argocd/%'`)
	}
	t.Run("the caller goes away", func(t *testing.T) {
		h, c := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		c.onPut = func(string) { cancel() }
		if r := h.doCtx(ctx, "PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": "argo-token"}); r.Code != 500 {
			t.Errorf("%d %s, want 500", r.Code, r.Body)
		}
		h.wantToken("a1", true) // the first one, and nothing else
		if _, err := h.rdeps.Registry.Get(t.Context(), "a1"); err != nil {
			t.Errorf("the first token is gone: %v", err)
		}
	})
	t.Run("the row has the new token", func(t *testing.T) {
		// As after a commit whose answer got lost.
		h, c := setup(t)
		c.onPut = func(ref string) {
			storetest.Exec(t, h.store, `UPDATE argocd_instances SET token_ref = $1`, ref)
			storetest.Exec(t, h.store, `ALTER TABLE audit_log RENAME TO audit_gone`)
		}
		if r := h.putToken("a1", "argo-token"); r.Code != 500 {
			t.Errorf("%d %s, want 500", r.Code, r.Body)
		}
		if _, err := h.rdeps.Registry.Get(t.Context(), "a1"); err != nil {
			t.Errorf("the token that the row uses is gone: %v", err)
		}
	})
	t.Run("the row cannot be read", func(t *testing.T) {
		h, c := setup(t)
		var ref string
		c.onPut = func(r string) {
			ref = r
			storetest.Exec(t, h.store, `ALTER TABLE argocd_instances RENAME TO argocd_gone`)
		}
		if r := h.putToken("a1", "argo-token"); r.Code != 500 {
			t.Errorf("%d %s, want 500", r.Code, r.Body)
		}
		if n := tokens(h); n != 2 {
			t.Errorf("%d tokens, want both kept", n)
		}
		if s := h.logs.String(); !strings.Contains(s, ref) || strings.Contains(s, "argo-token") {
			t.Errorf("log = %s, want the ref %s and no token", s, ref)
		}
	})
}

// getCreds runs onGet once, at the next read: inside a login.
type getCreds struct {
	adapter.CredentialStore
	onGet func()
}

func (c *getCreds) Get(ctx context.Context, ref string) ([]byte, error) {
	if f := c.onGet; f != nil {
		c.onGet = nil
		f()
	}
	return c.CredentialStore.Get(ctx, ref)
}

// moveAndSetToken gives a1 another address of the same ArgoCD.
func (h *harness) moveAndSetToken() {
	h.moveArgoCD("a1", newFront(h.t, h.argo.URL()).URL)
	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		h.t.Errorf("credentials: %d %s", r.Code, r.Body)
	}
}

const urlChanged = "the url of ArgoCD instance a1 changed during this call"

// A change that made its login while the url changed pushes nothing.
func TestRotateWhileURLChanges(t *testing.T) {
	h := newHarness(t)
	h.ready()
	var once sync.Once
	h.kube.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		once.Do(h.moveAndSetToken)
		return false, nil, nil
	})
	n, before := h.upserts(), h.argo.ClustersNamed("c1")[0].Config.BearerToken
	rotate := func() resp {
		return h.do("POST", "/v1/clusters/c1:rotate-token", map[string]any{"access": map[string]any{"kubeconfig": "a3ViZWNvbmZpZw=="}}, "If-Match", etag(h.do("GET", "/v1/clusters/c1", nil)))
	}
	wantError(t, rotate(), 409, urlChanged)
	if got := h.argo.ClustersNamed("c1")[0].Config.BearerToken; h.upserts() != n || got != before {
		t.Errorf("the login in ArgoCD changed")
	}
	if r := rotate(); r.Code != 200 {
		t.Errorf("rotate again: %d %s", r.Code, r.Body)
	}
}

func TestEndpointChangeWhileURLChanges(t *testing.T) {
	h := gatedClusterWith(t, map[string]string{"env": "prod"}) // no rule matches
	h.cops.Login.Creds = &getCreds{CredentialStore: h.creds, onGet: h.moveAndSetToken}
	n := h.upserts()
	r := h.gatedPatch(map[string]any{"argocd_endpoint": map[string]any{"server": newServer}})
	wantError(t, r, 409, urlChanged)
	if op := h.op(r.json(t)["operation_id"].(string)); op.State != store.OpFailed || !strings.Contains(op.Message, urlChanged) {
		t.Errorf("operation = %+v", op)
	}
	if h.upserts() != n || h.cluster("c1").Endpoint.Server != argoServer {
		t.Errorf("the endpoint changed")
	}
}

// Nobody can send an approved change again, so it stays RUNNING and the next pass
// does it.
func TestApprovedMoveWhileURLChanges(t *testing.T) {
	h := gatedCluster(t)
	op := h.approveEndpoint()
	h.cops.Login.Creds = &getCreds{CredentialStore: h.creds, onGet: h.moveAndSetToken}
	n := h.upserts()
	if err := h.cops.RunEndpoint(t.Context(), h.op(op.ID)); err == nil || !strings.Contains(err.Error(), urlChanged) {
		t.Errorf("err = %v", err)
	}
	if got := h.op(op.ID); got.State != store.OpRunning || h.upserts() != n {
		t.Errorf("operation = %+v, %d new writes", got, h.upserts()-n)
	}
	if err := h.cops.RunEndpoint(t.Context(), h.op(op.ID)); err != nil {
		t.Error(err)
	}
	if got := h.op(op.ID); got.State != store.OpSucceeded || h.cluster("c1").Endpoint.Server != newServer {
		t.Errorf("operation = %+v", got)
	}
}

// wrongArgoCD is an instance a1 with the url of the wrong ArgoCD (h.argo, behind
// old), and the right one, in which a team has a record c1 at server.
func wrongArgoCD(t *testing.T, server string) (h *harness, old *front, right *argocdfake.Server) {
	t.Helper()
	h = newHarness(t)
	old = newFront(t, h.argo.URL())
	if r := h.do("POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": old.URL}); r.Code != 201 {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		t.Fatalf("credentials: %d %s", r.Code, r.Body)
	}
	right = argocdfake.New("argo-token")
	t.Cleanup(right.Close)
	right.PutCluster(owned("c1", server, map[string]string{"env": "prod"}))
	return h, old, right
}

// correctURL gives a1 the url and the token of the right ArgoCD.
func (h *harness) correctURL(right *argocdfake.Server) {
	h.t.Helper()
	h.moveArgoCD("a1", right.URL())
	if r := h.putToken("a1", "argo-token"); r.Code != 204 {
		h.t.Errorf("credentials: %d %s", r.Code, r.Body)
	}
}

// teamRecordIsSafe fails unless an onboarding of c1 at server leaves the team's
// record in the right ArgoCD as it is, and names the way on, which works.
func (h *harness) teamRecordIsSafe(right *argocdfake.Server, server string) {
	h.t.Helper()
	if got := h.cluster("c1"); got.State != store.ClusterOnboarding || len(got.RecordServers) != 0 {
		h.t.Errorf("c1 is %s with record_servers %v, want ONBOARDING with none", got.State, got.RecordServers)
	}
	wantError(h.t, h.do("POST", "/v1/clusters", onboardAt(server)), 409, "/v1/clusters/c1:adopt")
	want := map[string]argoapi.Cluster{server: owned("c1", server, map[string]string{"env": "prod"})}
	if got := right.Clusters(); !reflect.DeepEqual(got, want) {
		h.t.Errorf("the records in the right ArgoCD changed: %d, the team's is the same: %v", len(got), reflect.DeepEqual(got[server], want[server]))
	}
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		h.t.Errorf("adopt: %d %s", r.Code, r.Body)
	}
}

// An onboarding made its record in the wrong ArgoCD and failed. That proves nothing
// about a record at the same server in the right one.
func TestURLChangeForgetsRecordsOfOnboarding(t *testing.T) {
	h, _, right := wrongArgoCD(t, argoServer)
	h.argo.FailNext("POST /api/v1/projects", 500)
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 502, "project")
	h.wantRecordServers(argoServer)
	h.correctURL(right)
	h.teamRecordIsSafe(right, argoServer)
}

// The url changes while an onboarding runs. Whatever the onboarding still does, it
// does not bring the servers of the old ArgoCD back into the row, and it does not
// use them in the new one.
func TestURLChangeDuringOnboard(t *testing.T) {
	// atList runs f when the old ArgoCD gets the nth list of records from now.
	atList := func(old *front, nth int, f func()) {
		old.mu.Lock()
		defer old.mu.Unlock()
		old.hold = func(r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/clusters" {
				return
			}
			if nth--; nth == 0 {
				f()
			}
		}
	}
	// half leaves c1 ONBOARDING with our record at argoServer.
	half := func(h *harness) {
		h.argo.FailNext("POST /api/v1/projects", 500)
		wantError(h.t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 502, "project")
	}
	for name, tc := range map[string]struct {
		server string // of the onboarding
		setup  func(h *harness, old *front, change func())
	}{
		"before the first check": {argoServer, func(h *harness, old *front, change func()) {
			half(h)
			// The list is shorter after the check: there is no record at otherServer.
			storetest.Exec(h.t, h.store, `UPDATE clusters SET record_servers = $1`, []string{argoServer, otherServer})
			h.argo.PutCluster(owned("c1", teamServer, nil))
			atList(old, 1, change)
		}},
		"during the login": {argoServer, func(h *harness, _ *front, change func()) {
			half(h)
			*h.beforeLogin = change
		}},
		"before the list is saved": {argoServer, func(_ *harness, old *front, change func()) {
			atList(old, 3, change) // the first check, the second check, the push
		}},
		"after the create": {otherServer, func(h *harness, old *front, change func()) {
			half(h)
			atList(old, 4, change) // the push lists again to delete the old record
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h, old, right := wrongArgoCD(t, tc.server)
			var once sync.Once
			changed := false
			tc.setup(h, old, func() { once.Do(func() { changed = true; h.correctURL(right) }) })
			r := h.do("POST", "/v1/clusters", onboardAt(tc.server))
			*h.beforeLogin = nil
			if !changed {
				t.Fatalf("the url did not change during the call: %d %s", r.Code, r.Body)
			}
			wantError(t, r, 409, "the url of ArgoCD instance a1 changed during this call")
			h.teamRecordIsSafe(right, tc.server)
		})
	}
}

// The url changes and comes back while an onboarding runs. The list of our records
// is lost, so the cluster does not become READY without it.
func TestURLChangesBackDuringOnboard(t *testing.T) {
	h, old, right := wrongArgoCD(t, argoServer)
	entered, release := h.argo.HoldNextClusterCreate()
	defer release()
	out := async(func() resp { return h.do("POST", "/v1/clusters", onboardAt(argoServer)) })
	<-entered
	h.moveArgoCD("a1", right.URL())
	h.moveArgoCD("a1", old.URL)
	release()
	wantError(t, <-out, 409, "the url of ArgoCD instance a1 changed during this call")
	if c := h.cluster("c1"); c.State != store.ClusterOnboarding {
		t.Errorf("state = %s", c.State)
	}
}

// Only the url matters, and only an onboarding of this instance that is not
// finished: PUT credentials checks that a READY or OFFBOARDING cluster is there.
func TestURLChangeKeepsOtherLists(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.seedArgoCD("a2")
	for i, r := range [][3]string{{"on", "a1", store.ClusterOnboarding}, {"ready", "a1", store.ClusterReady}, {"off", "a1", store.ClusterOffboarding}, {"on2", "a2", store.ClusterOnboarding}} {
		server := fmt.Sprintf("https://10.0.0.%d:6443", i+1)
		h.putRow(r[0], r[1], server, r[2])
		storetest.Exec(t, h.store, `UPDATE clusters SET record_servers = $2 WHERE name = $1`, r[0], []string{server})
	}
	lists := func() string {
		var got string
		for _, n := range []string{"on", "ready", "off", "on2"} {
			got += fmt.Sprintf("%s:%d ", n, len(h.cluster(n).RecordServers))
		}
		return got
	}
	for _, change := range []map[string]any{{"status": "draining"}, {"url": h.argo.URL() + "/"}} {
		if r := h.patchArgoCD("a1", change); r.Code != 200 {
			t.Fatalf("%v: %d %s", change, r.Code, r.Body)
		}
		if got := lists(); got != "on:1 ready:1 off:1 on2:1 " {
			t.Errorf("after %v = %s", change, got)
		}
	}
	h.moveArgoCD("a1", "https://argocd.example.com")
	if got := lists(); got != "on:0 ready:1 off:1 on2:1 " {
		t.Errorf("after the new url = %s", got)
	}
}
