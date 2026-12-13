package clusterlogin_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const (
	oldServer = "https://10.0.0.10:6443"
	newServer = "https://10.0.0.20:6443"
)

func argo(t *testing.T) (*argocd.Client, *argocdfake.Server) {
	t.Helper()
	f := argocdfake.New("argo-token")
	t.Cleanup(f.Close)
	return argocd.New(adapter.ArgoCDInstance{Name: "a1", URL: f.URL(), Token: "argo-token"}, http.DefaultClient), f
}

func rec(name, server, token string) api.Cluster {
	return api.Cluster{Name: name, Server: server, Config: api.ClusterConfig{BearerToken: token}}
}

func count(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func index(calls []string, prefix string) int {
	for i, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func TestPushSameServerUpserts(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	stale, err := clusterlogin.Push(ctx, c, rec("c1", oldServer, "new"))
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale %v err %v", stale, err)
	}
	calls := f.ClusterCalls()
	if count(calls, "POST /api/v1/clusters?upsert=true") != 1 || count(calls, "POST ") != 1 || count(calls, "DELETE ") != 0 {
		t.Errorf("calls = %v", calls)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "new" {
		t.Errorf("records = %+v", got)
	}
}

func TestPushNewServerCreatesThenDeletes(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	stale, err := clusterlogin.Push(ctx, c, rec("c1", newServer, "new"))
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale %v err %v", stale, err)
	}
	calls := f.ClusterCalls()
	create := index(calls, "POST /api/v1/clusters")
	del := index(calls, "DELETE /api/v1/clusters/https%3A%2F%2F10.0.0.10%3A6443")
	if create < 0 || calls[create] != "POST /api/v1/clusters" || del < 0 || del < create || count(calls, "DELETE ") != 1 {
		t.Errorf("calls = %v", calls)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Server != newServer || got[0].Config.BearerToken != "new" {
		t.Errorf("records = %+v", got)
	}
}

func TestPushServerTaken(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c2", newServer, "c2-token"))
	before := f.Clusters()
	_, err := clusterlogin.Push(ctx, c, rec("c1", newServer, "c1-token"))
	if !errors.Is(err, clusterlogin.ErrServerTaken) || !strings.Contains(err.Error(), "c2") {
		t.Fatalf("err = %v", err)
	}
	if !reflect.DeepEqual(f.Clusters(), before) {
		t.Errorf("records changed: %+v", f.Clusters())
	}
	if calls := f.ClusterCalls(); count(calls, "DELETE ") != 0 || count(calls, "POST ") != 0 {
		t.Errorf("calls = %v", calls)
	}
}

func TestPushRejectedServerChangesNothing(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.RejectServer(newServer)
	before := f.Clusters()
	stale, err := clusterlogin.Push(ctx, c, rec("c1", newServer, "new"))
	if err == nil || !strings.Contains(err.Error(), "failed to get server version") || len(stale) != 0 {
		t.Fatalf("stale %v err %v", stale, err)
	}
	if !reflect.DeepEqual(f.Clusters(), before) {
		t.Errorf("records changed: %+v", f.Clusters())
	}
	if calls := f.ClusterCalls(); count(calls, "DELETE ") != 0 {
		t.Errorf("calls = %v", calls)
	}
}

func TestPushReportsStale(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.FailClusterDelete(oldServer)
	stale, err := clusterlogin.Push(ctx, c, rec("c1", newServer, "new"))
	if err == nil || !reflect.DeepEqual(stale, []string{oldServer}) {
		t.Fatalf("stale %v err %v", stale, err)
	}
	if got := f.ClustersNamed("c1"); len(got) != 2 {
		t.Fatalf("records after failed delete = %+v", got)
	}
	stale, err = clusterlogin.Push(ctx, c, rec("c1", newServer, "new"))
	if err != nil || len(stale) != 0 {
		t.Fatalf("second push: stale %v err %v", stale, err)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Server != newServer {
		t.Errorf("records = %+v", got)
	}
}

// TestPushDeletesOnlyOwnName: if the list ignores its name filter, Push must
// still delete only records named next.Name.
func TestPushDeletesOnlyOwnName(t *testing.T) {
	const otherServer = "https://10.0.0.30:6443"
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.PutCluster(rec("c2", otherServer, "c2-token"))
	f.IgnoreNameFilter()
	stale, err := clusterlogin.Push(ctx, c, rec("c1", newServer, "new"))
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale %v err %v", stale, err)
	}
	if got := f.ClustersNamed("c2"); len(got) != 1 || got[0].Server != otherServer || got[0].Config.BearerToken != "c2-token" {
		t.Errorf("c2 records = %+v", got)
	}
	calls := f.ClusterCalls()
	if count(calls, "DELETE /api/v1/clusters/https%3A%2F%2F10.0.0.30%3A6443") != 0 || count(calls, "DELETE ") != 1 {
		t.Errorf("calls = %v", calls)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Server != newServer {
		t.Errorf("c1 records = %+v", got)
	}
}

// Real ArgoCD lists only the first record for ?name=. Push must still find
// and delete every old record with its name.
func TestPushDeletesEveryOldRecord(t *testing.T) {
	const old2 = "https://10.0.0.11:6443"
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.PutCluster(rec("c1", old2, "old-2"))
	stale, err := clusterlogin.Push(ctx, c, rec("c1", newServer, "new"))
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale %v err %v", stale, err)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Server != newServer {
		t.Errorf("records = %+v", got)
	}
}

// A 404 on a delete does not prove the record is gone (a wrong path answers
// 404 too). Push lists the server again and reports the record as stale.
func TestPushDelete404KeepsStale(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.FailClusterDeleteWith(oldServer, http.StatusNotFound)
	stale, err := clusterlogin.Push(ctx, c, rec("c1", newServer, "new"))
	if !errors.Is(err, clusterlogin.ErrCleanup) || !reflect.DeepEqual(stale, []string{oldServer}) {
		t.Fatalf("stale %v err %v, want the old server as stale", stale, err)
	}
}

// Real ArgoCD answers 403 to a delete of a record that is already gone. The
// re-list by server shows it gone, so it is not stale.
func TestPushDeleteMissingIsGone(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.ForbidMissingClusterDelete()
	f.RemoveBeforeDelete(oldServer)
	stale, err := clusterlogin.Push(ctx, c, rec("c1", newServer, "new"))
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale %v err %v", stale, err)
	}
	calls := f.ClusterCalls()
	if last := calls[len(calls)-1]; last != "GET /api/v1/clusters?server=https%3A%2F%2F10.0.0.10%3A6443" {
		t.Errorf("last call = %q, want a re-list by server", last)
	}
}

func TestPushNewForeignRecordConflict(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "foreign"))
	_, err := clusterlogin.PushNew(ctx, c, rec("c1", newServer, "new"), "")
	if !errors.Is(err, clusterlogin.ErrNameTaken) || !strings.Contains(err.Error(), oldServer) {
		t.Fatalf("err = %v", err)
	}
	if count(f.ClusterCalls(), "POST ") != 0 || count(f.ClusterCalls(), "DELETE ") != 0 {
		t.Errorf("calls = %v", f.ClusterCalls())
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Server != oldServer {
		t.Errorf("records = %+v", got)
	}
}

