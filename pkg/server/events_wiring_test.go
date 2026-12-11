package server_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// hookReceiver keeps the events whose signature is right.
type hookReceiver struct {
	mu     sync.Mutex
	events []adapter.Event
	bad    int
}

func (h *hookReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m := hmac.New(sha256.New, []byte("hook-secret"))
	m.Write([]byte(r.Header.Get("X-Event-Timestamp") + "."))
	m.Write(body)
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Header.Get("X-Event-Signature") != "sha256="+hex.EncodeToString(m.Sum(nil)) {
		h.bad++
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var e adapter.Event
	_ = json.Unmarshal(body, &e)
	h.events = append(h.events, e)
}

func (h *hookReceiver) has(typ, key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range h.events {
		if e.Type == typ && e.Subject.Key == key {
			return true
		}
	}
	return false
}

// memSink is a private sink added with WithEventSink.
type memSink struct {
	mu   sync.Mutex
	got  []string
	name string
}

func (s *memSink) Name() string { return s.name }
func (s *memSink) Send(_ context.Context, e adapter.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, e.Type)
	return nil
}

func (s *memSink) types() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.got...)
}

func TestServerSendsEvents(t *testing.T) {
	argo := argocdfake.New("argo-token")
	defer argo.Close()
	hook := &hookReceiver{}
	hookSrv := httptest.NewServer(hook)
	defer hookSrv.Close()
	t.Setenv("TEST_HOOK_SECRET", "hook-secret")
	private := &memSink{name: "private-bus"}
	r := startWith(t, "events:\n  interval: 100ms\n  sinks:\n"+
		"  - {name: hook, type: webhook, url: "+hookSrv.URL+", secret_env: TEST_HOOK_SECRET}\n"+
		"  - {name: bus, type: private-bus, types: [cluster.]}\n",
		server.WithAuthStrategy(testStrategy{"test-strategy"}), server.WithEventSink(private))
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
	deadline := time.Now().Add(10 * time.Second)
	for !hook.has("cluster.onboarded", "c1") {
		if time.Now().After(deadline) {
			t.Fatal("the webhook got no cluster.onboarded event for c1")
		}
		time.Sleep(50 * time.Millisecond)
	}
	hook.mu.Lock()
	bad := hook.bad
	hook.mu.Unlock()
	if bad != 0 {
		t.Errorf("%d calls had a wrong signature", bad)
	}
	for _, typ := range private.types() {
		if !strings.HasPrefix(typ, "cluster.") {
			t.Errorf("the private sink got %q, but its types are [cluster.]", typ)
		}
	}
	if len(private.types()) == 0 {
		t.Error("the private sink got nothing")
	}
	// The pending gauge is on the ops endpoint.
	resp, err := http.Get(r.ops + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `runtime_manager_event_deliveries_pending{sink="hook"}`) {
		t.Error("metrics have no pending gauge for sink hook")
	}
}
