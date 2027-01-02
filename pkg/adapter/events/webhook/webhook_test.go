package webhook_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/events/webhook"
)

var secret = []byte("hook-secret")

// receiver is a webhook endpoint for the tests. It checks the signature of
// every call the way a real receiver should, and answers 401 when it is
// wrong.
type receiver struct {
	mu      sync.Mutex
	got     []adapter.Event
	fail    int
	headers []http.Header
	bodies  [][]byte
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.headers = append(r.headers, req.Header.Clone())
	r.bodies = append(r.bodies, body)
	if req.Method != http.MethodPost || !validSignature(req.Header, body) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.fail > 0 {
		r.fail--
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var e adapter.Event
	if err := json.Unmarshal(body, &e); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	r.got = append(r.got, e)
	w.WriteHeader(http.StatusNoContent)
}

func (r *receiver) Received() []adapter.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]adapter.Event(nil), r.got...)
}

func (r *receiver) FailNext(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = n
}

// validSignature checks X-Event-Signature without the webhook package: the
// HMAC-SHA256 of "<timestamp>.<body>" with the secret.
func validSignature(h http.Header, body []byte) bool {
	ts := h.Get("X-Event-Timestamp")
	if _, err := strconv.ParseInt(ts, 10, 64); err != nil {
		return false
	}
	sig, ok := strings.CutPrefix(h.Get("X-Event-Signature"), "sha256=")
	if !ok {
		return false
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts + "."))
	m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}

func newSink(t *testing.T, h http.Handler) *webhook.Sink {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	s, err := webhook.New(webhook.Options{Name: "hook", URL: srv.URL + "/events/", Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestWebhookConformance(t *testing.T) {
	conformance.EventSink(t, func(t *testing.T) (adapter.EventSink, conformance.Receiver) {
		r := &receiver{}
		return newSink(t, r), r
	})
}

func event() adapter.Event {
	return adapter.Event{ID: "0b6f5d1c-1f7e-4a54-9d2c-7a1d5f6e8c90", Type: "operation.succeeded",
		Time:    time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC),
		Subject: adapter.EventSubject{Kind: "operation", Key: "op-1"},
		Data:    json.RawMessage(`{"id":"op-1","state":"SUCCEEDED","path":"/v1/operations/op-1"}`)}
}

func TestWebhookSignature(t *testing.T) {
	r := &receiver{}
	before := time.Now().Unix()
	if err := newSink(t, r).Send(context.Background(), event()); err != nil {
		t.Fatal(err)
	}
	if len(r.headers) != 1 {
		t.Fatalf("calls = %d, want 1", len(r.headers))
	}
	h, body := r.headers[0], r.bodies[0]
	if h.Get("X-Event-Id") != "0b6f5d1c-1f7e-4a54-9d2c-7a1d5f6e8c90" || h.Get("X-Event-Type") != "operation.succeeded" {
		t.Errorf("id/type headers = %q %q", h.Get("X-Event-Id"), h.Get("X-Event-Type"))
	}
	if h.Get("Content-Type") != "application/json" {
		t.Errorf("content type = %q", h.Get("Content-Type"))
	}
	ts, err := strconv.ParseInt(h.Get("X-Event-Timestamp"), 10, 64)
	if err != nil || ts < before || ts > time.Now().Unix() {
		t.Errorf("timestamp = %q, want Unix seconds of now", h.Get("X-Event-Timestamp"))
	}
	if !validSignature(h, body) {
		t.Errorf("signature %q does not match the body", h.Get("X-Event-Signature"))
	}
	// The body is the D13 JSON and nothing else.
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"id": "0b6f5d1c-1f7e-4a54-9d2c-7a1d5f6e8c90", "type": "operation.succeeded", "time": "2026-12-11T08:00:00Z",
		"subject": map[string]any{"kind": "operation", "key": "op-1"},
		"data":    map[string]any{"id": "op-1", "state": "SUCCEEDED", "path": "/v1/operations/op-1"},
	}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Errorf("body = %s\nwant %s", gb, wb)
	}
	if len(r.Received()) != 1 {
		t.Errorf("the receiver did not accept the call")
	}
}

