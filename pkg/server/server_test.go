package server_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/registry"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// adminToken is the admin token of every test server.
const adminToken = "admin-token-0123456789abcdef0123456789"

type testStrategy struct{ name string }

func (s testStrategy) Name() string         { return s.name }
func (s testStrategy) NeedsBootstrap() bool { return false }
func (s testStrategy) Login(context.Context, adapter.LoginInput) (api.ClusterConfig, error) {
	return api.ClusterConfig{BearerToken: "from-test-strategy"}, nil
}

type running struct {
	url    string
	ops    string
	cancel context.CancelFunc
	done   chan error
	schema *store.Store
}

// start runs server.Run against a fresh schema and returns its addresses.
func start(t *testing.T, opts ...server.Option) *running {
	t.Helper()
	return startWith(t, "", opts...)
}

// startWith is start with extra top-level YAML added to the config file.
func startWith(t *testing.T, extra string, opts ...server.Option) *running {
	t.Helper()
	schemaStore := dbEnv(t)
	apiL, _ := net.Listen("tcp", "127.0.0.1:0")
	return startConfig(t, apiL, schemaStore, "reconcile:\n  interval: 200ms\n"+extra, opts...)
}

// dbEnv makes a fresh schema, and sets the env vars that every config needs.
func dbEnv(t *testing.T) *store.Store {
	t.Helper()
	schemaStore := storetest.Open(t)
	var schema string
	_ = schemaStore.Pool().QueryRow(context.Background(), `SELECT current_schema()`).Scan(&schema)
	url := storetest.URL(t)
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	t.Setenv("DATABASE_URL", url+sep+"search_path="+schema)
	t.Setenv("RUNTIME_MANAGER_DB_KEY", base64.StdEncoding.EncodeToString(key))
	t.Setenv("RM_ADMIN_TOKEN", adminToken)
	return schemaStore
}

// startConfig runs server.Run with the config body on apiL. The database
// env vars must be set already (see startWith).
func startConfig(t *testing.T, apiL net.Listener, schemaStore *store.Store, body string, opts ...server.Option) *running {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(cfg, []byte(body), 0o600)
	opsL, _ := net.Listen("tcp", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{url: "http://" + apiL.Addr().String(), ops: "http://" + opsL.Addr().String(), cancel: cancel, done: make(chan error, 1), schema: schemaStore}
	opts = append(opts, server.WithListeners(apiL, opsL), server.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	go func() { r.done <- server.Run(ctx, cfg, opts...) }()
	t.Cleanup(func() { cancel(); <-r.done })
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get(r.ops + "/readyz"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return r
			}
		}
		select {
		case err := <-r.done:
			t.Fatalf("Run returned early: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatal("server not ready")
	return nil
}

func (r *running) call(t *testing.T, method, path string, body any) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, r.url+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestRunWithCustomStrategy(t *testing.T) {
	argo := argocdfake.New("argo-token")
	defer argo.Close()
	r := start(t, server.WithAuthStrategy(testStrategy{"test-strategy"}))
	for _, step := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": argo.URL()}, 201},
		{"PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": "argo-token"}, 204},
		{"POST", "/v1/clusters", map[string]any{"name": "c1", "argocd_instance": "a1", "argocd_endpoint": map[string]any{"server": "https://10.0.0.10:6443"}, "auth": map[string]any{"strategy": "test-strategy"}}, 201},
	} {
		resp := r.call(t, step.method, step.path, step.body)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != step.want {
			t.Fatalf("%s %s = %d %s", step.method, step.path, resp.StatusCode, b)
		}
	}
	if recs := argo.ClustersNamed("c1"); len(recs) != 1 || recs[0].Config.BearerToken != "from-test-strategy" {
		t.Errorf("records = %+v", recs)
	}
}

// The command prints the error of Run, so it and the log must not hold a part of
// the database password: not for a URL that is wrong, and not for a database that
// does not answer (127.0.0.1:1).
func TestDatabasePasswordIsNotShown(t *testing.T) {
	t.Setenv("RUNTIME_MANAGER_DB_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("RM_ADMIN_TOKEN", adminToken)
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ url, want string }{
		"not escaped":         {"postgres://rm:canary/x@127.0.0.1:1/rm?sslmode=disable", "percent-encoded"},
		"not escaped, parses": {"postgres://rm:12/canary@127.0.0.1:1/rm?sslmode=disable", "percent-encoded"},
		"no answer":           {"postgres://rm:canary%2Fx@127.0.0.1:1/rm?sslmode=disable", "failed to connect"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DATABASE_URL", tc.url)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var logs bytes.Buffer // Run ends before it starts anything else
			err := server.Run(ctx, cfg, server.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Run = %v, want %q in it", err, tc.want)
			}
			if out := err.Error() + logs.String(); strings.Contains(out, "canary") {
				t.Errorf("a part of the password is shown: %s", out)
			}
		})
	}
}

