package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// usedBy is the text of every 409 about a server that a live cluster uses.
func usedBy(server, cluster, instance string) string {
	return fmt.Sprintf("server %s is already used by cluster %s of ArgoCD instance %s", server, cluster, instance)
}

// onboardOn is onboardBody at server.
func onboardOn(name, instance, server string) map[string]any {
	b := onboardBody(name, instance)
	b["argocd_endpoint"] = map[string]any{"server": server}
	return b
}

// twoInstances is a harness with ArgoCD instances a1 and a2.
func twoInstances(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.seedArgoCD("a2")
	return h
}

// One API server belongs to one live cluster, also across ArgoCD instances:
// the 2 would share the ServiceAccount on it.
func TestOnboardServerOfAnotherCluster409(t *testing.T) {
	for _, state := range []string{store.ClusterOnboarding, store.ClusterReady, store.ClusterOffboarding} {
		for _, instance := range []string{"a1", "a2"} {
			t.Run(state+"/"+instance, func(t *testing.T) {
				h := twoInstances(t)
				h.putRow("other", instance, argoServer+"/", state)
				wantError(t, h.do("POST", "/v1/clusters", onboardOn("c1", "a1", argoServer)), 409, usedBy(argoServer, "other", instance))
				h.nothingStored("c1")
				h.noClusterWrite()
				if len(h.tokenSecrets(t)) != 0 || len(h.argo.Projects()) != 0 {
					t.Error("a refused onboard changed the cluster or ArgoCD")
				}
			})
		}
	}
}

// A cluster that is gone, and an onboarding that made no record and does not
// run, hold no server.
func TestOnboardServerOfNoLiveCluster(t *testing.T) {
	h := twoInstances(t)
	h.putRow("gone", "a2", argoServer, store.ClusterOffboarded)
	h.putRow("failed", "a2", argoServer, store.ClusterOnboarding)
	if err := h.store.SetRecordServers(t.Context(), "failed", nil); err != nil {
		t.Fatal(err)
	}
	if r := h.do("POST", "/v1/clusters", onboardOn("c1", "a1", argoServer)); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	// Now c1 has it.
	wantError(t, h.do("POST", "/v1/clusters", onboardOn("failed", "a2", argoServer)), 409, usedBy(argoServer, "c1", "a1"))
}

// Every ArgoCD uses the same address for the cluster it runs in, so it is a
// different cluster in each instance.
func TestInClusterServerIsPerInstance(t *testing.T) {
	h := twoInstances(t)
	h.putRow("self2", "a2", inClusterServer, store.ClusterReady)
	if r := h.do("POST", "/v1/clusters", onboardOn("self1", "a1", inClusterServer)); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	wantError(t, h.do("POST", "/v1/clusters", onboardOn("c1", "a1", inClusterServer)), 409, usedBy(inClusterServer, "self1", "a1"))

	h = newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.seedArgoCD("a2")
	h.putRow("self2", "a2", inClusterServer, store.ClusterReady)
	if r := h.patchEndpoint("c1", map[string]any{"server": inClusterServer}, cur); r.Code != 200 {
		t.Fatalf("move: %d %s", r.Code, r.Body)
	}
}

// The cluster lock is per name, so 2 calls for one server run at the same
// time. The one that stored its row first has the server, also before it made
// an ArgoCD record. When it fails without a record, the server is free again.
func TestOnboardOneServerAtTheSameTime(t *testing.T) {
	h := twoInstances(t)
	var during resp
	*h.beforeLogin = func() {
		*h.beforeLogin = nil
		during = h.do("POST", "/v1/clusters", onboardOn("c2", "a2", argoServer))
	}
	h.argo.RejectServer(argoServer)
	if r := h.do("POST", "/v1/clusters", onboardOn("c1", "a1", argoServer)); r.Code != 502 {
		t.Fatalf("c1: %d %s", r.Code, r.Body)
	}
	wantError(t, during, 409, usedBy(argoServer, "c1", "a1"))
	h.nothingStored("c2")
	h.argo.AcceptServer(argoServer)
	if r := h.do("POST", "/v1/clusters", onboardOn("c2", "a2", argoServer)); r.Code != 201 {
		t.Errorf("c2 after c1 failed: %d %s", r.Code, r.Body)
	}
}

func TestOnboardOneServerInParallel(t *testing.T) {
	h := twoInstances(t)
	const n = 6
	start := make(chan struct{})
	got := make([]resp, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got[i] = h.do("POST", "/v1/clusters", onboardOn(fmt.Sprintf("p%d", i), fmt.Sprintf("a%d", i%2+1), argoServer))
		}()
	}
	close(start)
	wg.Wait()
	won := 0
	for i, r := range got {
		switch r.Code {
		case 201:
			won++
		case 409:
		default:
			t.Errorf("p%d: %d %s", i, r.Code, r.Body)
		}
	}
	if n := h.count(`SELECT count(*) FROM clusters`); won != 1 || n != 1 || len(h.tokenSecrets(t)) != 1 {
		t.Errorf("%d calls won, %d rows, token Secrets %v; want 1 of each", won, n, h.tokenSecrets(t))
	}
}

