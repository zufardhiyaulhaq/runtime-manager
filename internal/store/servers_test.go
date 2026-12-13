package store_test

import (
	"context"
	"errors"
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
	if err := s.SetRecordServers(t.Context(), "c1", []string{srv}); err != nil {
		t.Fatal(err)
	}
	if got := usedByCluster(t, checkServer(s, "c2", "a2", srv)); got != "c1" {
		t.Errorf("with a record: used by %q, want c1", got)
	}
}
