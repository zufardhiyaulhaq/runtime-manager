package reconcile_test

import (
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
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

	storetest.Exec(t, e.store, `UPDATE clusters SET origin = 'onboarded', record_servers = '{https://10.0.0.10:6443}' WHERE name = 'c1'`)
	if kept, err := m.DeleteRecords(bg, client, "c1"); err != nil || len(kept) != 0 || len(e.argo.ClustersNamed("c1")) != 0 {
		t.Errorf("onboarded: err %v, records %v, want the record deleted", err, e.argo.ClustersNamed("c1"))
	}
}