// A database from before this rule can hold 2 live clusters with one server.
// Both go on working.
func TestExistingSharedServerKeepsWorking(t *testing.T) {
	h := twoInstances(t)
	if err := h.creds.Put(t.Context(), "db://kubeconfigs/c1", []byte("admin-kubeconfig")); err != nil {
		t.Fatal(err)
	}
	body := onboardOn("c1", "a1", argoServer)
	body["access"] = map[string]any{"kubeconfig_ref": "db://kubeconfigs/c1"}
	if r := h.do("POST", "/v1/clusters", body); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.putRow("dup", "a2", argoServer, store.ClusterReady)

	cur := h.do("POST", "/v1/clusters", body)
	if cur.Code != 200 {
		t.Fatalf("the same onboard again: %d %s", cur.Code, cur.Body)
	}
	cur = h.do("GET", "/v1/clusters/c1", nil)
	if r := h.do("POST", "/v1/clusters/c1:rotate-token", nil, "If-Match", etag(cur)); r.Code != 200 {
		t.Fatalf("rotate: %d %s", r.Code, r.Body)
	}
	cur = h.do("GET", "/v1/clusters/c1", nil)
	if r := h.do("PATCH", "/v1/clusters/c1/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{"ca_data": caTwo}}, "If-Match", etag(cur)); r.Code != 200 {
		t.Fatalf("new CA at the same server: %d %s", r.Code, r.Body)
	}
	h.startReconciler(config.Reconcile{})
	h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	h.checkOffboarded("c1")
	if c := h.cluster("dup"); c.State != store.ClusterReady {
		t.Errorf("dup = %+v", c)
	}
}

func TestMoveToServerOfAnotherCluster409(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.seedArgoCD("a2")
	h.putRow("other", "a2", newServer, store.ClusterReady)
	ops, writes := opsCount(h), h.upserts()
	wantError(t, h.patchEndpoint("c1", map[string]any{"server": newServer + "/"}, cur), 409, usedBy(newServer, "other", "a2"))
	if opsCount(h) != ops || h.upserts() != writes {
		t.Error("a refused move made an Operation or wrote to ArgoCD")
	}
	if now := h.do("GET", "/v1/clusters/c1", nil); etag(now) != etag(cur) {
		t.Errorf("the cluster changed: %s", now.Body)
	}
}

// While a move runs, its cluster has both servers: the row still shows the old
// one.
func TestMoveAndOnboardOneServer(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.seedArgoCD("a2")
	entered, release := h.argo.HoldNextClusterCreate()
	moved := make(chan resp, 1)
	go func() { moved <- h.patchEndpoint("c1", map[string]any{"server": newServer}, cur) }()
	<-entered
	old := h.do("POST", "/v1/clusters", onboardOn("c2", "a2", argoServer))
	next := h.do("POST", "/v1/clusters", onboardOn("c2", "a2", newServer))
	release()
	if r := <-moved; r.Code != 200 {
		t.Fatalf("move: %d %s", r.Code, r.Body)
	}
	wantError(t, old, 409, usedBy(argoServer, "c1", "a1"))
	wantError(t, next, 409, usedBy(newServer, "c1", "a1"))
	h.nothingStored("c2")
	if r := h.do("POST", "/v1/clusters", onboardOn("c2", "a2", argoServer)); r.Code != 201 {
		t.Errorf("the old server after the move: %d %s", r.Code, r.Body)
	}
}

