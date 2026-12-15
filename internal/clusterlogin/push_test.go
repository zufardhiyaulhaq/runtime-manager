package clusterlogin_test

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const (
	oldServer  = "https://10.0.0.10:6443"
	oldServer2 = "https://10.0.0.11:6443"
	newServer  = "https://10.0.0.20:6443"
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

// push is clusterlogin.Push for an onboarded cluster with record r, whose old
// records in these tests are all ours. It returns Left.Stale.
func push(c *argocd.Client, r api.Cluster) ([]string, error) {
	left, err := pushMine(c, r, mine(oldServer, oldServer2))
	if len(left.Foreign) != 0 {
		return nil, fmt.Errorf("foreign = %v, want none", left.Foreign)
	}
	return left.Stale, err
}

func pushMine(c *argocd.Client, r api.Cluster, m *clusterlogin.Mine) (clusterlogin.Left, error) {
	return clusterlogin.Push(ctx, c, store.Cluster{Name: r.Name, Origin: store.OriginOnboarded}, r.Server, r.Config, m)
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
	stale, err := push(c, rec("c1", oldServer, "new"))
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
	stale, err := push(c, rec("c1", newServer, "new"))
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
	_, err := push(c, rec("c1", newServer, "c1-token"))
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
	stale, err := push(c, rec("c1", newServer, "new"))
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
	m := mine(oldServer)
	left, err := pushMine(c, rec("c1", newServer, "new"), m)
	if err == nil || !reflect.DeepEqual(left.Stale, []string{oldServer}) || !reflect.DeepEqual(m.Servers, []string{newServer, oldServer}) {
		t.Fatalf("left %+v err %v mine %v", left, err, m.Servers)
	}
	if got := f.ClustersNamed("c1"); len(got) != 2 {
		t.Fatalf("records after failed delete = %+v", got)
	}
	left, err = pushMine(c, rec("c1", newServer, "new"), m)
	if err != nil || len(left.Stale) != 0 || !reflect.DeepEqual(m.Servers, []string{newServer}) {
		t.Fatalf("second push: left %+v err %v mine %v", left, err, m.Servers)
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
	stale, err := push(c, rec("c1", newServer, "new"))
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
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.PutCluster(rec("c1", oldServer2, "old-2"))
	stale, err := push(c, rec("c1", newServer, "new"))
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
	stale, err := push(c, rec("c1", newServer, "new"))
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
	stale, err := push(c, rec("c1", newServer, "new"))
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale %v err %v", stale, err)
	}
	calls := f.ClusterCalls()
	if last := calls[len(calls)-1]; last != "GET /api/v1/clusters?server=https%3A%2F%2F10.0.0.10%3A6443" {
		t.Errorf("last call = %q, want a re-list by server", last)
	}
}

// A record that cannot be deleted while the list works is a problem of that one
// record. The kind of the delete's error says nothing more, so it is left out:
// callers would take it for a failure of the whole ArgoCD, or for "gone".
func TestDeleteRecordStillThere(t *testing.T) {
	const hint = "a proxy in front of ArgoCD may refuse an encoded slash (%2F) in a path"
	for name, tc := range map[string]struct {
		fail func(f *argocdfake.Server)
		text string
		hint bool
	}{
		"a proxy's 404":         {func(f *argocdfake.Server) { f.ProxyNotFound("DELETE /api/v1/clusters") }, "404", true},
		"a proxy's 400":         {func(f *argocdfake.Server) { f.FailNext("DELETE /api/v1/clusters", 400) }, "400", true},
		"a proxy's 401":         {func(f *argocdfake.Server) { f.FailNext("DELETE /api/v1/clusters", 401) }, "401", true},
		"a proxy's 504":         {func(f *argocdfake.Server) { f.FailNext("DELETE /api/v1/clusters", 504) }, "504", false},
		"no answer":             {func(f *argocdfake.Server) { f.Hang("DELETE", "https:") }, "no answer in time", false},
		"ArgoCD's own 500":      {func(f *argocdfake.Server) { f.FailNextWith("DELETE /api/v1/clusters", 500, 13) }, "500", false},
		"ArgoCD's own 403":      {func(f *argocdfake.Server) { f.FailNextWith("DELETE /api/v1/clusters", 403, 7) }, "403", false},
		"ArgoCD's own 404":      {func(f *argocdfake.Server) { f.FailNextWith("DELETE /api/v1/clusters", 404, 5) }, "404", false},
		"ArgoCD's own 401 (16)": {func(f *argocdfake.Server) { f.FailNextWith("DELETE /api/v1/clusters", 401, 16) }, "401", false},
	} {
		t.Run(name, func(t *testing.T) {
			_, f := argo(t)
			c := argocd.New(adapter.ArgoCDInstance{Name: "a1", URL: f.URL(), Token: "argo-token"}, &http.Client{Timeout: 300 * time.Millisecond})
			f.PutCluster(rec("c1", oldServer, "old"))
			tc.fail(f)
			err := clusterlogin.DeleteRecord(ctx, c, oldServer)
			if err == nil {
				t.Fatal("no error, and the record is still there")
			}
			for _, kind := range []error{argocd.ErrUnavailable, argocd.ErrServer, argocd.ErrTimeout, argocd.ErrNotFound, argocd.ErrUnauthorized} {
				if errors.Is(err, kind) {
					t.Errorf("err is a %q: %v", kind, err)
				}
			}
			var ae *argocd.Error
			if errors.As(err, &ae) {
				t.Errorf("err has the status of the delete: %v", err)
			}
			if !strings.Contains(err.Error(), tc.text) || strings.Contains(err.Error(), hint) != tc.hint {
				t.Errorf("err = %v, want %q, and what to do about a proxy: %v", err, tc.text, tc.hint)
			}
		})
	}
}

// When the list fails too, the whole ArgoCD can be down.
func TestDeleteRecordListFailsToo(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.ProxyNotFound("/api/v1/clusters")
	if err := clusterlogin.DeleteRecord(ctx, c, oldServer); !errors.Is(err, argocd.ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

// mine is a Mine that saves nowhere.
func mine(servers ...string) *clusterlogin.Mine {
	return &clusterlogin.Mine{Servers: servers, Save: func([]string) error { return nil }, Check: func() error { return nil }}
}

// The cluster is looked at before each delete, not only before the first one.
func TestPushChecksBeforeEachDelete(t *testing.T) {
	c, f := argo(t)
	const older = "https://10.0.0.3:6443"
	f.PutCluster(rec("c1", oldServer, "old"))
	f.PutCluster(rec("c1", older, "older"))
	m, n := mine(oldServer, older), 0
	m.Check = func() error {
		if n++; n == 2 {
			return errors.New("the name is used again")
		}
		return nil
	}
	err := clusterlogin.PushNew(ctx, c, rec("c1", newServer, "new"), m)
	if !errors.Is(err, clusterlogin.ErrCleanup) || !errors.Is(err, clusterlogin.ErrSave) {
		t.Errorf("err = %v, want ErrCleanup and ErrSave", err)
	}
	if got := len(f.Clusters()); got != 2 || n != 2 {
		t.Errorf("%d records after %d checks, want the new one and one old one after 2", got, n)
	}
}

func TestPushNewForeignRecordConflict(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "foreign"))
	err := clusterlogin.PushNew(ctx, c, rec("c1", newServer, "new"), mine())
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
	m := mine(oldServer)
	if err := clusterlogin.PushNew(ctx, c, rec("c1", newServer, "new"), m); err != nil || !reflect.DeepEqual(m.Servers, []string{newServer}) {
		t.Fatalf("mine %v err %v", m.Servers, err)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Server != newServer {
		t.Errorf("records = %+v", got)
	}
}

func TestPushTrimsServer(t *testing.T) {
	c, f := argo(t)
	stale, err := push(c, rec("c1", newServer+"/", "new"))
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

// Push is the last guard: it sends nothing for an adopted cluster.
func TestPushAdoptedSendsNothing(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "owner"))
	for _, server := range []string{oldServer, newServer} {
		_, err := clusterlogin.Push(ctx, c, store.Cluster{Name: "c1", Origin: store.OriginAdopted}, server, api.ClusterConfig{BearerToken: "new"}, mine(oldServer, newServer))
		var le *clusterlogin.Error
		if !errors.As(err, &le) || le.Status != 409 || le.Msg != "cluster c1 is adopted: its ArgoCD login belongs to the record's owner" {
			t.Errorf("%s: err = %v, want the 409 for an adopted cluster", server, err)
		}
	}
	if calls := f.ClusterCalls(); len(calls) != 0 {
		t.Errorf("calls = %v, want none", calls)
	}
}

// The leftover message tells the operator how to finish the cleanup.
func TestLeftoverMessageNamesRemedy(t *testing.T) {
	for _, msg := range []string{
		clusterlogin.LeftoverMessage([]string{oldServer}, nil),
		clusterlogin.LeftoverMessage(nil, clusterlogin.ErrCleanup),
	} {
		if !strings.Contains(msg, "PATCH argocd-endpoint (an empty argocd_endpoint is fine) to delete it (an endpoint change that needs an approval does it only after the approval)") {
			t.Errorf("message = %q, want the remedy", msg)
		}
	}
}

// A record with the same name at the same server is not proof of ownership:
// only Mine is. PushNew never replaces the login in such a record.
func TestPushNewSameServerForeignRecordConflict(t *testing.T) {
	for _, prev := range [][]string{nil, {newServer}} {
		c, f := argo(t)
		f.PutCluster(rec("c1", oldServer, "foreign"))
		m := mine(prev...)
		err := clusterlogin.PushNew(ctx, c, rec("c1", oldServer+"/", "new"), m)
		if !errors.Is(err, clusterlogin.ErrNameTaken) || !strings.Contains(err.Error(), "/v1/clusters/c1:adopt") {
			t.Fatalf("mine %q: err = %v, want ErrNameTaken that names :adopt", prev, err)
		}
		if n := count(f.ClusterCalls(), "GET "); n != len(f.ClusterCalls()) {
			t.Errorf("mine %q: calls = %v, want reads only", prev, f.ClusterCalls())
		}
		if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "foreign" {
			t.Errorf("mine %q: the record changed", prev)
		}
		if len(m.Servers) != 0 {
			t.Errorf("mine %q: mine = %v, want none: ArgoCD has no record of ours", prev, m.Servers)
		}
	}
}

func TestPushNewSameServerAsEarlierAttemptUpserts(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "earlier"))
	if err := clusterlogin.PushNew(ctx, c, rec("c1", oldServer, "new"), mine(oldServer)); err != nil {
		t.Fatal(err)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "new" {
		t.Errorf("records = %+v", got)
	}
}

