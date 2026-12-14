package api_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// hangFor is how long a create hangs in TestRepairWhileTheClusterHangs. It is
// real time, and longer than a short limit such as 10 seconds. The limits
// themselves are checked against argocd.TargetTimeout in clusterlogin.
const hangFor = 11 * time.Second

// A create for a cluster that drops packets holds the cluster row until ArgoCD or
// our client gives up, in each pass. The calls that repair or remove such a
// cluster wait for that. They do not fail, and the row ends with what ArgoCD has.
func TestRepairWhileTheClusterHangs(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.rdeps.NewArgoCD = func(i adapter.ArgoCDInstance) *argocd.Client {
		return argocd.New(i, http.DefaultClient).WithTargetTimeout(hangFor)
	}
	cur := map[string]resp{}
	for name, server := range map[string]string{"c1": "https://10.0.0.21:6443", "c2": "https://10.0.0.22:6443", "c4": "https://10.0.0.24:6443"} {
		cur[name] = endpointClusterAt(t, h, name, server)
	}
	body := onboardBody("c3", "a1")
	body["argocd_endpoint"] = map[string]any{"server": "https://10.0.0.23:6443"}
	if r := h.do("POST", "/v1/clusters", body); r.Code != 201 {
		t.Fatalf("onboard c3: %d %s", r.Code, r.Body)
	}
	oldToken := h.argo.ClustersNamed("c3")[0].Config.BearerToken

	h.catalog()
	for _, c := range []string{"c1", "c2", "c3", "c4"} {
		h.argo.Hang("POST", c+"-a")
		if r := h.do("PUT", "/v1/clusters/"+c+"/instances/a", map[string]any{"addon": "a"}); r.Code != 201 {
			t.Fatalf("install on %s: %d %s", c, r.Code, r.Body)
		}
	}
	h.startReconciler(config.Reconcile{})
	eventually(t, 10*time.Second, "4 creates hang", func() bool { return h.argo.Hung() >= 4 })
	cur["c3"] = h.do("GET", "/v1/clusters/c3", nil)
	cur["c4"] = h.do("GET", "/v1/clusters/c4", nil)

	start := time.Now()
	got := map[string]resp{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, call := range map[string]func() resp{
		"c1": func() resp { return h.patchEndpoint("c1", map[string]any{"ca_data": caTwo}, cur["c1"]) },
		"c2": func() resp { return h.patchEndpoint("c2", map[string]any{"server": newServer}, cur["c2"]) },
		"c3": func() resp {
			return h.do("POST", "/v1/clusters/c3:rotate-token", map[string]any{"access": map[string]any{"kubeconfig": "a3ViZWNvbmZpZw=="}}, "If-Match", etag(cur["c3"]))
		},
		"c4": func() resp { return h.do("DELETE", "/v1/clusters/c4", nil, "If-Match", etag(cur["c4"])) },
	} {
		wg.Go(func() {
			r := call()
			t.Logf("%s: %d after %s", name, r.Code, time.Since(start).Round(100*time.Millisecond))
			mu.Lock()
			defer mu.Unlock()
			got[name] = r
		})
	}
	wg.Wait()
	for what, name := range map[string]string{"a new CA": "c1", "a new server": "c2", "a rotation": "c3"} {
		if got[name].Code != 200 {
			t.Errorf("%s: %d %s", what, got[name].Code, got[name].Body)
		}
	}
	if got["c4"].Code != 202 {
		t.Errorf("offboard: %d %s", got["c4"].Code, got["c4"].Body)
	}

	// The row and ArgoCD agree.
	for name, want := range map[string]struct{ server, ca string }{
		"c1": {"https://10.0.0.21:6443", "CA-2"}, "c2": {newServer, "CA-1"},
	} {
		row, recs := h.cluster(name), h.argo.ClustersNamed(name)
		if len(recs) != 1 || recs[0].Server != want.server || string(recs[0].Config.TLSClientConfig.CAData) != want.ca {
			t.Errorf("%s: ArgoCD has %+v, want %+v", name, recs, want)
		}
		ca := map[string]string{caOne: "CA-1", caTwo: "CA-2"}[row.Endpoint.CAData]
		if row.Endpoint.Server != want.server || ca != want.ca {
			t.Errorf("%s: the row has %s with %s, want %+v", name, row.Endpoint.Server, ca, want)
		}
	}
	if recs := h.argo.ClustersNamed("c3"); len(recs) != 1 || recs[0].Config.BearerToken == oldToken {
		t.Errorf("c3: the token in ArgoCD did not change (%d records)", len(recs))
	}
	if etag(h.do("GET", "/v1/clusters/c3", nil)) == etag(cur["c3"]) {
		t.Errorf("c3: the rotation is not in the row")
	}
	eventually(t, 30*time.Second, "c4 is OFFBOARDED", func() bool { return h.cluster("c4").State == store.ClusterOffboarded })
	h.checkOffboarded("c4")
}

// holdRow keeps a share lock on the cluster row, as a create in ArgoCD does,
// until the returned function is called.
func (h *harness) holdRow(name string) (release func()) {
	h.t.Helper()
	held, free, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		if _, err := h.store.IfClusterReady(context.Background(), name, func() error { close(held); <-free; return nil }); err != nil {
			h.t.Errorf("hold the row of %s: %v", name, err)
		}
	}()
	<-held
	return sync.OnceFunc(func() { close(free); <-done })
}

