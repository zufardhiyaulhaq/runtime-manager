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

// fixed are sinks that do not change.
type fixed map[string]adapter.EventSink

func (f fixed) Sinks(context.Context) (map[string]adapter.EventSink, error) { return f, nil }

func newDeliverer(s *store.Store, c *clock, m *metrics.M, sinks ...*fakeSink) *events.Deliverer {
	all := fixed{}
	d := &events.Deliverer{Store: s, Sinks: all, Now: c.now, Metrics: m}
	for _, k := range sinks {
		all[k.name] = k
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
	d := &events.Deliverer{Store: s, Now: c.now, Sinks: fixed{"ops": ops},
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
	pass(t, &events.Deliverer{Store: s, Now: c.now, Sinks: fixed{}})
	var n int
	if err := s.Pool().QueryRow(bg, `SELECT count(*) FROM events WHERE NOT fanned_out`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d events not fanned out", n)
	}
}

// heldSink fails every Send, but only after release is closed. Then end runs.
type heldSink struct {
	release chan struct{}
	end     func()
}

func (*heldSink) Name() string { return "a" }

func (s *heldSink) Send(context.Context, adapter.Event) error {
	<-s.release
	s.end()
	return errors.New("no answer")
}

// countedSink closes all when it has n events.
type countedSink struct {
	fakeSink
	n   int32
	got atomic.Int32
	all chan struct{}
}

func (s *countedSink) Send(ctx context.Context, e adapter.Event) error {
	err := s.fakeSink.Send(ctx, e)
	if s.got.Add(1) == s.n {
		close(s.all)
	}
	return err
}

// TestSlowSinkDoesNotStarveOthers: no send of sink a ends before sink b has all
// its events, and a has more due rows than one batch, all older than the rows of
// b. Sink b still gets its events in the first pass. Then the sends of a end, and
// they used the whole budget: a starts no more. Only the fake clock moves, so the
// speed of the machine does not matter.
func TestSlowSinkDoesNotStarveOthers(t *testing.T) {
	s := storetest.New(t)
	c := newClock()
	a := &heldSink{release: make(chan struct{}), end: sync.OnceFunc(func() { c.add(31 * time.Second) })}
	b := &countedSink{fakeSink: fakeSink{name: "b"}, n: 10, all: make(chan struct{})}
	d := &events.Deliverer{Store: s, Now: c.now, SendBudget: 30 * time.Second,
		Sinks:   fixed{"a": a, "b": b},
		Filters: []store.SinkFilter{{Name: "a", Types: []string{"a."}}, {Name: "b", Types: []string{"b."}}}}
	// 600 events for a first (lower seq), then 10 for b. One FanOut gives
	// them all the same next_at, so a's rows sort first.
	storetest.Exec(t, s, `INSERT INTO events (type, subject_kind, subject_key) SELECT 'a.x', 'test', 'k' || g FROM generate_series(1, 600) g`)
	addEvents(t, s, 10, "b.x")
	starved := make(chan bool, 1)
	go func() {
		select {
		case <-b.all:
			starved <- false
		case <-time.After(30 * time.Second): // only a broken deliverer needs it
			starved <- true
		}
		close(a.release)
	}()
	pass(t, d)
	if <-starved {
		t.Error("sink b waited for sink a")
	}
	if n := len(b.received()); n != 10 {
		t.Errorf("sink b got %d events in the first pass, want 10", n)
	}
	tried := 0
	for _, r := range deliveries(t, s, "a") {
		tried += r.attempts
	}
	// The 4 sends in flight, and the one that waited for a free place.
	if tried < 1 || tried > events.InFlight+1 {
		t.Errorf("sink a tried %d sends in one pass, want 1 to %d: its budget was used", tried, events.InFlight+1)
	}
}

// changing are sinks that can change, or fail to be read, between 2 passes.
type changing struct {
	now fixed
	err error
}

func (c *changing) Sinks(context.Context) (map[string]adapter.EventSink, error) { return c.now, c.err }

// A webhook of the database needs no restart, and a failed read of the sinks loses no
// event.
func TestStoredSinkChangesBetweenPasses(t *testing.T) {
	s, c, m := storetest.New(t), newClock(), newMetrics()
	conf, hook := &fakeSink{name: "conf"}, &fakeSink{name: "hook"}
	sinks := &changing{now: fixed{"conf": conf}}
	d := &events.Deliverer{Store: s, Sinks: sinks, Filters: []store.SinkFilter{{Name: "conf"}}, Now: c.now, Metrics: m}
	addEvents(t, s, 1, "old.event")
	pass(t, d)

	var row store.EventSink
	if err := s.InTx(bg, func(tx *store.Tx) (err error) {
		row, err = tx.CreateEventSink(store.EventSink{Name: "hook", URL: "https://h.example.com", SecretRef: "db://x"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	addEvents(t, s, 2, "new.event")
	sinks.err = errors.New("database is down")
	if err := d.Pass(bg); !errors.Is(err, sinks.err) {
		t.Fatalf("Pass = %v, want the error of the sinks", err)
	}
	if n := len(conf.received()); n != 1 {
		t.Errorf("the config sink got %d events, want only the old one", n)
	}
	sinks.now, sinks.err = fixed{"conf": conf, "hook": hook}, nil
	pass(t, d)
	if a, b := len(conf.received()), len(hook.received()); a != 3 || b != 2 {
		t.Errorf("the sinks got %d and %d events, want 3 and 2", a, b)
	}
	if n := testutil.CollectAndCount(m.EventDeliveriesPending); n != 2 {
		t.Errorf("pending gauges = %d, want 2", n)
	}

	// Deleted: no more events, no gauge.
	if err := s.InTx(bg, func(tx *store.Tx) error { return tx.DeleteEventSink("hook", row.RV) }); err != nil {
		t.Fatal(err)
	}
	sinks.now = fixed{"conf": conf}
	addEvents(t, s, 1, "last.event")
	pass(t, d)
	if a, b := len(conf.received()), len(hook.received()); a != 4 || b != 2 {
		t.Errorf("after the delete the sinks have %d and %d events, want 4 and 2", a, b)
	}
	if n := testutil.CollectAndCount(m.EventDeliveriesPending); n != 1 {
		t.Errorf("pending gauges after the delete = %d, want 1", n)
	}
}

// deletedSink is deleted while an event is on its way to it.
type deletedSink struct{ del func() }

func (deletedSink) Name() string { return "hook" }

func (s deletedSink) Send(context.Context, adapter.Event) error { s.del(); return errors.New("down") }

func TestSinkDeletedDuringSend(t *testing.T) {
	s, c := storetest.New(t), newClock()
	var row store.EventSink
	if err := s.InTx(bg, func(tx *store.Tx) (err error) {
		row, err = tx.CreateEventSink(store.EventSink{Name: "hook", URL: "https://h.example.com", SecretRef: "db://x"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	addEvents(t, s, 1, "x.y")
	sink := deletedSink{func() {
		if err := s.InTx(bg, func(tx *store.Tx) error {
			if err := tx.DeleteEventSink("hook", row.RV); err != nil {
				return err
			}
			return tx.DeleteDeliveries("hook")
		}); err != nil {
			t.Error(err)
		}
	}}
	pass(t, &events.Deliverer{Store: s, Now: c.now, Sinks: fixed{"hook": sink}})
	if got := deliveries(t, s, "hook"); len(got) != 0 {
		t.Errorf("deliveries of the deleted webhook = %v", got)
	}
}
