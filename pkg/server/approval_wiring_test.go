package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// approvalSvc is a fake outside approval service for the built-in http gate.
type approvalSvc struct {
	mu        sync.Mutex
	callbacks []string
	state     string
}

func (a *approvalSvc) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.Method == http.MethodPost {
		var in struct {
			CallbackURL string `json:"callback_url"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		a.callbacks = append(a.callbacks, in.CallbackURL)
		_ = json.NewEncoder(w).Encode(map[string]string{"ref": "r" + string(rune('0'+len(a.callbacks)))})
		return
	}
	st := a.state
	if st == "" {
		st = "pending"
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"state": st, "message": "from the board"})
}

func (a *approvalSvc) seen() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.callbacks...)
}

func (a *approvalSvc) set(state string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state = state
}

func (r *running) do(t *testing.T, token, method, path string, hdr ...string) (int, map[string]any, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, r.url+path, strings.NewReader("{}"))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return resp.StatusCode, m, resp.Header
}

func TestServerWiresApproval(t *testing.T) {
	argo := argocdfake.New("argo-token")
	defer argo.Close()
	board := &approvalSvc{}
	gateSrv := httptest.NewServer(board)
	defer gateSrv.Close()
	t.Setenv("TEST_GATE_SECRET", "gate-secret")
	r := startWith(t, "approval:\n  poll_interval: 100ms\n  callback_base_url: https://rm.example.com/\n"+
		"  gates:\n  - {name: board, type: http, url: "+gateSrv.URL+", secret_env: TEST_GATE_SECRET}\n"+
		"  rules:\n  - {kinds: [offboard], gate: board}\n",
		server.WithAuthStrategy(testStrategy{"test-strategy"}))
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
	offboard := func() string {
		t.Helper()
		_, _, h := r.do(t, adminToken, "GET", "/v1/clusters/c1")
		code, op, _ := r.do(t, adminToken, "DELETE", "/v1/clusters/c1", "If-Match", h.Get("ETag"))
		if code != 202 || op["state"] != "WAITING_APPROVAL" {
			t.Fatalf("gated offboard = %d %v", code, op)
		}
		return op["id"].(string)
	}

	// The policy, the gate and callback_base_url are wired.
	id := offboard()
	if cbs := board.seen(); len(cbs) != 1 || cbs[0] != "https://rm.example.com/v1/operations/"+id+":approval-callback" {
		t.Fatalf("gate requests = %v", cbs)
	}
	// The callback route needs no login: an unsigned callback is 401 from the
	// approval service, not the login check.
	code, body, h := r.do(t, "", "POST", "/v1/operations/"+id+":approval-callback")
	if code != 401 || body["detail"] != "invalid callback signature" || h.Get("WWW-Authenticate") != "" {
		t.Errorf("unsigned callback = %d %v %v", code, body, h)
	}
	// Cancel uses the authorizer.
	if code, op, _ := r.do(t, adminToken, "POST", "/v1/operations/"+id+":cancel"); code != 200 || op["state"] != "CANCELLED" {
		t.Fatalf("cancel = %d %v", code, op)
	}

	// The reconciler leader polls the gate.
	id = offboard()
	board.set("rejected")
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, op, _ := r.do(t, adminToken, "GET", "/v1/operations/"+id)
		if op["state"] == "FAILED" {
			if msg, _ := op["message"].(string); !strings.Contains(msg, "rejected by board") {
				t.Errorf("message = %q", msg)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("operation not ended by the poller: %v", op)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestServerUnknownGateInRule(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused.invalid/db")
	t.Setenv("RUNTIME_MANAGER_DB_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("RM_ADMIN_TOKEN", adminToken)
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(cfg, []byte("approval:\n  rules:\n  - {kinds: [offboard], gate: no-such-gate}\n"), 0o600)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := server.Run(ctx, cfg)
	if err == nil || !strings.Contains(err.Error(), "no-such-gate") {
		t.Fatalf("Run = %v, want an error naming the gate", err)
	}
}
