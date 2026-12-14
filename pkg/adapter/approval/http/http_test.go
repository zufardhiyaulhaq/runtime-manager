package http_test

import (
	"context"
	"encoding/json"
	"fmt"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	apphttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/http"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

// fakeBoard is an approval service for the tests.
type fakeBoard struct {
	mu      sync.Mutex
	n       int
	tickets map[string]adapter.ApprovalDecision
	refs    map[string]string // by operation_id
	last    map[string]any
	auth    string
}

func (f *fakeBoard) Decide(ref string, d adapter.ApprovalDecision) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tickets[ref] = d
}

func (f *fakeBoard) ServeHTTP(w nethttp.ResponseWriter, r *nethttp.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = r.Header.Get("Authorization")
	if r.Method == nethttp.MethodPost {
		f.last = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&f.last)
		op, _ := f.last["operation_id"].(string)
		ref, ok := f.refs[op]
		if !ok {
			f.n++
			ref = fmt.Sprintf("T-%d", f.n)
			f.refs[op] = ref
			f.tickets[ref] = adapter.ApprovalDecision{State: adapter.ApprovalPending}
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"ref": ref})
		return
	}
	d, ok := f.tickets[strings.TrimPrefix(r.URL.Path, "/api/")]
	if !ok {
		nethttp.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"state": string(d.State), "message": d.Message})
}

func newBoard(t *testing.T) (*fakeBoard, *httptest.Server) {
	f := &fakeBoard{tickets: map[string]adapter.ApprovalDecision{}, refs: map[string]string{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func TestHTTPGate(t *testing.T) {
	conformance.ApprovalGate(t, func(t *testing.T) (adapter.ApprovalGate, conformance.GateController) {
		f, srv := newBoard(t)
		return apphttp.New(apphttp.Options{Name: "board", URL: srv.URL + "/api"}), f
	})
}

func TestHTTPGateSendsBodyAndToken(t *testing.T) {
	f, srv := newBoard(t)
	g := apphttp.New(apphttp.Options{Name: "board", URL: srv.URL + "/api", Token: "tok"})
	_, err := g.Request(context.Background(), adapter.ApprovalRequest{OperationID: "op1", Kind: "update", Cluster: "c1", Instance: "i1", Actor: "bob", ApprovalRef: "r1", Summary: "s", CallbackURL: "https://x/cb"})
	if err != nil {
		t.Fatal(err)
	}
	if f.auth != "Bearer tok" {
		t.Errorf("auth = %q", f.auth)
	}
	for k, want := range map[string]string{"operation_id": "op1", "kind": "update", "cluster": "c1", "instance": "i1", "actor": "bob", "approval_ref": "r1", "summary": "s", "callback_url": "https://x/cb"} {
		if f.last[k] != want {
			t.Errorf("body[%s] = %v, want %s", k, f.last[k], want)
		}
	}
}

func TestHTTPGateErrors(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if r.Method == nethttp.MethodGet {
			fmt.Fprint(w, `{"state":"maybe"}`)
			return
		}
		w.WriteHeader(500)
	}))
	defer srv.Close()
	g := apphttp.New(apphttp.Options{Name: "board", URL: srv.URL})
	if _, err := g.Request(context.Background(), adapter.ApprovalRequest{}); err == nil {
		t.Error("a 500 answer gave no error")
	}
	if _, err := g.Status(context.Background(), "x"); err == nil {
		t.Error("an unknown state gave no error")
	}
}

func TestHTTPCallbackSignature(t *testing.T) {
	secret := []byte("s3cret")
	g := apphttp.New(apphttp.Options{Name: "board", URL: "http://x", Secret: secret})
	var _ adapter.CallbackVerifier = g
	now := time.Now()
	body := []byte(`{"ref":"T-1","state":"approved","message":"fine"}`)
	hdr := func(secret []byte, at time.Time, body []byte) nethttp.Header {
		ts, sig := apphttp.Sign(secret, at, body)
		h := nethttp.Header{}
		h.Set(apphttp.TimestampHeader, ts)
		h.Set(apphttp.SignatureHeader, sig)
		return h
	}

	ref, d, err := g.VerifyCallback(hdr(secret, now, body), body, now)
	if err != nil || ref != "T-1" || d.State != adapter.ApprovalApproved || d.Message != "fine" {
		t.Fatalf("good callback = %q %+v %v", ref, d, err)
	}
	for name, c := range map[string]struct {
		h    nethttp.Header
		body []byte
	}{
		"wrong secret":  {hdr([]byte("other"), now, body), body},
		"body changed":  {hdr(secret, now, body), []byte(`{"ref":"T-1","state":"rejected"}`)},
		"6 minutes old": {hdr(secret, now.Add(-6*time.Minute), body), body},
		"6 minutes new": {hdr(secret, now.Add(6*time.Minute), body), body},
		"no headers":    {nethttp.Header{}, body},
		"no sha256 mark": {func() nethttp.Header {
			h := hdr(secret, now, body)
			h.Set(apphttp.SignatureHeader, strings.TrimPrefix(h.Get(apphttp.SignatureHeader), "sha256="))
			return h
		}(), body},
	} {
		if _, _, err := g.VerifyCallback(c.h, c.body, now); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// A gate without a secret takes no callbacks.
	open := apphttp.New(apphttp.Options{Name: "board", URL: "http://x"})
	if _, _, err := open.VerifyCallback(hdr(nil, now, body), body, now); err == nil {
		t.Error("a gate with no secret accepted a callback")
	}
	// 4 minutes old is inside the window.
	if _, _, err := g.VerifyCallback(hdr(secret, now.Add(-4*time.Minute), body), body, now); err != nil {
		t.Errorf("4 minutes old: %v", err)
	}
}