func TestDuplicateAdapterName(t *testing.T) {
	err := server.Run(context.Background(), "/nonexistent", server.WithAuthStrategy(testStrategy{"dup"}), server.WithAuthStrategy(testStrategy{"dup"}))
	if err == nil || !strings.Contains(err.Error(), "dup") {
		t.Fatalf("err = %v", err)
	}
}

func TestGracefulShutdown(t *testing.T) {
	r := start(t)
	time.Sleep(300 * time.Millisecond) // let the reconciler take the lock
	r.cancel()
	select {
	case err := <-r.done:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
		r.done <- nil // for the cleanup
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return within 30s")
	}
	m := reconcile.New(reconcile.Deps{Store: r.schema, Registry: registry.NewBuiltin(r.schema, nil), Config: config.Reconcile{Interval: time.Second}, LeaderRetry: 100 * time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = m.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for !m.IsLeader() {
		if time.Now().After(deadline) {
			t.Fatal("lock was not released")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRunHasBuiltinStrategies(t *testing.T) {
	argo := argocdfake.New("argo-token")
	defer argo.Close()
	r := start(t)
	for _, step := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": argo.URL()}, 201},
		{"PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": "argo-token"}, 204},
	} {
		resp := r.call(t, step.method, step.path, step.body)
		resp.Body.Close()
		if resp.StatusCode != step.want {
			t.Fatalf("%s %s = %d, want %d", step.method, step.path, resp.StatusCode, step.want)
		}
	}
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "argocd"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(k)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})

	for _, c := range []struct {
		strategy string
		auth     map[string]any
		wantCode int // 0: any status except 500 and "is not available"
	}{
		{"provided-token", map[string]any{"material": map[string]any{"token": "t-1"}}, 201},
		{"exec", map[string]any{"config": map[string]any{"exec_provider_config": map[string]any{"command": "login-helper"}}}, 201},
		{"client-cert", map[string]any{"material": map[string]any{
			"cert_data": base64.StdEncoding.EncodeToString(certPEM), "key_data": base64.StdEncoding.EncodeToString(keyPEM)}}, 201},
		// No cluster to bootstrap against, so it cannot succeed here.
		{"serviceaccount-token", map[string]any{}, 0},
	} {
		auth := map[string]any{"strategy": c.strategy}
		for k, v := range c.auth {
			auth[k] = v
		}
		resp := r.call(t, "POST", "/v1/clusters", map[string]any{"name": "c-" + c.strategy, "argocd_instance": "a1",
			"argocd_endpoint": map[string]any{"server": "https://10.0.0." + strconv.Itoa(len(c.strategy)) + ":6443"}, "auth": auth})
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(b), "is not available") || resp.StatusCode == 500 {
			t.Errorf("strategy %q: %d %s", c.strategy, resp.StatusCode, b)
			continue
		}
		if c.wantCode != 0 {
			if resp.StatusCode != c.wantCode || !strings.Contains(string(b), "READY") {
				t.Errorf("strategy %q: %d %s, want %d and READY", c.strategy, resp.StatusCode, b, c.wantCode)
			}
		}
	}
}