// next.Server is saved before the create is sent: after a crash the record is
// still known as ours. A save that fails stops the push.
func TestPushNewSavesBeforeCreate(t *testing.T) {
	c, f := argo(t)
	var atSave []int
	m := mine()
	m.Save = func([]string) error { atSave = append(atSave, len(f.Clusters())); return nil }
	if err := clusterlogin.PushNew(ctx, c, rec("c1", newServer, "new"), m); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(atSave, []int{0}) {
		t.Errorf("records at each save = %v, want one save before the create", atSave)
	}

	c, f = argo(t)
	m = mine()
	m.Save = func([]string) error { return errors.New("database is down") }
	if err := clusterlogin.PushNew(ctx, c, rec("c1", newServer, "new"), m); !errors.Is(err, clusterlogin.ErrSave) || len(f.Clusters()) != 0 {
		t.Errorf("err = %v, %d records, want ErrSave and no create", err, len(f.Clusters()))
	}
}

// A server in mine proves nothing once ArgoCD refused a plain create there:
// someone else made the record between our list and our create.
func TestPushNewRefusedPlainCreateForgetsServer(t *testing.T) {
	c, f := argo(t)
	entered, release := f.HoldNextClusterCreate()
	defer release()
	m := mine(newServer)
	done := make(chan error, 1)
	go func() { done <- clusterlogin.PushNew(ctx, c, rec("c1", newServer, "new"), m) }()
	<-entered
	f.PutCluster(rec("c1", newServer, "foreign"))
	release()
	if err := <-done; err == nil {
		t.Fatal("want an error")
	}
	if len(m.Servers) != 0 {
		t.Errorf("mine = %v, want none", m.Servers)
	}
	if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "foreign" {
		t.Error("the foreign record changed")
	}
}