// A gated move is checked when it is requested, when it is approved and when it
// runs. Only an approved one holds the server.
func TestGatedMoveToServerOfAnotherCluster(t *testing.T) {
	want := usedBy(newServer, "other", "a2")
	t.Run("request", func(t *testing.T) {
		h := gatedCluster(t)
		h.seedArgoCD("a2")
		h.putRow("other", "a2", newServer, store.ClusterReady)
		ops := opsCount(h)
		wantError(t, h.gatedPatch(map[string]any{"argocd_endpoint": map[string]any{"server": newServer}}), 409, want)
		if opsCount(h) != ops || len(h.gate.seen()) != 0 {
			t.Error("a refused request made an Operation or asked the gate")
		}
	})
	t.Run("approval", func(t *testing.T) {
		h := gatedCluster(t)
		h.seedArgoCD("a2")
		op := h.requestEndpoint()
		h.putRow("other", "a2", newServer, store.ClusterReady)
		h.decide(adapter.ApprovalApproved, "")
		h.wantFailed(op.ID, want)
	})
	t.Run("run", func(t *testing.T) {
		h := gatedCluster(t)
		h.seedArgoCD("a2")
		op := h.approveEndpoint()
		h.putRow("other", "a2", newServer, store.ClusterReady)
		writes := h.upserts()
		h.startReconciler(config.Reconcile{})
		h.waitOp(op.ID, store.OpFailed)
		h.wantFailed(op.ID, want)
		if h.upserts() != writes {
			t.Error("the move wrote to ArgoCD")
		}
	})
	t.Run("an approved move holds the server", func(t *testing.T) {
		h := gatedCluster(t)
		h.seedArgoCD("a2")
		h.requestEndpoint()
		if r := h.do("POST", "/v1/clusters", onboardOn("c2", "a2", "https://10.0.0.12:6443")); r.Code != 201 {
			t.Fatalf("onboard c2: %d %s", r.Code, r.Body)
		}
		h.decide(adapter.ApprovalApproved, "")
		wantError(t, h.do("POST", "/v1/clusters", onboardOn("c3", "a2", newServer)), 409, usedBy(newServer, "c1", "a1"))
		h.nothingStored("c3")
	})
}

// Adopt follows the same rule as the 2 others, in its list and in its call.
func TestAdoptServerThatAMoveTakes409(t *testing.T) {
	h := gatedCluster(t)
	h.seedArgoCD("a2")
	h.approveEndpoint()
	h.argo.PutCluster(owned("c9", newServer, nil))
	want := usedBy(newServer, "c1", "a1")
	if got := h.unmanaged("a2")["c9@"+newServer]; got["adoptable"] != false || got["reason"] != want {
		t.Errorf("list: %v, want not adoptable: %s", got, want)
	}
	wantError(t, h.adopt("c9", map[string]any{"argocd_instance": "a2", "env": "prod"}), 409, want)
	h.nothingStored("c9")
}

// An onboarding that runs has the server also before it made a record, and
// adopt sees that when it writes its row.
func TestAdoptServerOfARunningOnboard409(t *testing.T) {
	h := twoInstances(t)
	var during resp
	*h.beforeLogin = func() {
		h.argo.PutCluster(owned("c9", argoServer, nil))
		during = h.adopt("c9", map[string]any{"argocd_instance": "a2", "env": "prod"})
	}
	if r := h.do("POST", "/v1/clusters", onboardOn("c1", "a1", argoServer)); r.Code != http.StatusConflict {
		t.Fatalf("onboard: %d %s", r.Code, r.Body) // the record of c9 is in the way
	}
	wantError(t, during, 409, usedBy(argoServer, "c1", "a1"))
	h.nothingStored("c9")
}

// The token of another tool, for the ServiceAccount that runtime-manager uses
// too, lives through the whole life of the cluster.
func TestForeignTokenSurvivesRotateAndOffboard(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	foreign := foreignToken()
	if _, err := h.kube.CoreV1().Secrets("kube-system").Create(t.Context(), foreign, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.creds.Put(t.Context(), "db://kubeconfigs/c1", []byte("admin-kubeconfig")); err != nil {
		t.Fatal(err)
	}
	body := onboardBody("c1", "a1")
	body["access"] = map[string]any{"kubeconfig_ref": "db://kubeconfigs/c1"}
	cur := h.do("POST", "/v1/clusters", body)
	if cur.Code != 201 {
		t.Fatalf("onboard: %d %s", cur.Code, cur.Body)
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken == "foreign-jwt" {
		t.Errorf("ArgoCD has the token of someone else: %+v", got)
	}
	if r := h.do("POST", "/v1/clusters/c1:rotate-token", nil, "If-Match", etag(cur)); r.Code != 200 {
		t.Fatalf("rotate: %d %s", r.Code, r.Body)
	}
	h.startReconciler(config.Reconcile{})
	op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	if !strings.Contains(op.Message, "kept ServiceAccount kube-system/argocd-manager: another login uses it") {
		t.Errorf("message = %q", op.Message)
	}
	if s := h.tokenSecrets(t); len(s) != 1 || s[0] != foreign.Name {
		t.Errorf("token Secrets = %v, want only %s", s, foreign.Name)
	}
	if _, err := h.kube.CoreV1().ServiceAccounts("kube-system").Get(t.Context(), "argocd-manager", metav1.GetOptions{}); err != nil {
		t.Errorf("ServiceAccount: %v", err)
	}
}

// foreignToken is a token Secret that another tool made.
func foreignToken() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "argocd-manager-token", Namespace: "kube-system",
			Annotations: map[string]string{corev1.ServiceAccountNameKey: "argocd-manager"}},
		Type: corev1.SecretTypeServiceAccountToken,
		Data: map[string][]byte{"token": []byte("foreign-jwt"), "ca.crt": []byte("ca")},
	}
}
