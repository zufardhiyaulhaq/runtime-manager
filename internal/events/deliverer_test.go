package events_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/events"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/metrics"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

var bg = context.Background()

// fakeSink records what it gets. fail makes every Send fail.
type fakeSink struct {
	name  string
	fail  bool
	delay time.Duration

	mu       sync.Mutex
	got      []adapter.Event
	inFlight atomic.Int32
	maxSeen  atomic.Int32
}

func (s *fakeSink) Name() string { return s.name }

func (s *fakeSink) Send(ctx context.Context, e adapter.Event) error {
	n := s.inFlight.Add(1)
	defer s.inFlight.Add(-1)
	for {
		m := s.maxSeen.Load()
		if n <= m || s.maxSeen.CompareAndSwap(m, n) {
			break
		}
	}
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	if s.fail {
		return errors.New("webhook \"" + s.name + "\": POST https://hooks.example.com answered 500")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, e)
	return nil
}

func (s *fakeSink) received() []adapter.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]adapter.Event(nil), s.got...)
}

// clock is a fake time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

// newClock starts a little after the wall clock, so rows written with the
// database's now() in the test are due at once.
func newClock() *clock { return &clock{t: time.Now().Add(2 * time.Second).Truncate(time.Microsecond)} }

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newDeliverer(s *store.Store, c *clock, m *metrics.M, sinks ...*fakeSink) *events.Deliverer {
	d := &events.Deliverer{Store: s, Sinks: map[string]adapter.EventSink{}, Now: c.now, Metrics: m}
	for _, k := range sinks {
		d.Sinks[k.name] = k
		d.Filters = append(d.Filters, store.SinkFilter{Name: k.name})
	}
	return d
}