// What a failed create leaves in mine.
func TestPushNewFailedCreate(t *testing.T) {
	for name, tc := range map[string]struct {
		before []string
		fail   func(f *argocdfake.Server)
		want   []string
	}{
		"refused":                      {nil, func(f *argocdfake.Server) { f.RejectServer(newServer) }, nil},
		"nothing saved":                {nil, func(f *argocdfake.Server) { f.FailNext("POST /api/v1/clusters", 500) }, nil},
		"saved, answer lost":           {nil, func(f *argocdfake.Server) { f.LoseNextClusterCreateAnswer(408, "timeout") }, []string{newServer}},
		"unknown, the list fails too":  {nil, func(f *argocdfake.Server) { f.LoseNextClusterCreateAnswerAndList(502, "bad gateway") }, []string{newServer}},
		"known, refused, no record":    {[]string{newServer}, func(f *argocdfake.Server) { f.RejectServer(newServer) }, nil},
		"other record stays, refused":  {[]string{oldServer}, func(f *argocdfake.Server) { f.PutCluster(rec("c1", oldServer, "old")); f.RejectServer(newServer) }, []string{oldServer}},
		"known, refused, record there": {[]string{newServer}, func(f *argocdfake.Server) { f.PutCluster(rec("c1", newServer, "old")); f.RejectServer(newServer) }, []string{newServer}},
	} {
		t.Run(name, func(t *testing.T) {
			c, f := argo(t)
			tc.fail(f)
			m := mine(tc.before...)
			if err := clusterlogin.PushNew(ctx, c, rec("c1", newServer, "new"), m); err == nil {
				t.Fatal("want an error")
			}
			if len(m.Servers) != len(tc.want) || (len(tc.want) > 0 && !reflect.DeepEqual(m.Servers, tc.want)) {
				t.Errorf("mine = %v, want %v", m.Servers, tc.want)
			}
		})
	}
}

