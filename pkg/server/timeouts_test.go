package server_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// waitOr waits d, or less when ctx ends: then it returns an error.
func waitOr(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

type slowStrategy struct{ d time.Duration }

func (slowStrategy) Name() string         { return "slow" }
func (slowStrategy) NeedsBootstrap() bool { return false }
func (s slowStrategy) Login(ctx context.Context, _ adapter.LoginInput) (api.ClusterConfig, error) {
	return api.ClusterConfig{BearerToken: "t"}, waitOr(ctx, s.d)
}

// slowInventory is asked with the context of the request, which ends when the
// server takes the client for gone.
type slowInventory struct{ d time.Duration }

func (slowInventory) Name() string { return "slow" }
func (s slowInventory) Get(ctx context.Context, name string) (adapter.InventoryCluster, error) {
	return adapter.InventoryCluster{Name: name, Env: "prod", Endpoint: adapter.Endpoint{Server: "https://10.0.0.10:6443"}}, waitOr(ctx, s.d)
}
func (slowInventory) List(context.Context) ([]adapter.InventoryCluster, error) {
	return []adapter.InventoryCluster{}, nil
}

func TestDefaultTimeouts(t *testing.T) {
	s := server.DefaultHTTPServer()
	if s.ReadHeaderTimeout != 10*time.Second || s.ReadTimeout != 30*time.Second || s.IdleTimeout != 2*time.Minute {
		t.Errorf("header %s, read %s, idle %s", s.ReadHeaderTimeout, s.ReadTimeout, s.IdleTimeout)
	}
	// Onboard can take 2 minutes before it answers.
	if s.WriteTimeout != 0 {
		t.Errorf("write %s, want no limit", s.WriteTimeout)
	}
}

// A client that stops in the middle of a request, or keeps a connection that it
// does not use, loses it. Neither needs a login.
func TestSlowConnectionsAreClosed(t *testing.T) {
	const read, idle = 300 * time.Millisecond, 500 * time.Millisecond
	r := start(t, server.WithTimeouts(time.Minute, read, idle))
	for name, base := range map[string]string{"api": r.url, "ops": r.ops} {
		for _, c := range []struct {
			name, request string
			limit         time.Duration
			answer        bool // the request is complete, so it gets an answer first
		}{
			{"unfinished body", "POST /v1/operations/x:approval-callback HTTP/1.1\r\nHost: h\r\nContent-Length: 1000\r\n\r\n{}", read, false},
			{"idle", "GET /healthz HTTP/1.1\r\nHost: h\r\n\r\n", idle, true},
		} {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				begin := time.Now()
				if _, err := io.WriteString(conn, c.request); err != nil {
					t.Fatal(err)
				}
				_ = conn.SetReadDeadline(begin.Add(5 * time.Second))
				br := bufio.NewReader(conn)
				if c.answer {
					resp, err := http.ReadResponse(br, nil)
					if err != nil {
						t.Fatal(err)
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					if resp.Close {
						t.Fatal("the server closed the connection by itself")
					}
				}
				if _, err := io.Copy(io.Discard, br); err != nil {
					t.Fatalf("the connection is still open after %s: %v", time.Since(begin), err)
				}
				if c.answer && time.Since(begin) < c.limit {
					t.Errorf("closed after %s, want %s", time.Since(begin), c.limit)
				}
			})
		}
	}
}

// ReadTimeout is only for the request. An onboarding that takes many times
// longer, before and after its first write, still ends READY and answers.
func TestReadTimeoutDoesNotCutOnboard(t *testing.T) {
	argo := argocdfake.New("argo-token")
	defer argo.Close()
	const read = 200 * time.Millisecond
	r := startWith(t, "inventories:\n- {name: slow, type: slow}\n", server.WithTimeouts(read, read, read),
		server.WithAuthStrategy(slowStrategy{5 * read}), server.WithClusterInventory(slowInventory{5 * read}))
	for _, step := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": argo.URL()}, 201},
		{"PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": "argo-token"}, 204},
		{"POST", "/v1/clusters", map[string]any{"name": "c1", "argocd_instance": "a1", "inventory": "slow", "auth": map[string]any{"strategy": "slow"}}, 201},
	} {
		begin := time.Now()
		resp := r.call(t, step.method, step.path, step.body)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != step.want {
			t.Fatalf("%s %s = %d %s", step.method, step.path, resp.StatusCode, b)
		}
		if step.path == "/v1/clusters" && (time.Since(begin) < 10*read || !strings.Contains(string(b), `"READY"`)) {
			t.Errorf("onboard took %s: %s", time.Since(begin), b)
		}
	}
}
