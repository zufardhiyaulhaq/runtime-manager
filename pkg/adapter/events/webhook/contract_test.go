package webhook_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract/contracttest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/events/webhook"
)

var headers = []string{webhook.IDHeader, webhook.TypeHeader, webhook.TimestampHeader, webhook.SignatureHeader}

func contractSink(t *testing.T, s *contracttest.Server) *webhook.Sink {
	t.Helper()
	sink, err := webhook.New(webhook.Options{Name: "hook", URL: s.Start(t), Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return sink
}

// What the sink sends is what api/adapters/events.yaml says.
func TestContractRequests(t *testing.T) {
	noData := event()
	noData.Data = nil
	s := &contracttest.Server{Status: 200}
	sink := contractSink(t, s)
	for i, e := range []adapter.Event{event(), noData} {
		if err := sink.Send(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		if len(s.Reqs) != i+1 {
			t.Fatalf("%d calls, want %d", len(s.Reqs), i+1)
		}
		r, body := s.Reqs[i], s.Bodies[i]
		if r.Method != "POST" || r.URL.Path != "/" {
			t.Errorf("Send sent %s %s, want POST /", r.Method, r.URL.Path)
		}
		if err := adaptercontract.ValidateRequest("events", r, body); err != nil {
			t.Errorf("the call is not in the contract: %s", adaptercontract.Clean(err))
		}
		if _, ok := r.Header["Authorization"]; ok {
			t.Error("the call has an Authorization header")
		}
		for _, name := range headers {
			if r.Header.Get(name) == "" {
				t.Errorf("the call has no header %s", name)
			}
			// The contract says that each one is always there.
			less := r.Clone(t.Context())
			less.Header.Del(name)
			if got, want := adaptercontract.Clean(adaptercontract.ValidateRequest("events", less, body)), "header "+name+": required"; got != want {
				t.Errorf("a call with no %s: Clean = %q, want %q", name, got, want)
			}
		}
	}
}

// The sink accepts every example as an event, and the contract accepts an
// answer exactly when the sink does.
func TestContractAnswers(t *testing.T) {
	doc, err := adaptercontract.Load("events")
	if err != nil {
		t.Fatal(err)
	}
	for name, ex := range doc.Paths.Value("/").Post.RequestBody.Value.Content["application/json"].Examples {
		b, err := json.Marshal(ex.Value.Value)
		if err != nil {
			t.Fatal(err)
		}
		var e adapter.Event
		if err := json.Unmarshal(b, &e); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := contractSink(t, &contracttest.Server{Status: 200}).Send(t.Context(), e); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for status, ok := range map[int]bool{200: true, 202: true, 204: true, 302: false, 401: false, 500: false} {
		s := &contracttest.Server{Status: status}
		if status != 204 {
			s.Body = []byte("not JSON")
		}
		if err := contractSink(t, s).Send(t.Context(), event()); (err == nil) != ok {
			t.Errorf("%d: the sink gives err %v, want accepted = %v", status, err, ok)
		}
		err := adaptercontract.ValidateResponse("events", httptest.NewRequest("POST", "/", nil), status, http.Header{"Content-Type": {"text/plain"}}, s.Body)
		if (err == nil) != ok {
			t.Errorf("%d: the contract gives %q, want accepted = %v", status, adaptercontract.Clean(err), ok)
		}
	}
}