// A create whose answer was lost proves nothing. Push of a READY cluster looks
// whether ArgoCD saved the record, and then goes on as after a create.
func TestPushAnswerLost(t *testing.T) {
	for name, tc := range map[string]struct {
		lose             func(f *argocdfake.Server)
		works, listFails bool
	}{
		"saved":                       {func(f *argocdfake.Server) { f.LoseNextClusterCreateAnswer(502, "bad gateway") }, true, false},
		"saved, an answer of nobody":  {func(f *argocdfake.Server) { f.LoseNextClusterCreateAnswer(200, "{}") }, true, false},
		"saved, the list fails too":   {func(f *argocdfake.Server) { f.LoseNextClusterCreateAnswerAndList(502, "bad gateway") }, false, true},
		"not saved, the list fails":   {func(f *argocdfake.Server) { f.LoseNextClusterCreateAndList(502) }, false, true},
		"not saved, or not yet":       {func(f *argocdfake.Server) { f.FailNext("POST /api/v1/clusters", 504) }, false, false},
		"ArgoCD's own 500, not saved": {func(f *argocdfake.Server) { f.FailNextWith("POST /api/v1/clusters", 500, 13) }, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			c, f := argo(t)
			f.PutCluster(rec("c1", oldServer, "old"))
			tc.lose(f)
			m := mine(oldServer)
			left, err := pushMine(c, rec("c1", newServer, "new"), m)
			if tc.works {
				if err != nil || left.LastError("c1", err) != "" || !reflect.DeepEqual(m.Servers, []string{newServer}) {
					t.Errorf("left %+v, err %v, mine %v, want a push that worked", left, err, m.Servers)
				}
				if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Server != newServer {
					t.Errorf("%d records, want one at %s", len(got), newServer)
				}
				return
			}
			if err == nil || errors.Is(err, clusterlogin.ErrCleanup) || !strings.Contains(err.Error(), "50") {
				t.Errorf("err = %v, want the one of the create", err)
			}
			// A list that works and does not show the record: one that comes later
			// can be of somebody else, so the server is not ours any more.
			want := []string{oldServer}
			if tc.listFails {
				want = append(want, newServer)
			}
			if !reflect.DeepEqual(m.Servers, want) || count(f.ClusterCalls(), "DELETE ") != 0 {
				t.Errorf("mine = %v, want %v; calls %v", m.Servers, want, f.ClusterCalls())
			}
		})
	}
}

// A record that was there before the call shows nothing about the new login. A
// rotation that took it for a success would delete the token that ArgoCD uses.
func TestPushLostUpsertIsAnError(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.FailNext("POST /api/v1/clusters", 502)
	if _, err := pushMine(c, rec("c1", oldServer, "new"), mine(oldServer)); err == nil || errors.Is(err, clusterlogin.ErrCleanup) {
		t.Errorf("err = %v, want the one of the upsert", err)
	}
}

