package store_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func TestMigrate0014EndsWaitingOperations(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t)
	migrateTo(t, s, 13)
	storetest.Exec(t, s, `INSERT INTO operations (kind, cluster, state, message, params, finished_at) VALUES
		('install',  'waits',     'WAITING_APPROVAL', '',                 '{}', NULL),
		('install',  'cancelled', 'CANCELLED',        'cancelled by bob', '{}', '2026-01-01T00:00:00Z'),
		('offboard', 'approved',  'RUNNING',          '',                 '{"rv": 3, "request": {"mode": "uninstall"}}', NULL),
		('adopt',    'listed',    'RUNNING',          '',                 '{"rv": 3, "previous_applications": ["old"], "request": {"addon": "a"}}', NULL),
		('offboard', 'direct',    'RUNNING',          '',                 '{"mode": "orphan"}', NULL),
		('install',  'done',      'SUCCEEDED',        'ok',               '{"request": {"addon": "a"}}', now())`)
	storetest.Exec(t, s, `DELETE FROM events`)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for cluster, want := range map[string]struct{ state, message, params string }{
		"waits":     {store.OpFailed, "approval is removed; send the change again", `{}`},
		"cancelled": {store.OpFailed, "cancelled before it started", `{}`},
		"approved":  {store.OpRunning, "", `{"mode": "uninstall"}`},
		"listed":    {store.OpRunning, "", `{"addon": "a", "previous_applications": ["old"]}`},
		"direct":    {store.OpRunning, "", `{"mode": "orphan"}`},
		"done":      {store.OpSucceeded, "ok", `{"request": {"addon": "a"}}`},
	} {
		var id string
		if err := s.Pool().QueryRow(ctx, `SELECT id::text FROM operations WHERE cluster = $1`, cluster).Scan(&id); err != nil {
			t.Fatal(err)
		}
		op, err := s.GetOperation(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var got, params any
		_ = json.Unmarshal(op.Params, &got)
		_ = json.Unmarshal([]byte(want.params), &params)
		if op.State != want.state || op.Message != want.message || !reflect.DeepEqual(got, params) {
			t.Errorf("%s = %s %q %s, want %+v", cluster, op.State, op.Message, op.Params, want)
		}
		if (op.FinishedAt == nil) != (want.state == store.OpRunning) {
			t.Errorf("%s: finished_at = %v", cluster, op.FinishedAt)
		}
	}
	if n := eventCount(t, s); n != 0 {
		t.Errorf("the migration wrote %d events", n)
	}
	// The trigger works again after it.
	storetest.Exec(t, s, `UPDATE operations SET state = 'FAILED' WHERE cluster = 'direct'`)
	if n := eventCount(t, s); n != 1 {
		t.Errorf("a change after the migration wrote %d events, want 1", n)
	}
}

