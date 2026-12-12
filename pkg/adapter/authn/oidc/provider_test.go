package oidc

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/fakeidp"
)

var discard = slog.New(slog.DiscardHandler)

// readyLog records the OnReady calls.
type readyLog struct {
	mu    sync.Mutex
	calls []bool
}

func (l *readyLog) add(v bool) { l.mu.Lock(); l.calls = append(l.calls, v); l.mu.Unlock() }

func (l *readyLog) get() []bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]bool(nil), l.calls...)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestProviderRetriesUntilReady(t *testing.T) {
	idp := fakeidp.New(t, "rm")
	idp.SetDown(true)
	var log readyLog
	p := NewProvider(ProviderOptions{Issuer: idp.Issuer(), RetryEvery: 50 * time.Millisecond, Logger: discard, OnReady: log.add})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()

	waitFor(t, "a failed attempt", func() bool { return len(log.get()) >= 1 })
	if p.Ready() {
		t.Fatal("Ready() is true while the provider is down")
	}
	if _, ok := p.Get(); ok {
		t.Fatal("Get() is ok while the provider is down")
	}
	before := len(log.get())
	for _, v := range log.get() {
		if v {
			t.Fatal("OnReady(true) while the provider is down")
		}
	}

	idp.SetDown(false)
	waitFor(t, "Ready()", p.Ready)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the first success")
	}
	calls := log.get()
	// One attempt may already be running when the provider comes up, so
	// at most 2 attempts after it: the last one is the success.
	if n := len(calls) - before; n < 1 || n > 2 {
		t.Fatalf("%d attempts after the provider came up, want 1 or 2 (calls %v)", n, calls)
	}
	if !calls[len(calls)-1] {
		t.Fatalf("last OnReady call is false: %v", calls)
	}
	trues := 0
	for _, v := range calls {
		if v {
			trues++
		}
	}
	if trues != 1 {
		t.Fatalf("OnReady(true) called %d times, want 1", trues)
	}
	if gp, ok := p.Get(); !ok || gp == nil {
		t.Fatal("Get() is not ok after Ready")
	}
}

func TestProviderRunStopsOnCancel(t *testing.T) {
	idp := fakeidp.New(t, "rm")
	idp.SetDown(true)
	p := NewProvider(ProviderOptions{Issuer: idp.Issuer(), RetryEvery: time.Hour, Logger: discard})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop when ctx ended")
	}
}

// TestProviderLogsNoBody: a failed discovery is logged with the status but
// without the body of the answer.
func TestProviderLogsNoBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "body-text-that-must-not-be-logged", http.StatusInternalServerError)
	}))
	defer srv.Close()
	var buf syncBuffer
	var once sync.Once
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := NewProvider(ProviderOptions{Issuer: srv.URL, RetryEvery: time.Hour, Logger: slog.New(slog.NewTextHandler(&buf, nil)),
		OnReady: func(bool) { once.Do(cancel) }})
	p.Run(ctx)
	out := buf.String()
	if !strings.Contains(out, "500") {
		t.Errorf("log does not name the status: %s", out)
	}
	if strings.Contains(out, "body-text") {
		t.Errorf("log holds the answer body: %s", out)
	}
}

// TestProviderRefusesRedirectToAnotherHost: discovery that redirects to
// another host fails.
func TestProviderRefusesRedirectToAnotherHost(t *testing.T) {
	idp := fakeidp.New(t, "rm")
	srv := httptest.NewServer(http.RedirectHandler(idp.Issuer()+"/.well-known/openid-configuration", http.StatusFound))
	defer srv.Close()
	var log readyLog
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := NewProvider(ProviderOptions{Issuer: srv.URL, RetryEvery: time.Hour, Logger: discard,
		OnReady: func(v bool) { log.add(v); cancel() }})
	p.Run(ctx)
	if p.Ready() || len(log.get()) != 1 || log.get()[0] {
		t.Fatalf("ready=%v calls=%v, want one failed attempt", p.Ready(), log.get())
	}
}

func TestDefaultHTTPClient(t *testing.T) {
	c := NewProvider(ProviderOptions{Issuer: "https://idp.example.com"}).HTTPClient()
	if c.Timeout != 10*time.Second {
		t.Errorf("timeout %v, want 10s", c.Timeout)
	}
	from, _ := http.NewRequest("GET", "https://idp.example.com/a", nil)
	same, _ := http.NewRequest("GET", "https://idp.example.com/b", nil)
	other, _ := http.NewRequest("GET", "https://evil.example.com/b", nil)
	down, _ := http.NewRequest("GET", "http://idp.example.com/b", nil)
	if err := c.CheckRedirect(same, []*http.Request{from}); err != nil {
		t.Errorf("same host refused: %v", err)
	}
	if err := c.CheckRedirect(other, []*http.Request{from}); err == nil {
		t.Error("another host allowed")
	}
	if err := c.CheckRedirect(down, []*http.Request{from}); err == nil {
		t.Error("https to http allowed")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