// ArgoCD itself says that it could not reach the server, and then it saves
// nothing. So the server does not stay taken.
func TestPushUnreachableServerIsForgotten(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.UnreachableServer(newServer)
	m := mine(oldServer)
	if _, err := pushMine(c, rec("c1", newServer, "new"), m); !errors.Is(err, argocd.ErrTargetUnreachable) || !reflect.DeepEqual(m.Servers, []string{oldServer}) {
		t.Errorf("err = %v, mine = %v, want only %s", err, m.Servers, oldServer)
	}
}

// Push replaces and deletes only records in mine.
func TestPushLeavesForeignRecords(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.PutCluster(rec("c1", oldServer2, "foreign"))
	m := mine(oldServer)
	left, err := pushMine(c, rec("c1", newServer, "new"), m)
	if err != nil || len(left.Stale) != 0 || !reflect.DeepEqual(left.Foreign, []string{oldServer2}) || !reflect.DeepEqual(m.Servers, []string{newServer}) {
		t.Errorf("left %+v, err %v, mine %v", left, err, m.Servers)
	}
	if got := f.Clusters(); len(got) != 2 || got[oldServer2].Config.BearerToken != "foreign" || got[newServer].Config.BearerToken != "new" {
		t.Errorf("%d records, want ours at the new server and the foreign one", len(got))
	}

	before := len(f.ClusterCalls())
	_, err = pushMine(c, rec("c1", oldServer2, "new"), m)
	if !errors.Is(err, clusterlogin.ErrNameTaken) || strings.Contains(err.Error(), ":adopt") {
		t.Errorf("at the foreign record: err = %v, want ErrNameTaken without :adopt", err)
	}
	if calls := f.ClusterCalls()[before:]; len(calls) != 1 || !reflect.DeepEqual(m.Servers, []string{newServer}) {
		t.Errorf("calls = %v, mine = %v", calls, m.Servers)
	}
}

// A save that fails after the create does not hide that the record is live.
func TestPushLastSaveFails(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	m := mine(oldServer)
	saves := 0
	m.Save = func([]string) error {
		if saves++; saves > 1 {
			return errors.New("database is down")
		}
		return nil
	}
	left, err := pushMine(c, rec("c1", newServer, "new"), m)
	if !errors.Is(err, clusterlogin.ErrCleanup) || !strings.HasPrefix(left.LastError("c1", err), "new record is live") {
		t.Errorf("err = %v, last_error %q", err, left.LastError("c1", err))
	}
	if !reflect.DeepEqual(m.Servers, []string{oldServer, newServer}) || len(f.ClustersNamed("c1")) != 1 {
		t.Errorf("mine = %v, %d records", m.Servers, len(f.ClustersNamed("c1")))
	}
}

// A token that lost its cluster permissions gets an empty list, and 403 for a
// create. That says nothing about the records that were ours before.
func TestPushWithoutPermissionsKeepsMine(t *testing.T) {
	for name, tc := range map[string]struct {
		code, grpc int
	}{"403": {403, 7}, "401": {401, 16}, "400": {400, 3}, "500": {500, 13}} {
		for _, server := range []string{oldServer, newServer} {
			t.Run(name+" at "+server, func(t *testing.T) {
				c, f := argo(t)
				f.PutCluster(rec("c1", oldServer, "old"))
				m := mine(oldServer)
				var saved [][]string
				m.Save = func(s []string) error { saved = append(saved, s); return nil }
				f.HideClusters(true)
				f.FailNextWith("POST /api/v1/clusters", tc.code, tc.grpc)
				if _, err := pushMine(c, rec("c1", server, "new"), m); err == nil || errors.Is(err, clusterlogin.ErrCleanup) {
					t.Fatalf("err = %v, want the one of the create", err)
				}
				if !reflect.DeepEqual(m.Servers, []string{oldServer}) {
					t.Errorf("mine = %v, want only %s", m.Servers, oldServer)
				}
				for _, s := range saved {
					if !slices.Contains(s, oldServer) {
						t.Errorf("saved %v: our server was lost for a while", s)
					}
				}
				f.HideClusters(false)
				if _, err := pushMine(c, rec("c1", server, "new"), m); err != nil {
					t.Fatalf("with the permissions back: %v", err)
				}
				if got := f.ClustersNamed("c1"); len(got) != 1 || got[0].Server != server || got[0].Config.BearerToken != "new" {
					t.Errorf("%d records", len(got))
				}
			})
		}
	}
}