func eventCount(t *testing.T, s *store.Store) (n int) {
	t.Helper()
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestEventSinkRows(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	var a store.EventSink
	mustTx(t, s, func(tx *store.Tx) (err error) {
		a, err = tx.CreateEventSink(store.EventSink{Name: "a", URL: "https://h.example.com/a", SecretRef: "db://a"})
		return err
	})
	if a.Types == nil || len(a.Types) != 0 || a.RV == 0 {
		t.Errorf("created = %+v, want an empty list of types and an rv", a)
	}
	if err := s.InTx(ctx, func(tx *store.Tx) error { _, err := tx.CreateEventSink(a); return err }); !errors.Is(err, store.ErrExists) {
		t.Errorf("the same name again: %v, want ErrExists", err)
	}
	next := a
	next.URL, next.Types = "https://h.example.com/b", []string{"operation.failed", "breaker."}
	for _, write := range map[string]func(tx *store.Tx, rv int64) error{
		"update": func(tx *store.Tx, rv int64) error { _, err := tx.UpdateEventSink(next, rv); return err },
		"delete": func(tx *store.Tx, rv int64) error { return tx.DeleteEventSink("a", rv) },
	} {
		if err := s.InTx(ctx, func(tx *store.Tx) error { return write(tx, a.RV+1) }); !errors.Is(err, store.ErrConflict) {
			t.Errorf("a wrong rv: %v, want ErrConflict", err)
		}
	}
	mustTx(t, s, func(tx *store.Tx) error { _, err := tx.UpdateEventSink(next, a.RV); return err })
	got, err := s.GetEventSink(ctx, "a")
	if err != nil || got.URL != next.URL || !slices.Equal(got.Types, next.Types) || got.RV == a.RV {
		t.Errorf("after the update = %+v, %v", got, err)
	}
	mustTx(t, s, func(tx *store.Tx) error { return tx.DeleteEventSink("a", got.RV) })
	if _, err := s.GetEventSink(ctx, "a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("after the delete: %v", err)
	}
}

func newSink(t *testing.T, s *store.Store, name string, types ...string) store.EventSink {
	t.Helper()
	var out store.EventSink
	mustTx(t, s, func(tx *store.Tx) (err error) {
		out, err = tx.CreateEventSink(store.EventSink{Name: name, URL: "https://h.example.com/" + name, Types: types, SecretRef: "db://" + name})
		return err
	})
	return out
}

func sinksOf(t *testing.T, s *store.Store) map[string]int {
	t.Helper()
	c, err := s.DeliveryCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestFanOutUsesConfigAndStoredSinks(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	newSink(t, s, "all")
	newSink(t, s, "ops", "operation.")
	newSink(t, s, "both") // the config has this name too, and wants less
	addEvent(t, s, "operation.failed")
	addEvent(t, s, "catalog.synced")
	if _, err := s.FanOut(ctx, []store.SinkFilter{{Name: "conf"}, {Name: "both", Types: []string{"catalog."}}}); err != nil {
		t.Fatal(err)
	}
	if got, want := sinksOf(t, s), map[string]int{"all": 2, "ops": 1, "conf": 2, "both": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("deliveries = %v, want %v", got, want)
	}
	if err := s.DropUnknownDeliveries(ctx, []string{"both"}); err != nil {
		t.Fatal(err)
	}
	if got, want := sinksOf(t, s), map[string]int{"all": 2, "ops": 1, "both": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("after the drop = %v, want %v", got, want)
	}
}

// When the webhooks cannot be read, the events wait for the next pass.
func TestFanOutKeepsEventsWhenSinksAreUnreadable(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	newSink(t, s, "a")
	addEvent(t, s, "operation.failed")
	storetest.Exec(t, s, `ALTER TABLE event_sinks RENAME TO gone`)
	if n, err := s.FanOut(ctx, []store.SinkFilter{{Name: "conf"}}); err == nil || n != 0 {
		t.Fatalf("FanOut = %d, %v, want an error", n, err)
	}
	storetest.Exec(t, s, `ALTER TABLE gone RENAME TO event_sinks`)
	if n, err := s.FanOut(ctx, []store.SinkFilter{{Name: "conf"}}); err != nil || n != 1 {
		t.Fatalf("FanOut = %d, %v, want the event", n, err)
	}
	if got, want := sinksOf(t, s), map[string]int{"a": 1, "conf": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("deliveries = %v, want %v", got, want)
	}
}

// A fan-out holds the webhooks until its rows are written. So a delete waits for it,
// and then also takes the rows that it wrote.
func TestDeleteWaitsForFanOut(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	a := newSink(t, s, "a")
	addEvent(t, s, "operation.failed")
	// The fan-out stops where it writes its rows.
	hold, err := s.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if _, err := hold.Exec(ctx, `LOCK TABLE event_deliveries IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.FanOut(ctx, nil); done <- err }()
	deadline := time.Now().Add(10 * time.Second)
	for waits := 0; waits == 0; time.Sleep(10 * time.Millisecond) {
		if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE NOT granted AND relation = 'event_deliveries'::regclass`).Scan(&waits); err != nil || time.Now().After(deadline) {
			t.Fatalf("the fan-out does not write: %v", err)
		}
	}
	if _, err := s.Pool().Exec(ctx, `SELECT 1 FROM event_sinks FOR UPDATE NOWAIT`); err == nil {
		t.Error("the fan-out does not hold the webhook")
	}
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mustTx(t, s, func(tx *store.Tx) error {
		if err := tx.DeleteEventSink("a", a.RV); err != nil {
			return err
		}
		return tx.DeleteDeliveries("a")
	})
	if got := sinksOf(t, s); len(got) != 0 {
		t.Errorf("deliveries after the delete = %v", got)
	}
}

func TestSinkStats(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	for _, typ := range []string{"a.1", "a.2", "a.3", "a.4"} {
		addEvent(t, s, typ)
	}
	storetest.Exec(t, s, `UPDATE events SET at = '2026-12-01T10:00:00Z'::timestamptz + (right(type, 1) || ' min')::interval`)
	storetest.Exec(t, s, `INSERT INTO event_deliveries (event_id, sink, state, attempts, last_error, next_at)
		SELECT id, 'mixed', CASE type WHEN 'a.1' THEN 'DELIVERED' WHEN 'a.2' THEN 'DELIVERED' WHEN 'a.3' THEN 'DEAD' ELSE 'PENDING' END, 1,
			CASE type WHEN 'a.3' THEN 'old error' WHEN 'a.4' THEN 'POST https://h: 503' ELSE '' END,
			now() + CASE type WHEN 'a.3' THEN interval '1 day' ELSE interval '0' END FROM events`)
	storetest.Exec(t, s, `INSERT INTO event_deliveries (event_id, sink) SELECT id, 'new' FROM events WHERE type = 'a.1'`)
	got, err := s.SinkStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := got["mixed"]
	if !m.Failing || m.Pending != 1 || m.Dead != 1 || m.LastError != "POST https://h: 503" || m.LastDelivered == nil || !m.LastDelivered.Equal(time.Date(2026, 12, 1, 10, 2, 0, 0, time.UTC)) {
		t.Errorf("mixed = %+v", m)
	}
	if n := got["new"]; n.Failing || n.Pending != 1 || n.Dead != 0 || n.LastError != "" || n.LastDelivered != nil {
		t.Errorf("new = %+v", n)
	}
	// A new event waits, and only an old one failed: it does not fail now.
	storetest.Exec(t, s, `UPDATE event_deliveries SET last_error = '' WHERE sink = 'mixed' AND state = 'PENDING'`)
	if got, err = s.SinkStats(ctx); err != nil || got["mixed"].Failing || got["mixed"].LastError != "old error" {
		t.Errorf("after an old failure = %+v, %v", got["mixed"], err)
	}
	if len(got) != 2 {
		t.Errorf("stats = %v", got)
	}
}
