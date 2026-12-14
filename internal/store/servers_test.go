package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

const srv = "https://10.0.0.10:6443"

func putCluster(tx *store.Tx, name, instance, server, state string) error {
	_, err := tx.UpsertCluster(store.Cluster{Name: name, ArgoCDInstance: instance, AuthStrategy: "serviceaccount-token",
		Endpoint: adapter.Endpoint{Server: server}, State: state})
	return err
}

func serverStore(t *testing.T) *store.Store {
	t.Helper()
	s := storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://a1.example.com'), ('a2', 'https://a2.example.com')`)
	return s
}

func checkServer(s *store.Store, name, instance, server string) error {
	return s.InTx(context.Background(), func(tx *store.Tx) error { return tx.CheckServer(name, instance, server) })
}

// usedByCluster returns who has the server, "" for nobody.
func usedByCluster(t *testing.T, err error) string {
	t.Helper()
	var used *store.ServerUsedError
	if err != nil && !errors.As(err, &used) {
		t.Fatal(err)
	}
	if used == nil {
		return ""
	}
	return used.Cluster
}

// Both shapes of the params of an endpoint change name the server it goes to.
// An Operation that waits or ended takes nothing.
func TestCheckServerSeesRunningMoves(t *testing.T) {
	for name, tc := range map[string]struct {
		state, params, want string
	}{
		"not gated":     {store.OpRunning, `{"from": {"server": "https://10.0.0.1:6443"}, "to": {"server": "` + srv + `"}}`, "c1"},
		"gated":         {store.OpRunning, `{"request": {"from": {}, "to": {"server": "` + srv + `/"}}, "rv": 1}`, "c1"},
		"waiting":       {store.OpWaitingApproval, `{"request": {"to": {"server": "` + srv + `"}}, "rv": 1}`, ""},
		"ended":         {store.OpFailed, `{"to": {"server": "` + srv + `"}}`, ""},
		"other server":  {store.OpRunning, `{"to": {"server": "https://10.0.0.2:6443"}}`, ""},
		"no server set": {store.OpRunning, `{}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := serverStore(t)
			err := s.InTx(t.Context(), func(tx *store.Tx) error {
				if err := putCluster(tx, "c1", "a1", "https://10.0.0.1:6443", store.ClusterReady); err != nil {
					return err
				}
				_, err := tx.CreateOperation(store.Operation{Kind: "update-endpoint", Cluster: "c1", State: tc.state, Params: []byte(tc.params)})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := usedByCluster(t, checkServer(s, "c2", "a2", srv)); got != tc.want {
				t.Errorf("used by %q, want %q", got, tc.want)
			}
			if got := usedByCluster(t, checkServer(s, "c1", "a1", srv)); got != "" {
				t.Errorf("the cluster's own move blocks it: %q", got)
			}
			uses, err := s.ServerUses(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := usedByCluster(t, store.ServerUsed(uses, "c2", "a2", srv)); got != tc.want {
				t.Errorf("ServerUsed: %q, want the answer of CheckServer, %q", got, tc.want)
			}
		})
	}
}

// Of 2 transactions that take one server, the second waits and then sees the
// row of the first. Another server does not wait.
func TestCheckServerWaitsForTheOtherCall(t *testing.T) {
	s := serverStore(t)
	second := make(chan error, 1)
	err := s.InTx(t.Context(), func(tx *store.Tx) error {
		if err := tx.CheckServer("c1", "a1", srv); err != nil {
			return err
		}
		if err := checkServer(s, "c3", "a1", "https://10.0.0.3:6443"); err != nil {
			t.Errorf("another server: %v", err)
		}
		go func() { second <- checkServer(s, "c2", "a2", srv) }()
		select {
		case err := <-second:
			t.Errorf("the second check did not wait: %v", err)
			second <- err
		case <-time.After(300 * time.Millisecond):
		}
		return putCluster(tx, "c1", "a1", srv, store.ClusterReady)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := usedByCluster(t, <-second); got != "c1" {
		t.Errorf("used by %q, want c1", got)
	}
}

// An onboarding that made no record has its server only while it runs.
func TestCheckServerAndUnfinishedOnboarding(t *testing.T) {
	s := serverStore(t)
	unlock, err := s.LockCluster(t.Context(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InTx(t.Context(), func(tx *store.Tx) error { return putCluster(tx, "c1", "a1", srv, store.ClusterOnboarding) }); err != nil {
		t.Fatal(err)
	}
	if got := usedByCluster(t, checkServer(s, "c2", "a2", srv)); got != "c1" {
		t.Errorf("while it runs: used by %q, want c1", got)
	}
	unlock()
	if got := usedByCluster(t, checkServer(s, "c2", "a2", srv)); got != "" {
		t.Errorf("after it failed: used by %q, want nobody", got)
	}
	if err := s.SetRecordServers(t.Context(), cluster(t, s, "c1"), []string{srv}); err != nil {
		t.Fatal(err)
	}
	if got := usedByCluster(t, checkServer(s, "c2", "a2", srv)); got != "c1" {
		t.Errorf("with a record: used by %q, want c1", got)
	}
}

// An onboarding that was sent again with another server still has a record at
// the first one. record_servers counts in every state but OFFBOARDED.
func TestCheckServerSeesRecordServers(t *testing.T) {
	for state, want := range map[string]string{store.ClusterOnboarding: "c1", store.ClusterReady: "c1", store.ClusterOffboarding: "c1", store.ClusterOffboarded: ""} {
		s := serverStore(t)
		if err := s.InTx(t.Context(), func(tx *store.Tx) error { return putCluster(tx, "c1", "a1", "https://10.0.0.2:6443", state) }); err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, s, `UPDATE clusters SET record_servers = $1`, []string{srv, "https://10.0.0.2:6443"})
		if got := usedByCluster(t, checkServer(s, "c2", "a2", srv)); got != want {
			t.Errorf("%s: used by %q, want %q", state, got, want)
		}
		if got := usedByCluster(t, checkServer(s, "c1", "a1", srv)); got != "" {
			t.Errorf("%s: its own record blocks it: %q", state, got)
		}
	}
}

// The text says why a cluster has a server that is not its current one, and what
// ends that.
func TestServerUsedText(t *testing.T) {
	const used, other = "server " + srv + " is already used by cluster c1 of ArgoCD instance a1", "https://10.0.0.2:6443"
	for name, tc := range map[string]struct{ state, server, want string }{
		"current":                {store.ClusterReady, srv, used},
		"current, not finished":  {store.ClusterOnboarding, srv, used + "; c1 is still ONBOARDING: if you do not need it, remove it with DELETE /v1/clusters/c1"},
		"reserved":               {store.ClusterReady, other, used + "; it is not the current server of c1, but c1 can have an ArgoCD record there: to free it, send PATCH /v1/clusters/c1/argocd-endpoint with an empty argocd_endpoint"},
		"list of an older build": {"older", other, used + "; it is not the current server of c1, but the list of servers of c1 (record_servers) has it and not the current one: docs/upgrading.md has the repair (record_servers)"},
		"unfinished onboarding":  {store.ClusterOnboarding, other, used + "; its onboarding did not finish, and it can have an ArgoCD record there: send the onboard call of c1 again, or remove the cluster with DELETE /v1/clusters/c1; the server is free when one of them is done"},
		"offboarding":            {store.ClusterOffboarding, other, used + "; c1 is being offboarded: the server is free when that ends; if its last offboard failed, send DELETE /v1/clusters/c1 again"},
		"a move that runs there": {"move", other, used + "; an endpoint change of c1 to this server runs now"},
	} {
		s := serverStore(t)
		err := s.InTx(t.Context(), func(tx *store.Tx) error {
			state := tc.state
			if state == "older" {
				state = store.ClusterReady
			}
			if state == "move" {
				state = store.ClusterReady
				if _, err := tx.CreateOperation(store.Operation{Kind: "update-endpoint", Cluster: "c1", Params: []byte(`{"to": {"server": "` + srv + `"}}`)}); err != nil {
					return err
				}
			}
			return putCluster(tx, "c1", "a1", tc.server, state)
		})
		if err != nil {
			t.Fatal(err)
		}
		records := []string{srv, tc.server}
		if tc.state == "older" {
			records = []string{srv}
		}
		storetest.Exec(t, s, `UPDATE clusters SET record_servers = $1`, records)
		if err := checkServer(s, "c2", "a2", srv); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// An onboarding can finish after CheckServer read its row and before it tries
// the cluster lock. The free lock then does not mean that it failed.
func TestCheckServerOnboardingFinishedMeanwhile(t *testing.T) {
	for name, finish := range map[string]string{
		"ready":    `UPDATE clusters SET state = 'READY'`,
		"a record": `UPDATE clusters SET record_servers = ARRAY['` + srv + `']`,
		"failed":   `UPDATE clusters SET last_error = 'x'`,
	} {
		s := serverStore(t)
		if err := s.InTx(t.Context(), func(tx *store.Tx) error { return putCluster(tx, "c1", "a1", srv, store.ClusterOnboarding) }); err != nil {
			t.Fatal(err)
		}
		uses, err := s.ServerUses(t.Context())
		if err != nil || len(uses) != 1 || !uses[0].NoRecord {
			t.Fatalf("uses = %+v, %v", uses, err)
		}
		storetest.Exec(t, s, finish)
		want := "c1"
		if name == "failed" {
			want = ""
		}
		err = s.InTx(t.Context(), func(tx *store.Tx) error { return tx.CheckRunningOnboards(uses, "c2", "a2", srv) })
		if got := usedByCluster(t, err); got != want {
			t.Errorf("%s: used by %q, want %q", name, got, want)
		}
	}
}

func TestSharedServer(t *testing.T) {
	s := serverStore(t)
	const in = store.InClusterServer
	err := s.InTx(t.Context(), func(tx *store.Tx) error {
		for _, c := range [][4]string{
			{"c1", "a1", srv, store.ClusterReady}, {"gone", "a2", srv + "/", store.ClusterOffboarded},
			{"self1", "a1", in, store.ClusterReady}, {"self2", "a2", in, store.ClusterReady},
		} {
			if err := putCluster(tx, c[0], c[1], c[2], c[3]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(name, shared string) {
		t.Helper()
		c, err := s.GetCluster(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.SharedServer(t.Context(), c); got != shared {
			t.Errorf("SharedServer(%s) = %q, want %q", name, got, shared)
		}
	}
	check("c1", "")
	check("self1", "")
	storetest.Exec(t, s, `UPDATE clusters SET state = 'OFFBOARDING' WHERE name = 'gone'`)
	check("c1", "cluster gone of ArgoCD instance a2 used the same API server then")
	// The servers of its records count too.
	storetest.Exec(t, s, `UPDATE clusters SET argocd_endpoint = '{"server": "https://10.0.0.3:6443"}', record_servers = $1 WHERE name = 'c1'`, []string{srv})
	check("c1", "cluster gone of ArgoCD instance a2 used the same API server then")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := s.SharedServer(ctx, store.Cluster{Name: "c1"}); !strings.Contains(got, "could not read") {
		t.Errorf("a read that fails = %q, want it to count as shared", got)
	}
}