func TestPushNewDeletesOnlyEarlierAttempt(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "earlier"))
	stale, err := clusterlogin.PushNew(ctx, c, rec("c1", newServer, "new"), oldServer+"/")
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale %v err %v", stale, err)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Server != newServer {
		t.Errorf("records = %+v", got)
	}
}

func TestPushTrimsServer(t *testing.T) {
	c, f := argo(t)
	stale, err := clusterlogin.Push(ctx, c, rec("c1", newServer+"/", "new"))
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale %v err %v", stale, err)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Server != newServer {
		t.Errorf("records = %+v", got)
	}
	if n := count(f.ClusterCalls(), "DELETE "); n != 0 {
		t.Errorf("calls = %v", f.ClusterCalls())
	}
}

// The leftover message tells the operator how to finish the cleanup.
func TestLeftoverMessageNamesRemedy(t *testing.T) {
	for _, msg := range []string{
		clusterlogin.LeftoverMessage([]string{oldServer}, nil),
		clusterlogin.LeftoverMessage(nil, clusterlogin.ErrCleanup),
	} {
		if !strings.Contains(msg, "PATCH argocd-endpoint (an empty argocd_endpoint is fine) to delete it") {
			t.Errorf("message = %q, want the remedy", msg)
		}
	}
}

// A record with the same name at the same server is not proof of ownership:
// only prev is. PushNew never replaces the login in such a record.
func TestPushNewSameServerForeignRecordConflict(t *testing.T) {
	for _, prev := range []string{"", newServer} {
		c, f := argo(t)
		f.PutCluster(rec("c1", oldServer, "foreign"))
		_, err := clusterlogin.PushNew(ctx, c, rec("c1", oldServer+"/", "new"), prev)
		if !errors.Is(err, clusterlogin.ErrNameTaken) || !strings.Contains(err.Error(), "/v1/clusters/c1:adopt") {
			t.Fatalf("prev %q: err = %v, want ErrNameTaken that names :adopt", prev, err)
		}
		if n := count(f.ClusterCalls(), "GET "); n != len(f.ClusterCalls()) {
			t.Errorf("prev %q: calls = %v, want reads only", prev, f.ClusterCalls())
		}
		if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "foreign" {
			t.Errorf("prev %q: the record changed", prev)
		}
	}
}

func TestPushNewSameServerAsEarlierAttemptUpserts(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "earlier"))
	if _, err := clusterlogin.PushNew(ctx, c, rec("c1", oldServer, "new"), oldServer); err != nil {
		t.Fatal(err)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "new" {
		t.Errorf("records = %+v", got)
	}
}