// ArgoCD has the new login. The wait for the row then has its own limit: what is
// left of the time of the call does not end it.
func TestSaveAfterPushHasItsOwnTime(t *testing.T) {
	for what, call := range map[string]func(h *harness, cur resp) resp{
		"rotate": func(h *harness, cur resp) resp {
			return h.do("POST", "/v1/clusters/c1:rotate-token", map[string]any{"access": map[string]any{"kubeconfig": "a3ViZWNvbmZpZw=="}}, "If-Match", etag(cur))
		},
		"login": func(h *harness, cur resp) resp {
			return h.do("PUT", "/v1/clusters/c1/argocd-auth", map[string]any{"material": map[string]any{"token": "new"}}, "If-Match", etag(cur))
		},
		"endpoint": func(h *harness, cur resp) resp {
			return h.patchEndpoint("c1", map[string]any{"ca_data": caTwo}, cur)
		},
	} {
		t.Run(what, func(t *testing.T) {
			h := newHarness(t)
			if what == "rotate" {
				h.seedArgoCD("a1")
				if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
					t.Fatalf("onboard: %d %s", r.Code, r.Body)
				}
			} else {
				endpointCluster(t, h, "c1")
			}
			cur := h.do("GET", "/v1/clusters/c1", nil)
			h.cops.DetachTimeout = time.Second
			release := h.holdRow("c1")
			defer release()
			time.AfterFunc(1500*time.Millisecond, release)
			if r := call(h, cur); r.Code != 200 {
				t.Errorf("%d %s", r.Code, r.Body)
			}
			if now := h.do("GET", "/v1/clusters/c1", nil); etag(now) == etag(cur) {
				t.Error("ArgoCD has the new login, but the row was not saved")
			}
		})
	}
}

// The row stays locked longer than the limit. The Operation still ends, and it
// tells that ArgoCD has the new endpoint.
func TestEndpointRowLockedTooLong(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.cops.RowTimeout = 300 * time.Millisecond
	defer h.holdRow("c1")()
	r := h.patchEndpoint("c1", map[string]any{"ca_data": caTwo}, cur)
	if r.Code != 502 {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	op := h.op(r.json(t)["operation_id"].(string))
	if op.State != store.OpFailed || !strings.Contains(op.Message, "new endpoint is live in ArgoCD") {
		t.Errorf("operation = %s %q", op.State, op.Message)
	}
}

// An inventory re-read can change the row while ArgoCD saves the new login. The
// call goes on: the row gets the login that ArgoCD has, and keeps what the
// inventory wrote.
func TestInventoryWriteDuringPush(t *testing.T) {
	for what, call := range map[string]func(h *harness, cur resp) resp{
		"rotate": func(h *harness, cur resp) resp {
			return h.do("POST", "/v1/clusters/c1:rotate-token", map[string]any{"access": map[string]any{"kubeconfig": "a3ViZWNvbmZpZw=="}}, "If-Match", etag(cur))
		},
		"login": func(h *harness, cur resp) resp {
			return h.do("PUT", "/v1/clusters/c1/argocd-auth", map[string]any{"config": map[string]any{"user": "new"}, "material": map[string]any{"token": "new"}}, "If-Match", etag(cur))
		},
	} {
		t.Run(what, func(t *testing.T) {
			h := newHarness(t)
			if what == "rotate" {
				h.seedArgoCD("a1")
				if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
					t.Fatalf("onboard: %d %s", r.Code, r.Body)
				}
			} else {
				endpointCluster(t, h, "c1")
			}
			cur := h.do("GET", "/v1/clusters/c1", nil)
			before := h.argo.ClustersNamed("c1")[0].Config.BearerToken
			entered, release := h.argo.HoldNextClusterCreate()
			defer release()
			out := make(chan resp, 1)
			go func() { out <- call(h, cur) }()
			<-entered
			if err := h.store.InTx(context.Background(), func(tx *store.Tx) error {
				_, err := tx.SetClusterInventoryData("c1", "staging", "p2", map[string]string{"from": "inventory"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			release()
			if r := <-out; r.Code != 200 {
				t.Fatalf("%d %s", r.Code, r.Body)
			}
			if h.argo.ClustersNamed("c1")[0].Config.BearerToken == before {
				t.Error("ArgoCD has the old token")
			}
			row := h.cluster("c1")
			if row.Env != "staging" || row.Provider != "p2" || row.Labels["from"] != "inventory" {
				t.Errorf("the inventory data is gone: %+v", row)
			}
			if what == "login" && !strings.Contains(string(row.AuthConfig), "new") {
				t.Errorf("auth config = %s, want the new one", row.AuthConfig)
			}
			var n int
			if err := h.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE object_key = 'c1' AND action IN ('rotate-token', 'argocd-auth')`).Scan(&n); err != nil || n != 1 {
				t.Errorf("audit rows = %d, %v", n, err)
			}
		})
	}
}

// The lock was lost with its connection, and an offboard started during the push.
// The login is not written over it.
func TestSaveRefusesAClusterThatIsNotReady(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	entered, release := h.argo.HoldNextClusterCreate()
	defer release()
	out := make(chan resp, 1)
	go func() {
		out <- h.do("PUT", "/v1/clusters/c1/argocd-auth", map[string]any{"config": map[string]any{"user": "new"}, "material": map[string]any{"token": "new"}}, "If-Match", etag(cur))
	}()
	<-entered
	if err := h.store.InTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.SetClusterState("c1", store.ClusterOffboarding)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	release()
	if r := <-out; r.Code != 409 || !strings.Contains(r.Body.String(), "ArgoCD has the new login") {
		t.Errorf("%d %s", r.Code, r.Body)
	}
	if row := h.cluster("c1"); strings.Contains(string(row.AuthConfig), "new") {
		t.Errorf("auth config = %s was written", row.AuthConfig)
	}
}