func addEvents(t *testing.T, s *store.Store, n int, typ string) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := s.InTx(bg, func(tx *store.Tx) error {
			return tx.Event(typ, "cluster", fmt.Sprintf("c%d", i), map[string]any{"name": fmt.Sprintf("c%d", i)})
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func pass(t *testing.T, d *events.Deliverer) {
	t.Helper()
	if err := d.Pass(bg); err != nil {
		t.Fatal(err)
	}
}

type row struct {
	state    string
	attempts int
	nextAt   time.Time
	lastErr  string
}

// deliveries reads the delivery rows of one sink.
func deliveries(t *testing.T, s *store.Store, sink string) []row {
	t.Helper()
	rows, err := s.Pool().Query(bg, `SELECT d.state, d.attempts, d.next_at, d.last_error FROM event_deliveries d
		JOIN events e ON e.id = d.event_id WHERE d.sink = $1 ORDER BY e.seq`, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.state, &r.attempts, &r.nextAt, &r.lastErr); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func newMetrics() *metrics.M { return metrics.New(prometheus.NewRegistry()) }

func TestFailingSinkDoesNotBlockOthers(t *testing.T) {
	s := storetest.New(t)
	c := newClock()
	m := newMetrics()
	a, b := &fakeSink{name: "a", fail: true}, &fakeSink{name: "b"}
	d := newDeliverer(s, c, m, a, b)
	addEvents(t, s, 20, "cluster.onboarded")

	pass(t, d)
	pass(t, d)
	got := b.received()
	if len(got) != 20 {
		t.Fatalf("sink b got %d events in 2 passes, want 20", len(got))
	}
	ids := map[string]bool{}
	for _, e := range got {
		ids[e.ID] = true
		if e.Type != "cluster.onboarded" || e.Subject.Kind != "cluster" || e.Subject.Key == "" || e.Time.IsZero() || len(e.Data) == 0 {
			t.Errorf("event = %+v", e)
		}
	}
	if len(ids) != 20 {
		t.Errorf("sink b got %d different events, want 20", len(ids))
	}

	// Sink a backs off: 10 s after the first failure, 20 s after the second.
	first := deliveries(t, s, "a")
	if len(first) != 20 {
		t.Fatalf("sink a deliveries = %d", len(first))
	}
	for _, r := range first {
		if r.state != store.DeliveryPending || r.attempts != 1 || !r.nextAt.Equal(c.now().Add(10*time.Second)) {
			t.Fatalf("after 1 failure: %+v, want PENDING, 1 attempt, next_at now+10s", r)
		}
		if r.lastErr == "" {
			t.Error("last_error is empty")
		}
	}
	c.add(11 * time.Second)
	pass(t, d)
	for i, r := range deliveries(t, s, "a") {
		if r.attempts != 2 || !r.nextAt.After(first[i].nextAt) || !r.nextAt.Equal(c.now().Add(20*time.Second)) {
			t.Fatalf("after 2 failures: %+v, want 2 attempts, next_at now+20s", r)
		}
	}
	if v := testutil.ToFloat64(m.EventDeliveriesPending.WithLabelValues("a")); v != 20 {
		t.Errorf("pending{a} = %v, want 20", v)
	}
	if v := testutil.ToFloat64(m.EventDeliveriesPending.WithLabelValues("b")); v != 0 {
		t.Errorf("pending{b} = %v, want 0", v)
	}

	// 24 h after the events, a failure ends the delivery.
	c.add(24 * time.Hour)
	pass(t, d)
	for _, r := range deliveries(t, s, "a") {
		if r.state != store.DeliveryDead {
			t.Fatalf("after 24 h: %+v, want DEAD", r)
		}
	}
	if v := testutil.ToFloat64(m.EventDeliveriesDead.WithLabelValues("a")); v != 20 {
		t.Errorf("dead{a} = %v, want 20", v)
	}
	if v := testutil.ToFloat64(m.EventDeliveriesPending.WithLabelValues("a")); v != 0 {
		t.Errorf("pending{a} = %v, want 0", v)
	}
	if n := len(b.received()); n != 20 {
		t.Errorf("sink b got %d events in the end, want 20 (no repeats)", n)
	}
	// A DEAD delivery is never sent again.
	c.add(time.Hour)
	pass(t, d)
	for _, r := range deliveries(t, s, "a") {
		if r.state != store.DeliveryDead || r.attempts != 3 {
			t.Fatalf("a dead delivery changed: %+v", r)
		}
	}
}

func TestBackoffCapsAtOneHour(t *testing.T) {
	for attempts, want := range map[int]time.Duration{
		0: 10 * time.Second, 1: 20 * time.Second, 2: 40 * time.Second, 8: 2560 * time.Second,
		9: time.Hour, 30: time.Hour, 100: time.Hour, 10000: time.Hour,
	} {
		if got := events.RetryAfter(attempts); got != want {
			t.Errorf("RetryAfter(%d) = %s, want %s", attempts, got, want)
		}
	}

	s := storetest.New(t)
	c := newClock()
	d := newDeliverer(s, c, newMetrics(), &fakeSink{name: "a", fail: true})
	addEvents(t, s, 1, "cluster.onboarded")
	if _, err := s.FanOut(bg, d.Filters); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, s, `UPDATE event_deliveries SET attempts = 30`)
	pass(t, d)
	r := deliveries(t, s, "a")[0]
	if r.attempts != 31 || !r.nextAt.Equal(c.now().Add(time.Hour)) {
		t.Errorf("delivery = %+v, want 31 attempts and next_at now+1h", r)
	}
}

func TestRemovedSinkDeliveriesDropped(t *testing.T) {
	s := storetest.New(t)
	c := newClock()
	a, b := &fakeSink{name: "a", fail: true}, &fakeSink{name: "b", fail: true}
	pass(t, func() *events.Deliverer {
		d := newDeliverer(s, c, newMetrics(), a, b)
		addEvents(t, s, 3, "x.y")
		return d
	}())
	if len(deliveries(t, s, "a")) != 3 || len(deliveries(t, s, "b")) != 3 {
		t.Fatal("setup: want 3 deliveries per sink")
	}

	// The config now has only sink b.
	m := newMetrics()
	pass(t, newDeliverer(s, c, m, b))
	if n := len(deliveries(t, s, "a")); n != 0 {
		t.Errorf("removed sink a still has %d deliveries", n)
	}
	if n := len(deliveries(t, s, "b")); n != 3 {
		t.Errorf("sink b has %d deliveries, want 3", n)
	}
	if v := testutil.ToFloat64(m.EventDeliveriesPending.WithLabelValues("b")); v != 3 {
		t.Errorf("pending{b} = %v, want 3", v)
	}
}

func TestSinkAddedLaterGetsOnlyNew(t *testing.T) {
	s := storetest.New(t)
	c := newClock()
	a, b := &fakeSink{name: "a"}, &fakeSink{name: "b"}
	addEvents(t, s, 3, "old.event")
	pass(t, newDeliverer(s, c, newMetrics(), a))

	addEvents(t, s, 2, "new.event")
	pass(t, newDeliverer(s, c, newMetrics(), a, b))
	if n := len(a.received()); n != 5 {
		t.Errorf("sink a got %d events, want 5", n)
	}
	got := b.received()
	if len(got) != 2 {
		t.Fatalf("sink b got %d events, want only the 2 new ones", len(got))
	}
	for _, e := range got {
		if e.Type != "new.event" {
			t.Errorf("sink b got an old event: %s", e.Type)
		}
	}
}

func TestFilterByTypePrefix(t *testing.T) {
	s := storetest.New(t)
	c := newClock()
	ops := &fakeSink{name: "ops"}
	d := &events.Deliverer{Store: s, Now: c.now, Sinks: map[string]adapter.EventSink{"ops": ops},
		Filters: []store.SinkFilter{{Name: "ops", Types: []string{"operation."}}}}
	addEvents(t, s, 2, "operation.failed")
	addEvents(t, s, 2, "cluster.onboarded")
	pass(t, d)
	if got := ops.received(); len(got) != 2 || got[0].Type != "operation.failed" {
		t.Errorf("sink got %d events (%v), want the 2 operation events", len(got), got)
	}
}

func TestAtMostFourInFlightPerSink(t *testing.T) {
	s := storetest.New(t)
	c := newClock()
	slow := &fakeSink{name: "slow", delay: 50 * time.Millisecond}
	other := &fakeSink{name: "other", delay: 50 * time.Millisecond}
	addEvents(t, s, 12, "x.y")
	pass(t, newDeliverer(s, c, newMetrics(), slow, other))
	for _, k := range []*fakeSink{slow, other} {
		if n := len(k.received()); n != 12 {
			t.Errorf("sink %s got %d events, want 12", k.name, n)
		}
		if m := k.maxSeen.Load(); m > 4 || m < 2 {
			t.Errorf("sink %s had %d sends in flight, want 2 to 4", k.name, m)
		}
	}
}

func TestPassPurgesOldEventsHourly(t *testing.T) {
	s := storetest.New(t)
	c := newClock()
	d := newDeliverer(s, c, newMetrics(), &fakeSink{name: "a"})
	count := func() int {
		var n int
		if err := s.Pool().QueryRow(bg, `SELECT count(*) FROM events`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	addEvents(t, s, 2, "x.y")
	pass(t, d) // delivered
	storetest.Exec(t, s, `UPDATE events SET at = now() - interval '8 days'`)
	addEvents(t, s, 1, "x.y") // a new one stays
	pass(t, d)
	if n := count(); n != 3 {
		t.Fatalf("events = %d, want 3: the first pass purged, the next one waits an hour", n)
	}
	c.add(time.Hour)
	pass(t, d)
	if n := count(); n != 1 {
		t.Errorf("events = %d, want 1 after the hourly purge", n)
	}
}

func TestNoSinksStillFansOut(t *testing.T) {
	s := storetest.New(t)
	c := newClock()
	addEvents(t, s, 2, "x.y")
	pass(t, &events.Deliverer{Store: s, Now: c.now})
	var n int
	if err := s.Pool().QueryRow(bg, `SELECT count(*) FROM events WHERE NOT fanned_out`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d events not fanned out", n)
	}
}

// TestSlowSinkDoesNotStarveOthers: sink a times out on every send and has
// more due rows than one batch, all older than sink b's rows. Sink b still
// gets its events in the first pass.
func TestSlowSinkDoesNotStarveOthers(t *testing.T) {
	s := storetest.New(t)
	c := newClock()
	a := &fakeSink{name: "a", fail: true, delay: 50 * time.Millisecond}
	b := &fakeSink{name: "b"}
	d := &events.Deliverer{Store: s, Now: c.now, SendBudget: 100 * time.Millisecond,
		Sinks:   map[string]adapter.EventSink{"a": a, "b": b},
		Filters: []store.SinkFilter{{Name: "a", Types: []string{"a."}}, {Name: "b", Types: []string{"b."}}}}
	// 600 events for a first (lower seq), then 10 for b. One FanOut gives
	// them all the same next_at, so a's rows sort first.
	storetest.Exec(t, s, `INSERT INTO events (type, subject_kind, subject_key) SELECT 'a.x', 'test', 'k' || g FROM generate_series(1, 600) g`)
	addEvents(t, s, 10, "b.x")
	start := time.Now()
	pass(t, d)
	if n := len(b.received()); n != 10 {
		t.Fatalf("sink b got %d events in the first pass, want 10", n)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the pass took %s; the send budget did not stop sink a", took)
	}
	tried := 0
	for _, r := range deliveries(t, s, "a") {
		tried += r.attempts
	}
	if tried == 0 || tried > 20 {
		t.Errorf("sink a tried %d sends in one pass, want a few (budget 100 ms, 50 ms each, 4 in flight)", tried)
	}
}