// The same for the retry of an onboarding.
func TestPushNewWithoutPermissionsKeepsMine(t *testing.T) {
	for name, tc := range map[string]struct {
		code, grpc int
	}{"403": {403, 7}, "401": {401, 16}, "500": {500, 13}} {
		t.Run(name, func(t *testing.T) {
			c, f := argo(t)
			f.PutCluster(rec("c1", oldServer, "old"))
			f.HideClusters(true)
			f.FailNextWith("POST /api/v1/clusters", tc.code, tc.grpc)
			m := mine(oldServer)
			if err := clusterlogin.PushNew(ctx, c, rec("c1", oldServer, "new"), m); err == nil {
				t.Fatal("want an error")
			}
			if !reflect.DeepEqual(m.Servers, []string{oldServer}) {
				t.Fatalf("mine = %v, want it kept", m.Servers)
			}
			// A first try made nothing, so an adopt stays possible.
			f.FailNextWith("POST /api/v1/clusters", tc.code, tc.grpc)
			first := mine()
			if err := clusterlogin.PushNew(ctx, c, rec("c1", newServer, "new"), first); err == nil || len(first.Servers) != 0 {
				t.Errorf("first try: err %v, mine %v, want an error and none", err, first.Servers)
			}
			f.HideClusters(false)
			if err := clusterlogin.PushNew(ctx, c, rec("c1", oldServer, "new"), m); err != nil {
				t.Errorf("with the permissions back: %v", err)
			}
		})
	}
}

// A list without the record that was just saved shows nothing about the old
// ones either: nothing is deleted and mine keeps them all.
func TestPushListWithoutTheNewRecord(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	f.HideClusters(true)
	m := mine(oldServer)
	left, err := pushMine(c, rec("c1", newServer, "new"), m)
	if !errors.Is(err, clusterlogin.ErrCleanup) || !strings.HasPrefix(left.LastError("c1", err), "new record is live") {
		t.Errorf("err = %v, want ErrCleanup", err)
	}
	if !reflect.DeepEqual(m.Servers, []string{oldServer, newServer}) || count(f.ClusterCalls(), "DELETE ") != 0 {
		t.Errorf("mine = %v, calls %v", m.Servers, f.ClusterCalls())
	}
	f.HideClusters(false)
	if _, err := pushMine(c, rec("c1", newServer, "new"), m); err != nil || !reflect.DeepEqual(m.Servers, []string{newServer}) || len(f.Clusters()) != 1 {
		t.Errorf("again: err %v, mine %v, %d records", err, m.Servers, len(f.Clusters()))
	}
}

// At the cluster's own server the record is most likely ours, so the error
// must not tell the user to delete it.
func TestPushUnprovenAtOwnServer(t *testing.T) {
	c, f := argo(t)
	f.PutCluster(rec("c1", oldServer, "old"))
	cl := store.Cluster{Name: "c1", Origin: store.OriginOnboarded, Endpoint: adapter.Endpoint{Server: oldServer + "/"}}
	_, err := clusterlogin.Push(ctx, c, cl, oldServer, api.ClusterConfig{BearerToken: "new"}, mine())
	if !errors.Is(err, clusterlogin.ErrNameTaken) || !strings.Contains(err.Error(), "cannot prove") || !strings.Contains(err.Error(), "docs/upgrading.md") || strings.Contains(err.Error(), "delete it") {
		t.Errorf("err = %v, want one that names the repair and no delete", err)
	}
}

func TestForeignIsSorted(t *testing.T) {
	recs := []api.Cluster{rec("c1", "https://c", ""), rec("c1", "https://a", ""), rec("c2", "https://0", ""), rec("c1", "https://b", "")}
	if got := clusterlogin.Foreign(recs, "c1", []string{"https://b"}); !reflect.DeepEqual(got, []string{"https://a", "https://c"}) {
		t.Errorf("foreign = %v", got)
	}
}

// The reconciler holds the cluster row for up to argocd.TargetTimeout.
func TestRowTimeoutIsLongerThanACreate(t *testing.T) {
	if clusterlogin.RowTimeout < argocd.TargetTimeout+10*time.Second {
		t.Errorf("a write of the row waits %s, and a create can hold it for %s", clusterlogin.RowTimeout, argocd.TargetTimeout)
	}
}
