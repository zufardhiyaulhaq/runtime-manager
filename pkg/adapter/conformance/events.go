package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Receiver is the outside system behind an EventSink, as the suite sees it.
// Received lists the events the system took, in order. FailNext makes the
// system refuse the next n events (a webhook receiver answers 500).
type Receiver interface {
	Received() []adapter.Event
	FailNext(n int)
}

// EventSink checks an adapter.EventSink. newSink returns a sink and the
// Receiver it sends to. Each subtest gets a new pair.
func EventSink(t *testing.T, newSink func(t *testing.T) (adapter.EventSink, Receiver)) {
	t.Helper()
	e := adapter.Event{ID: "5d9f0c1e-3b0a-4c43-8f0e-2f1b6a7c9d10", Type: "cluster.onboarded",
		Time:    time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Subject: adapter.EventSubject{Kind: "cluster", Key: "conformance-a"},
		Data:    json.RawMessage(`{"name":"conformance-a","labels":{"env":"dev"},"state":"READY","path":"/v1/clusters/conformance-a"}`)}
	t.Run("name", func(t *testing.T) { s, _ := newSink(t); report(t, checkSinkName(s)) })
	t.Run("delivers", func(t *testing.T) { s, r := newSink(t); report(t, checkSinkDelivers(s, r, e)) })
	t.Run("failure is an error", func(t *testing.T) { s, r := newSink(t); report(t, checkSinkFailure(s, r, e)) })
	t.Run("cancelled context", func(t *testing.T) { s, _ := newSink(t); report(t, checkSinkCancelled(s, e)) })
}

func checkSinkName(s adapter.EventSink) error {
	if s.Name() == "" {
		return errors.New("Name() is empty")
	}
	return nil
}

// checkSinkDelivers sends e and expects the receiver to get exactly one more
// event with the same id, type, subject and data.
func checkSinkDelivers(s adapter.EventSink, r Receiver, e adapter.Event) error {
	before := len(r.Received())
	if err := s.Send(context.Background(), e); err != nil {
		return fmt.Errorf("Send gave an error: %w", err)
	}
	got := r.Received()
	if len(got) != before+1 {
		return fmt.Errorf("the receiver got %d events, want %d", len(got)-before, 1)
	}
	g := got[len(got)-1]
	switch {
	case g.ID != e.ID:
		return fmt.Errorf("the receiver got id %q, want %q", g.ID, e.ID)
	case g.Type != e.Type:
		return fmt.Errorf("the receiver got type %q, want %q", g.Type, e.Type)
	case g.Subject != e.Subject:
		return fmt.Errorf("the receiver got subject %+v, want %+v", g.Subject, e.Subject)
	case !sameJSON(g.Data, e.Data):
		return fmt.Errorf("the receiver got data %s, want %s", g.Data, e.Data)
	}
	return nil
}

// checkSinkFailure makes the receiver refuse one event: Send must say so.
// The next Send must work again.
func checkSinkFailure(s adapter.EventSink, r Receiver, e adapter.Event) error {
	r.FailNext(1)
	if err := s.Send(context.Background(), e); err == nil {
		return errors.New("Send gave no error when the receiver refused the event")
	}
	if err := s.Send(context.Background(), e); err != nil {
		return fmt.Errorf("Send after one refused event gave an error: %w", err)
	}
	return nil
}

func checkSinkCancelled(s adapter.EventSink, e adapter.Event) error {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Send(ctx, e); err == nil {
		return errors.New("a cancelled context gave no error")
	}
	return nil
}

// sameJSON reports whether a and b hold the same JSON value, whatever the
// spacing and key order.
func sameJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}