func TestWebhookEmptyDataIsAnObject(t *testing.T) {
	r := &receiver{}
	e := event()
	e.Data = nil
	if err := newSink(t, r).Send(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(r.bodies[0]), `"data":{}`) {
		t.Errorf("body = %s, want data {}", r.bodies[0])
	}
}

func TestWebhookErrorHasNoBody(t *testing.T) {
	s := newSink(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("SECRET token=abc"))
	}))
	err := s.Send(context.Background(), event())
	if err == nil {
		t.Fatal("a 500 answer gave no error")
	}
	msg := err.Error()
	if strings.Contains(msg, "SECRET") || strings.Contains(msg, "token=abc") {
		t.Errorf("error holds the answer body: %s", msg)
	}
	for _, want := range []string{"hook", "POST", "/events", "500"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name %q", msg, want)
		}
	}
}

func TestWebhookRedirectIsAnError(t *testing.T) {
	r := &receiver{}
	target := httptest.NewServer(r)
	t.Cleanup(target.Close)
	s := newSink(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, target.URL, http.StatusTemporaryRedirect)
	}))
	if err := s.Send(context.Background(), event()); err == nil {
		t.Error("a redirect gave no error")
	}
	if len(r.bodies) != 0 {
		t.Error("the sink followed the redirect and sent the signed body to another URL")
	}
}

func TestWebhookErrorRedactsURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	t.Cleanup(srv.Close)
	u := strings.Replace(srv.URL, "http://", "http://user:pa55word@", 1)
	s, err := webhook.New(webhook.Options{Name: "hook", URL: u, Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Send(context.Background(), event())
	if err == nil || strings.Contains(err.Error(), "pa55word") {
		t.Errorf("err = %v, want an error without the password", err)
	}
}

func TestWebhookNewChecksOptions(t *testing.T) {
	for name, o := range map[string]webhook.Options{
		"no name":        {URL: "https://hooks.example.com", Secret: secret},
		"no url":         {Name: "hook", Secret: secret},
		"ftp url":        {Name: "hook", URL: "ftp://hooks.example.com", Secret: secret},
		"no host":        {Name: "hook", URL: "https://", Secret: secret},
		"not a url":      {Name: "hook", URL: "://x", Secret: secret},
		"no secret":      {Name: "hook", URL: "https://hooks.example.com"},
		"relative url":   {Name: "hook", URL: "/events", Secret: secret},
		"no scheme host": {Name: "hook", URL: "hooks.example.com", Secret: secret},
	} {
		if _, err := webhook.New(o); err == nil {
			t.Errorf("%s: New gave no error", name)
		}
	}
	s, err := webhook.New(webhook.Options{Name: "hook", URL: "https://hooks.example.com/in/", Secret: secret})
	if err != nil || s.Name() != "hook" {
		t.Fatalf("New = %v, %v", s, err)
	}
}

func TestWebhookErrorHasNoQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	t.Cleanup(srv.Close)
	s, err := webhook.New(webhook.Options{Name: "hook", URL: srv.URL + "/events?token=SECRET", Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Send(context.Background(), event())
	if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), srv.URL+"/events") {
		t.Errorf("err = %v, want scheme://host/path and no query", err)
	}
}

// TestSignKnownValue pins the scheme. Receivers depend on it.
func TestSignKnownValue(t *testing.T) {
	ts, sig := webhook.Sign([]byte("key"), time.Unix(1700000000, 0), []byte(`{"a":1}`))
	if ts != "1700000000" {
		t.Errorf("timestamp = %q", ts)
	}
	// printf '1700000000.{"a":1}' | openssl dgst -sha256 -hmac key
	if want := "sha256=a438e398bfafc57e4396bb7fc2304422f0f768e965d073ca313cb52e22e6ad03"; sig != want {
		t.Errorf("signature = %q, want %q", sig, want)
	}
}
