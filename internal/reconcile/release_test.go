package reconcile_test

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// The step that deletes the records reads the origin itself, so an offboard
// that works from an old row cannot delete the record of an adopted cluster.
func TestDeleteRecordsRefusesAdopted(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: "https://10.0.0.10:6443"})
	m := reconcile.New(e.deps)
	client := e.deps.NewArgoCD(adapter.ArgoCDInstance{Name: "a1", URL: e.argo.URL(), Token: "argo-token"})

	storetest.Exec(t, e.store, `UPDATE clusters SET origin = 'adopted' WHERE name = 'c1'`)
	if _, err := m.DeleteRecords(bg, client, "c1"); err == nil || !strings.Contains(err.Error(), "cluster c1 is adopted") {
		t.Errorf("err = %v, want one that says adopted", err)
	}
	if calls := e.argo.ClusterCalls(); len(calls) != 0 {
		t.Errorf("calls = %v, want none", calls)
	}

	storetest.Exec(t, e.store, `UPDATE clusters SET origin = 'onboarded', state = 'OFFBOARDING', record_servers = '{https://10.0.0.10:6443}' WHERE name = 'c1'`)
	if kept, err := m.DeleteRecords(bg, client, "c1"); err != nil || len(kept) != 0 || len(e.argo.ClustersNamed("c1")) != 0 {
		t.Errorf("onboarded: err %v, records %v, want the record deleted", err, e.argo.ClustersNamed("c1"))
	}
}

// Each server leaves record_servers when its record is deleted. So when a later
// delete fails, the next try leaves a record that someone made there since.
func TestDeleteRecordsForgetsEachDeletedRecord(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	const first, second = "https://10.0.0.10:6443", "https://10.0.0.11:6443"
	storetest.Exec(t, e.store, `UPDATE clusters SET state = 'OFFBOARDING', record_servers = $1`, []string{second, first})
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: first})
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: second})
	e.argo.FailClusterDelete(second)
	m := reconcile.New(e.deps)
	client := e.deps.NewArgoCD(adapter.ArgoCDInstance{Name: "a1", URL: e.argo.URL(), Token: "argo-token"})
	if _, err := m.DeleteRecords(bg, client, "c1"); err == nil || !strings.Contains(err.Error(), second) {
		t.Fatalf("err = %v, want the failed delete of %s", err, second)
	}
	if cl, _ := e.store.GetCluster(bg, "c1"); !slices.Equal(cl.RecordServers, []string{second}) {
		t.Errorf("record_servers = %v, want only %s", cl.RecordServers, second)
	}
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: first, Config: api.ClusterConfig{BearerToken: "team"}})
	kept, err := m.DeleteRecords(bg, client, "c1")
	if err != nil || !slices.Equal(kept, []string{first}) {
		t.Errorf("kept %v, err %v, want %s kept", kept, err, first)
	}
	if got := e.argo.Clusters(); len(got) != 1 || got[first].Config.BearerToken != "team" {
		t.Errorf("%d records, want only the team's", len(got))
	}
}

// The url of the ArgoCD changes while the offboard of an unfinished onboarding
// deletes its records. The list, which the change emptied, does not come back: in
// the new ArgoCD it would count as proof.
func TestDeleteRecordsWhileURLChanges(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	const first, second = "https://10.0.0.10:6443", "https://10.0.0.11:6443"
	storetest.Exec(t, e.store, `UPDATE clusters SET state = 'OFFBOARDING', unfinished = true, record_servers = $1`, []string{first, second})
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: first})
	e.argo.PutCluster(api.Cluster{Name: "c1", Server: second})
	target, err := url.Parse(e.argo.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			storetest.Exec(t, e.store, `UPDATE argocd_instances SET url = 'https://argocd.example.com'`)
			if err := e.store.InTx(bg, func(tx *store.Tx) error { return tx.ForgetOnboardingRecords("a1") }); err != nil {
				t.Error(err)
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(old.Close)
	storetest.Exec(t, e.store, `UPDATE argocd_instances SET url = $1`, old.URL)
	client := e.deps.NewArgoCD(adapter.ArgoCDInstance{Name: "a1", URL: old.URL, Token: "argo-token"})
	if _, err := reconcile.New(e.deps).DeleteRecords(bg, client, "c1"); err == nil || !strings.Contains(err.Error(), "the url of ArgoCD instance a1 changed") {
		t.Errorf("err = %v", err)
	}
	if cl, _ := e.store.GetCluster(bg, "c1"); len(cl.RecordServers) != 0 {
		t.Errorf("record_servers = %v, want none", cl.RecordServers)
	}
	if n := len(e.argo.ClustersNamed("c1")); n != 1 {
		t.Errorf("%d records in the old ArgoCD, want 1: the second delete was not sent", n)
	}
}
