package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// memSink is a correct sink that keeps what it gets in memory. It is its own
// Receiver.
type memSink struct {
	name string
	mu   sync.Mutex
	got  []adapter.Event
	fail int
	// broken behaviour, for the checks below
	ignoreCtx, ignoreFail, drop bool
	mangle                      func(*adapter.Event)
}

func (s *memSink) Name() string { return s.name }

func (s *memSink) Send(ctx context.Context, e adapter.Event) error {
	if err := ctx.Err(); err != nil && !s.ignoreCtx {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail > 0 {
		s.fail--
		if !s.ignoreFail {
			return errors.New("receiver answered 500")
		}
	}
	if s.drop {
		return nil
	}
	if s.mangle != nil {
		s.mangle(&e)
	}
	s.got = append(s.got, e)
	return nil
}

func (s *memSink) Received() []adapter.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]adapter.Event(nil), s.got...)
}

func (s *memSink) FailNext(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = n
}

func TestSinkChecksPassOnGoodSink(t *testing.T) {
	e := sampleEvent()
	for name, err := range map[string]error{
		"name":      checkSinkName(&memSink{name: "mem"}),
		"delivers":  func() error { s := &memSink{name: "mem"}; return checkSinkDelivers(s, s, e) }(),
		"failure":   func() error { s := &memSink{name: "mem"}; return checkSinkFailure(s, s, e) }(),
		"cancelled": checkSinkCancelled(&memSink{name: "mem"}, e),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSinkChecksCatchBrokenSinks(t *testing.T) {
	e := sampleEvent()
	deliver := func(s *memSink) func() error { return func() error { return checkSinkDelivers(s, s, e) } }
	cases := []struct {
		name  string
		check func() error
	}{
		{"empty name", func() error { return checkSinkName(&memSink{}) }},
		{"drops the event", deliver(&memSink{name: "x", drop: true})},
		{"changes the id", deliver(&memSink{name: "x", mangle: func(e *adapter.Event) { e.ID = "other" }})},
		{"changes the type", deliver(&memSink{name: "x", mangle: func(e *adapter.Event) { e.Type = "other" }})},
		{"changes the subject", deliver(&memSink{name: "x", mangle: func(e *adapter.Event) { e.Subject.Key = "other" }})},
		{"changes the data", deliver(&memSink{name: "x", mangle: func(e *adapter.Event) { e.Data = json.RawMessage(`{"name":"other"}`) }})},
		{"hides a failure", func() error { s := &memSink{name: "x", ignoreFail: true}; return checkSinkFailure(s, s, e) }},
		{"ignores cancelled context", func() error { return checkSinkCancelled(&memSink{name: "x", ignoreCtx: true}, e) }},
	}
	for _, c := range cases {
		if err := c.check(); err == nil {
			t.Errorf("%s: check returned no error", c.name)
		}
	}
}

func TestSameJSON(t *testing.T) {
	if !sameJSON(json.RawMessage(`{"a": 1, "b": [1, 2]}`), json.RawMessage(`{"b":[1,2],"a":1}`)) {
		t.Error("same JSON with other spacing and key order is not the same")
	}
	if sameJSON(json.RawMessage(`{"a":1}`), json.RawMessage(`{"a":2}`)) {
		t.Error("other JSON is the same")
	}
}

func TestEventSinkSuiteRunsOnGoodSink(t *testing.T) {
	EventSink(t, func(*testing.T) (adapter.EventSink, Receiver) {
		s := &memSink{name: "mem"}
		return s, s
	})
}

func sampleEvent() adapter.Event {
	return adapter.Event{ID: "0b6f5d1c-1f7e-4a54-9d2c-7a1d5f6e8c90", Type: "catalog.synced",
		Time: time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC), Subject: adapter.EventSubject{Kind: "catalog_source", Key: "main"},
		Data: json.RawMessage(`{"name":"main","path":"/v1/catalog-sources/main"}`)}
}
