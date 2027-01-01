package api_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/satoken"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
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
	if err := h.store.SetRecordServers(t.Context(), h.cluster("failed"), nil); err != nil {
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

// oldTokenName is a token Secret from a build before the cluster label. Each
// cluster on that API server used it.
const oldTokenName = "argocd-manager-token"

// sharedPair is a database from before the rule: c1 on a1 and dup on a2 are
// READY at argoServer, and both log in with one token Secret that has no
// cluster label. It returns the ArgoCD of a2.
func sharedPair(t *testing.T) (*harness, *argocdfake.Server) {
	t.Helper()
	h := newHarness(t)
	h.seedArgoCD("a1")
	argo2 := argocdfake.New("argo-token")
	t.Cleanup(argo2.Close)
	if r := h.do("POST", "/v1/argocd-instances", map[string]any{"name": "a2", "url": argo2.URL()}); r.Code != 201 {
		t.Fatalf("create a2: %d %s", r.Code, r.Body)
	}
	if r := h.do("PUT", "/v1/argocd-instances/a2/credentials", map[string]any{"token": "argo-token"}); r.Code != 204 {
		t.Fatalf("credentials of a2: %d %s", r.Code, r.Body)
	}
	old := foreignToken()
	old.Labels = map[string]string{satoken.ManagedByLabel: satoken.ManagedByValue, satoken.TokenLabel: "argocd-manager"}
	old.Data["token"] = []byte("old-jwt")
	if _, err := h.kube.CoreV1().Secrets("kube-system").Create(t.Context(), old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.creds.Put(t.Context(), "db://kubeconfigs/all", []byte("admin-kubeconfig")); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{"c1", "a1"}, {"dup", "a2"}} {
		if r := h.do("POST", "/v1/clusters", sharedBody(c[0], c[1])); r.Code != 201 {
			t.Fatalf("onboard %s: %d %s", c[0], r.Code, r.Body)
		}
		storetest.Exec(t, h.store, `UPDATE clusters SET state = 'OFFBOARDED'`) // frees the server for the next one
	}
	storetest.Exec(t, h.store, `UPDATE clusters SET state = 'READY'`)
	for name, got := range map[string][]argoapi.Cluster{"c1": h.argo.ClustersNamed("c1"), "dup": argo2.ClustersNamed("dup")} {
		if len(got) != 1 || got[0].Config.BearerToken != "old-jwt" {
			t.Fatalf("%s in ArgoCD = %+v, want the shared token", name, got)
		}
	}
	return h, argo2
}

func sharedBody(name, instance string) map[string]any {
	b := onboardOn(name, instance, argoServer)
	b["access"] = map[string]any{"kubeconfig_ref": "db://kubeconfigs/all"}
	return b
}

// changeWhenFree is change, sent again while another operation holds the cluster.
func (h *harness) changeWhenFree(method, cluster, path string, body any) (r resp) {
	h.t.Helper()
	eventually(h.t, 10*time.Second, cluster+" to be free", func() bool {
		r = h.change(method, cluster, path, body)
		return !strings.Contains(r.Body.String(), "another operation is running")
	})
	return r
}

// change sends a change to a cluster with its current ETag.
func (h *harness) change(method, cluster, path string, body any) resp {
	h.t.Helper()
	cur := h.do("GET", "/v1/clusters/"+cluster, nil)
	return h.do(method, "/v1/clusters/"+cluster+path, body, "If-Match", etag(cur))
}

// loginLives fails when the token that ArgoCD has for a cluster is not in a
// Secret on the cluster, or the ServiceAccount or its binding is gone.
func (h *harness) loginLives(argo *argocdfake.Server, name string) {
	h.t.Helper()
	recs := argo.ClustersNamed(name)
	if len(recs) != 1 {
		h.t.Fatalf("ArgoCD records of %s = %+v", name, recs)
	}
	list, err := h.kube.CoreV1().Secrets("kube-system").List(h.t.Context(), metav1.ListOptions{})
	if err != nil {
		h.t.Fatal(err)
	}
	live := slices.ContainsFunc(list.Items, func(s corev1.Secret) bool { return string(s.Data["token"]) == recs[0].Config.BearerToken })
	_, saErr := h.kube.CoreV1().ServiceAccounts("kube-system").Get(h.t.Context(), "argocd-manager", metav1.GetOptions{})
	_, crbErr := h.kube.RbacV1().ClusterRoleBindings().Get(h.t.Context(), "argocd-manager", metav1.GetOptions{})
	if !live || saErr != nil || crbErr != nil {
		h.t.Errorf("the login of %s is dead: token Secret there %v, ServiceAccount %v, binding %v", name, live, saErr, crbErr)
	}
}

// nothingOnCluster fails when an object of the login is left.
func (h *harness) nothingOnCluster() {
	h.t.Helper()
	_, saErr := h.kube.CoreV1().ServiceAccounts("kube-system").Get(h.t.Context(), "argocd-manager", metav1.GetOptions{})
	_, crbErr := h.kube.RbacV1().ClusterRoleBindings().Get(h.t.Context(), "argocd-manager", metav1.GetOptions{})
	if s := h.tokenSecrets(h.t); len(s) != 0 || saErr == nil || crbErr == nil {
		h.t.Errorf("left: token Secrets %v, ServiceAccount %v, binding %v", s, saErr == nil, crbErr == nil)
	}
}

const dupShared = "cluster dup of ArgoCD instance a2 used the same API server then"

// labelled returns the token Secrets with the label of a cluster.
func (h *harness) labelled(cluster string) []string {
	h.t.Helper()
	list, err := h.kube.CoreV1().Secrets("kube-system").List(h.t.Context(), metav1.ListOptions{LabelSelector: satoken.TokenClusterLabel + "=" + cluster})
	if err != nil {
		h.t.Fatal(err)
	}
	var names []string
	for _, s := range list.Items {
		names = append(names, s.Name)
	}
	return names
}

// A rotation or an offboard of one of 2 clusters that share a server deletes
// its own old tokens, and never the login of the other. The last one removes
// everything.
func TestSharedServerKeepsTheOtherLogin(t *testing.T) {
	for _, rotate := range []bool{true, false} {
		t.Run(fmt.Sprintf("rotate %v", rotate), func(t *testing.T) {
			h, argo2 := sharedPair(t)
			if rotate {
				var first []string
				for i := range 2 {
					r := h.change("POST", "c1", ":rotate-token", nil)
					if r.Code != 200 {
						t.Fatalf("rotate: %d %s", r.Code, r.Body)
					}
					want := "note: token rotated; the old token Secret kube-system/" + oldTokenName + " was kept, because " + dupShared + "; delete it when no cluster logs in with it"
					if msg := r.json(t)["last_error"]; msg != want {
						t.Errorf("last_error = %q, want %q", msg, want)
					}
					now := h.labelled("c1")
					if len(now) != 1 || i == 1 && now[0] == first[0] {
						t.Errorf("token Secrets of c1 = %v, before %v; want only a new one", now, first)
					}
					first = now
					if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken == "old-jwt" {
						t.Errorf("c1 in ArgoCD = %+v, want a new token", got)
					}
					h.loginLives(h.argo, "c1")
					h.loginLives(argo2, "dup")
				}
			}
			h.startReconciler(config.Reconcile{})
			op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
			want := "offboarded; ServiceAccount kept: serviceaccount-token: kept ServiceAccount kube-system/argocd-manager, ClusterRoleBinding argocd-manager, token Secret kube-system/" + oldTokenName + ": " + dupShared
			if op.Message != want {
				t.Errorf("message = %q, want %q", op.Message, want)
			}
			h.checkOffboarded("c1")
			if now := h.tokenSecrets(t); !slices.Equal(now, []string{oldTokenName}) {
				t.Errorf("token Secrets = %v, want only the old one", now)
			}
			h.loginLives(argo2, "dup")

			op = h.waitOp(h.offboardOp(h.offboard("dup", "")), store.OpSucceeded)
			if op.Message != "offboarded" {
				t.Errorf("message of the last one = %q", op.Message)
			}
			h.nothingOnCluster()
		})
	}
}

// When the other cluster is gone, a rotation deletes the old Secret too, and
// the note goes.
func TestRotateAfterTheOtherClusterIsGone(t *testing.T) {
	h, _ := sharedPair(t)
	if r := h.change("POST", "c1", ":rotate-token", nil); r.Code != 200 {
		t.Fatalf("rotate: %d %s", r.Code, r.Body)
	}
	h.setState("dup", store.ClusterOffboarded)
	r := h.change("POST", "c1", ":rotate-token", nil)
	if r.Code != 200 || r.json(t)["last_error"] != "" {
		t.Fatalf("rotate: %d %s", r.Code, r.Body)
	}
	if now := h.tokenSecrets(t); len(now) != 1 || !slices.Equal(now, h.labelled("c1")) {
		t.Errorf("token Secrets = %v, want only the new one", now)
	}
	h.loginLives(h.argo, "c1")
}

// c1 is OFFBOARDED here, but another runtime-manager may have a cluster c1 on
// the same API server. A Secret with the name of another cluster is never ours
// to delete.
func TestOffboardKeepsTheTokenOfAnOffboardedCluster(t *testing.T) {
	h, _ := sharedPair(t)
	h.startReconciler(config.Reconcile{})
	h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	other := foreignToken()
	other.Name = "argocd-manager-token-0a1b2c3d"
	other.Labels = map[string]string{satoken.ManagedByLabel: satoken.ManagedByValue, satoken.TokenLabel: "argocd-manager", satoken.TokenClusterLabel: "c1"}
	if _, err := h.kube.CoreV1().Secrets("kube-system").Create(t.Context(), other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	op := h.waitOp(h.offboardOp(h.offboard("dup", "")), store.OpSucceeded)
	if !strings.Contains(op.Message, "kept ServiceAccount kube-system/argocd-manager: another login uses it (token Secret "+other.Name+")") {
		t.Errorf("message = %q", op.Message)
	}
	if now := h.tokenSecrets(t); !slices.Equal(now, []string{other.Name}) {
		t.Errorf("token Secrets = %v, want only %s", now, other.Name)
	}
}

// Without a kubeconfig the message is the same as for a cluster that shares
// nothing.
func TestOffboardSharedServerWithoutKubeconfig(t *testing.T) {
	h, _ := sharedPair(t)
	storetest.Exec(t, h.store, `UPDATE clusters SET access_config = '{}' WHERE name = 'c1'`)
	h.startReconciler(config.Reconcile{})
	op := h.waitOp(h.offboardOp(h.offboard("c1", "")), store.OpSucceeded)
	if !strings.HasPrefix(op.Message, "offboarded; ServiceAccount kept: ") || strings.Contains(op.Message, "dup") || !strings.Contains(op.Message, "kubeconfig") {
		t.Errorf("message = %q", op.Message)
	}
}

// The note of a rotation is not an error: every real error shows over it. A
// flow that has nothing to say leaves it.
func TestRotateNoteDoesNotHideErrors(t *testing.T) {
	noted := func(t *testing.T) (*harness, string) {
		h, _ := sharedPair(t)
		if r := h.change("POST", "c1", ":rotate-token", nil); r.Code != 200 {
			t.Fatalf("rotate: %d %s", r.Code, r.Body)
		}
		note := h.cluster("c1").LastError
		if !strings.HasPrefix(note, "note: ") {
			t.Fatalf("last_error = %q", note)
		}
		return h, note
	}
	shows := func(h *harness, prefix string) {
		h.t.Helper()
		eventually(h.t, 10*time.Second, "the error "+prefix, func() bool { return strings.HasPrefix(h.cluster("c1").LastError, prefix) })
	}
	t.Run("project", func(t *testing.T) {
		h, _ := noted(t)
		h.argo.PutProject(teamProject())
		h.startReconciler(config.Reconcile{})
		shows(h, "project: ")
	})
	t.Run("refresh", func(t *testing.T) {
		h, note := noted(t)
		if err := h.creds.Put(t.Context(), "db://ca", []byte("CA-1")); err != nil {
			t.Fatal(err)
		}
		if r := h.change("PATCH", "c1", "/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{"ca_ref": "db://ca"}}); r.Code != 200 {
			t.Fatalf("patch: %d %s", r.Code, r.Body)
		}
		if got := h.cluster("c1").LastError; got != note {
			t.Errorf("after a new CA = %q, want the note", got)
		}
		h.startReconciler(config.Reconcile{CredentialRefresh: time.Millisecond})
		h.passes(3)
		if got := h.cluster("c1").LastError; got != note {
			t.Errorf("after passes with no error = %q, want the note", got)
		}
		if err := h.creds.Put(t.Context(), "db://ca", []byte("CA-2")); err != nil {
			t.Fatal(err)
		}
		eventually(t, 10*time.Second, "the refresh", func() bool { return slices.Contains(h.auditActions("cluster/c1"), "refresh-login") })
		if got := h.cluster("c1").LastError; got != note {
			t.Errorf("after a good refresh = %q, want the note", got)
		}
		storetest.Exec(t, h.store, `UPDATE clusters SET argocd_endpoint = argocd_endpoint || '{"ca_ref": "db://gone"}' WHERE name = 'c1'`)
		shows(h, "credential refresh: ")
	})
	t.Run("a new life", func(t *testing.T) {
		h, _ := noted(t)
		h.setState("c1", store.ClusterOffboarded)
		h.setState("dup", store.ClusterOffboarded)
		if err := h.argoClient().DeleteClusterByServer(t.Context(), argoServer); err != nil {
			t.Fatal(err)
		}
		if r := h.do("POST", "/v1/clusters", sharedBody("c1", "a1")); r.Code != 201 || r.json(t)["last_error"] != "" {
			t.Errorf("onboard again: %d %s", r.Code, r.Body)
		}
	})
}

// Every other call goes on working for 2 clusters that share a server, and
// leaves the login of the other one as it is.
func TestExistingSharedServerKeepsWorking(t *testing.T) {
	h, argo2 := sharedPair(t)
	if r := h.do("POST", "/v1/clusters", sharedBody("c1", "a1")); r.Code != 200 {
		t.Fatalf("the same onboard again: %d %s", r.Code, r.Body)
	}
	// A new CA at the same server, then a refresh of it.
	if err := h.creds.Put(t.Context(), "db://ca", []byte("CA-1")); err != nil {
		t.Fatal(err)
	}
	if r := h.change("PATCH", "c1", "/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{"ca_ref": "db://ca"}}); r.Code != 200 {
		t.Fatalf("new CA: %d %s", r.Code, r.Body)
	}
	if err := h.creds.Put(t.Context(), "db://ca", []byte("CA-2")); err != nil {
		t.Fatal(err)
	}
	h.startReconciler(config.Reconcile{})
	eventually(t, 10*time.Second, "the refresh", func() bool {
		got := h.argo.ClustersNamed("c1")
		return len(got) == 1 && string(got[0].Config.TLSClientConfig.CAData) == "CA-2"
	})
	eventually(t, 10*time.Second, "the end of the refresh", func() bool { return slices.Contains(h.auditActions("cluster/c1"), "refresh-login") })
	h.loginLives(h.argo, "c1")
	h.loginLives(argo2, "dup")
	// A move away frees nothing that dup needs, and then c1 cannot come back. The
	// reconciler can hold the cluster for a moment.
	if r := h.changeWhenFree("PATCH", "c1", "/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{"server": newServer}}); r.Code != 200 {
		t.Fatalf("move away: %d %s", r.Code, r.Body)
	}
	h.loginLives(h.argo, "c1")
	h.loginLives(argo2, "dup")
	wantError(t, h.changeWhenFree("PATCH", "c1", "/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{"server": argoServer}}), 409, usedBy(argoServer, "dup", "a2"))
}

// A login change is for the strategies that do not rotate.
func TestSharedServerLoginChange(t *testing.T) {
	h := twoInstances(t)
	if r := h.do("POST", "/v1/clusters", providedTokenBody("c1", map[string]any{"strategy": "provided-token", "material": map[string]any{"token": "t1"}})); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.putRow("dup", "a2", argoServer, store.ClusterReady)
	if r := h.change("PUT", "c1", "/argocd-auth", map[string]any{"material": map[string]any{"token": "t2"}}); r.Code != 200 {
		t.Fatalf("login change: %d %s", r.Code, r.Body)
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "t2" {
		t.Errorf("c1 in ArgoCD = %+v", got)
	}
}

// A half-done onboarding keeps the server it has already: the same call
// finishes it, also when another cluster shares the server. It cannot go to
// another server that someone uses.
func TestOnboardRetryAtItsOwnSharedServer(t *testing.T) {
	h := halfOnboard(t) // c1 made its record at argoServer
	h.seedArgoCD("a2")
	h.putRow("dup", "a2", argoServer, store.ClusterReady)
	h.putRow("other", "a2", newServer, store.ClusterReady)
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(newServer)), 409, usedBy(newServer, "other", "a2"))
	if r := h.do("POST", "/v1/clusters", onboardAt(argoServer)); r.Code != 201 {
		t.Fatalf("retry: %d %s", r.Code, r.Body)
	}
	h.ours(argoServer)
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
	want := usedBy(newServer, "c1", "a1") + "; an endpoint change of c1 to this server runs now"
	if got := h.unmanaged("a2")["c9@"+newServer]; got["adoptable"] != false || got["reason"] != want {
		t.Errorf("list: %v, want not adoptable: %s", got, want)
	}
	wantError(t, h.adopt("c9", map[string]any{"argocd_instance": "a2"}), 409, want)
	h.nothingStored("c9")
}

// An onboarding that runs has the server also before it made a record, and
// adopt sees that when it writes its row.
func TestAdoptServerOfARunningOnboard409(t *testing.T) {
	h := twoInstances(t)
	var during resp
	*h.beforeLogin = func() {
		h.argo.PutCluster(owned("c9", argoServer, nil))
		during = h.adopt("c9", map[string]any{"argocd_instance": "a2"})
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
