package store_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract/contracttest"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// eventsOf reads every event of one type, oldest first.
func eventsOf(t *testing.T, s *store.Store, typ string) []store.Event {
	t.Helper()
	rows, err := s.Pool().Query(ctx, `SELECT id::text AS id, seq, type, subject_kind, subject_key, at, data FROM events WHERE type = $1 ORDER BY seq`, typ)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByName[store.Event])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// countEvents counts every event row.
func countEvents(t *testing.T, s *store.Store) int {
	t.Helper()
	var n int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// oneEvent asserts exactly one event of typ with the subject and data keys
// given, and no params or values key in data. It also checks the event, as the
// sinks get it, against api/adapters/events.yaml.
func oneEvent(t *testing.T, s *store.Store, typ, kind, key string, keys ...string) map[string]any {
	t.Helper()
	evs := eventsOf(t, s, typ)
	if len(evs) != 1 {
		t.Fatalf("%s events = %d, want 1", typ, len(evs))
	}
	e := evs[0]
	if e.SubjectKind != kind || e.SubjectKey != key {
		t.Errorf("%s subject = %s/%s, want %s/%s", typ, e.SubjectKind, e.SubjectKey, kind, key)
	}
	contracttest.CheckEvent(t, adapter.Event{ID: e.ID, Type: e.Type, Time: e.At, Subject: adapter.EventSubject{Kind: e.SubjectKind, Key: e.SubjectKey}, Data: e.Data})
	checkedEvents.Lock()
	checkedEvents.types[typ] = true
	checkedEvents.Unlock()
	var data map[string]any
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"params", "values"} {
		if _, ok := data[bad]; ok {
			t.Errorf("%s data has %q: %v", typ, bad, data)
		}
	}
	got := make([]string, 0, len(data))
	for k := range data {
		got = append(got, k)
	}
	sort.Strings(got)
	sort.Strings(keys)
	if strings.Join(got, ",") != strings.Join(keys, ",") {
		t.Errorf("%s data keys = %v, want %v", typ, got, keys)
	}
	return data
}

var opKeys = []string{"id", "kind", "cluster", "instance", "state", "message", "target_generation", "actor", "path"}

func createOp(t *testing.T, s *store.Store, state string) store.Operation {
	t.Helper()
	var op store.Operation
	mustTx(t, s, func(tx *store.Tx) (err error) {
		op, err = tx.CreateOperation(store.Operation{Kind: "install", Cluster: "c1", Instance: "i", Actor: "alice", State: state,
			TargetGeneration: 3, Params: json.RawMessage(`{"values":{"password":"x"}}`)})
		return err
	})
	return op
}

func seedHealthInstance(t *testing.T, s *store.Store) {
	t.Helper()
	seedLifecycleCluster(t, s, "c1")
	createAddon(t, s, "web")
	storetest.Exec(t, s, `INSERT INTO instances (cluster, instance, addon, namespace, version, "values") VALUES ('c1', 'web', 'web', 'web', '1.0.0', '{"password":"x"}')`)
}

func TestEventTriggers(t *testing.T) {
	t.Parallel()
	opCase := func(start, typ string, change func(t *testing.T, s *store.Store, op store.Operation)) func(t *testing.T) {
		return func(t *testing.T) {
			t.Parallel()
			s := storetest.New(t)
			seedLifecycleCluster(t, s, "c1")
			op := createOp(t, s, start)
			if change != nil {
				change(t, s, op)
			}
			data := oneEvent(t, s, typ, "operation", op.ID, opKeys...)
			if data["path"] != "/v1/operations/"+op.ID || data["actor"] != "alice" || data["state"] != strings.ToUpper(strings.TrimPrefix(typ, "operation.")) {
				t.Errorf("data = %v", data)
			}
		}
	}
	t.Run("operation.running on insert", opCase(store.OpRunning, "operation.running", nil))
	t.Run("operation.waiting_approval", opCase(store.OpWaitingApproval, "operation.waiting_approval", nil))
	t.Run("operation.running on approve", opCase(store.OpWaitingApproval, "operation.running", func(t *testing.T, s *store.Store, op store.Operation) {
		mustTx(t, s, func(tx *store.Tx) error { _, err := tx.StartWaitingOperation(op.ID, 4); return err })
	}))
	t.Run("operation.succeeded", opCase(store.OpRunning, "operation.succeeded", func(t *testing.T, s *store.Store, op store.Operation) {
		if err := s.FinishOperation(ctx, op.ID, store.OpSucceeded, "done"); err != nil {
			t.Fatal(err)
		}
	}))
	t.Run("operation.failed on reject", opCase(store.OpWaitingApproval, "operation.failed", func(t *testing.T, s *store.Store, op store.Operation) {
		if _, err := s.FinishWaitingOperation(ctx, op.ID, store.OpFailed, "rejected by bob"); err != nil {
			t.Fatal(err)
		}
		if m := oneEvent(t, s, "operation.failed", "operation", op.ID, opKeys...)["message"]; m != "rejected by bob" {
			t.Errorf("message = %v", m)
		}
	}))
	t.Run("operation.failed message is cut to 1000 characters", opCase(store.OpRunning, "operation.failed", func(t *testing.T, s *store.Store, op store.Operation) {
		// An ArgoCD error can carry a long answer text; the event keeps
		// only the first 1000 characters of it. The operation keeps all.
		long := strings.Repeat("é", 5000)
		if err := s.FinishOperation(ctx, op.ID, store.OpFailed, long); err != nil {
			t.Fatal(err)
		}
		m, _ := oneEvent(t, s, "operation.failed", "operation", op.ID, opKeys...)["message"].(string)
		if n := len([]rune(m)); n != 1000 || m != long[:len(m)] {
			t.Errorf("event message has %d characters, want the first 1000", n)
		}
		var full string
		if err := s.Pool().QueryRow(ctx, `SELECT message FROM operations WHERE id = $1`, op.ID).Scan(&full); err != nil || full != long {
			t.Errorf("operation message changed: %d characters, %v", len([]rune(full)), err)
		}
	}))
	t.Run("operation.superseded", opCase(store.OpRunning, "operation.superseded", func(t *testing.T, s *store.Store, op store.Operation) {
		mustTx(t, s, func(tx *store.Tx) error { return tx.SupersedeRunning("c1", "i") })
	}))
	t.Run("operation.cancelled", opCase(store.OpWaitingApproval, "operation.cancelled", func(t *testing.T, s *store.Store, op store.Operation) {
		if _, err := s.FinishWaitingOperation(ctx, op.ID, store.OpCancelled, "cancelled by bob"); err != nil {
			t.Fatal(err)
		}
	}))

	t.Run("cluster.onboarded", func(t *testing.T) {
		t.Parallel()
		s := storetest.New(t)
		storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
		mustTx(t, s, func(tx *store.Tx) error {
			_, err := tx.UpsertCluster(store.Cluster{Name: "c1", Labels: map[string]string{"env": "prod"}, ArgoCDInstance: "a1", AuthStrategy: "serviceaccount-token", State: store.ClusterOnboarding})
			return err
		})
		mustTx(t, s, func(tx *store.Tx) error { _, err := tx.SetClusterState("c1", store.ClusterReady); return err })
		data := oneEvent(t, s, "cluster.onboarded", "cluster", "c1", "name", "labels", "state", "origin", "path")
		if fmt.Sprint(data["labels"]) != "map[env:prod]" || data["state"] != "READY" || data["path"] != "/v1/clusters/c1" {
			t.Errorf("data = %v", data)
		}
	})
	t.Run("cluster.offboarded", func(t *testing.T) {
		t.Parallel()
		s := storetest.New(t)
		seedLifecycleCluster(t, s, "c1")
		mustTx(t, s, func(tx *store.Tx) error { _, err := tx.SetClusterState("c1", store.ClusterOffboarding); return err })
		mustTx(t, s, func(tx *store.Tx) error { _, err := tx.SetClusterState("c1", store.ClusterOffboarded); return err })
		oneEvent(t, s, "cluster.offboarded", "cluster", "c1", "name", "labels", "state", "origin", "path")
		if n := len(eventsOf(t, s, "cluster.onboarded")); n != 0 {
			t.Errorf("onboarded events = %d", n)
		}
	})
	t.Run("cluster.inventory_missing", func(t *testing.T) {
		t.Parallel()
		s := storetest.New(t)
		seedLifecycleCluster(t, s, "c1")
		storetest.Exec(t, s, `UPDATE clusters SET inventory_source = 'inv1' WHERE name = 'c1'`)
		if err := s.SetInventoryFlags(ctx, "c1", true, ""); err != nil {
			t.Fatal(err)
		}
		data := oneEvent(t, s, "cluster.inventory_missing", "cluster", "c1", "name", "inventory", "origin", "path")
		if data["inventory"] != "inv1" {
			t.Errorf("data = %v", data)
		}
	})
	t.Run("instance.health_changed", func(t *testing.T) {
		t.Parallel()
		s := storetest.New(t)
		seedHealthInstance(t, s)
		if err := s.SetInstanceStatus(ctx, "c1", "web", store.InstanceStatus{State: store.StateApplying, Health: "Progressing"}); err != nil {
			t.Fatal(err)
		}
		data := oneEvent(t, s, "instance.health_changed", "instance", "c1/web",
			"cluster", "instance", "health", "previous_health", "state", "generation", "path")
		if data["health"] != "Progressing" || data["previous_health"] != "" || data["path"] != "/v1/clusters/c1/instances/web" {
			t.Errorf("data = %v", data)
		}
	})
	t.Run("breaker.tripped and breaker.reset", func(t *testing.T) {
		t.Parallel()
		s := storetest.New(t)
		storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
		if err := s.TripDeleteBreaker(ctx, "a1", "11 deletes in a minute"); err != nil {
			t.Fatal(err)
		}
		data := oneEvent(t, s, "breaker.tripped", "argocd_instance", "a1", "argocd_instance", "message", "path")
		if data["message"] != "11 deletes in a minute" || data["path"] != "/v1/argocd-instances/a1" {
			t.Errorf("data = %v", data)
		}
		if _, err := s.ResetDeleteBreaker(ctx, "a1"); err != nil {
			t.Fatal(err)
		}
		oneEvent(t, s, "breaker.reset", "argocd_instance", "a1", "argocd_instance", "message", "path")
	})
	t.Run("orphan.found", func(t *testing.T) {
		t.Parallel()
		s := storetest.New(t)
		storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
		if err := s.ReplaceOrphans(ctx, "a1", "c1", []store.Orphan{{Project: "addons-c1", Name: "c1-old"}}); err != nil {
			t.Fatal(err)
		}
		data := oneEvent(t, s, "orphan.found", "orphan", "a1/addons-c1/c1-old", "argocd_instance", "cluster", "project", "name", "path")
		if data["path"] != "/v1/orphans?cluster=c1" {
			t.Errorf("data = %v", data)
		}
	})
}

func TestNoEventWithoutStateChange(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	seedHealthInstance(t, s)
	op := createOp(t, s, store.OpRunning)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	if err := s.SetInstanceStatus(ctx, "c1", "web", store.InstanceStatus{State: store.StateApplying, Health: "Healthy"}); err != nil {
		t.Fatal(err)
	}
	if err := s.TripDeleteBreaker(ctx, "a1", "first"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInventoryFlags(ctx, "c1", true, ""); err != nil {
		t.Fatal(err)
	}
	before := countEvents(t, s)

	// Same health, other fields change.
	if err := s.SetInstanceStatus(ctx, "c1", "web", store.InstanceStatus{State: store.StateReady, Health: "Healthy", ObservedGeneration: 1}); err != nil {
		t.Fatal(err)
	}
	// Same state, other fields change; and a SET of state to itself.
	if err := s.SetOperationMessage(ctx, op.ID, "still going"); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, s, `UPDATE operations SET state = state`)
	mustTx(t, s, func(tx *store.Tx) error { _, err := tx.SetClusterState("c1", store.ClusterReady); return err })
	// The breaker trips again while tripped; the flag is set again.
	if err := s.TripDeleteBreaker(ctx, "a1", "second"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInventoryFlags(ctx, "c1", true, "a note"); err != nil {
		t.Fatal(err)
	}
	// The flag clears: no event for that direction.
	if err := s.SetInventoryFlags(ctx, "c1", false, ""); err != nil {
		t.Fatal(err)
	}
	if after := countEvents(t, s); after != before {
		t.Errorf("events = %d, want %d", after, before)
	}
}

func TestOrphanUpsertEventsOnlyNew(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	apps := []store.Orphan{{Project: "addons-c1", Name: "c1-old"}}
	for i := 0; i < 2; i++ {
		if err := s.ReplaceOrphans(ctx, "a1", "c1", apps); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(eventsOf(t, s, "orphan.found")); n != 1 {
		t.Errorf("orphan.found after 2 scans = %d, want 1", n)
	}
	apps = append(apps, store.Orphan{Project: "addons-c1", Name: "c1-new"})
	if err := s.ReplaceOrphans(ctx, "a1", "c1", apps); err != nil {
		t.Fatal(err)
	}
	if n := len(eventsOf(t, s, "orphan.found")); n != 2 {
		t.Errorf("orphan.found after a new app = %d, want 2", n)
	}
}

func addEvent(t *testing.T, s *store.Store, typ string) {
	t.Helper()
	mustTx(t, s, func(tx *store.Tx) error {
		return tx.Event(typ, "catalog_source", "main", map[string]any{"name": "main"})
	})
}

// deliveries maps each event type to its sinks, sorted.
func deliveries(t *testing.T, s *store.Store) map[string][]string {
	t.Helper()
	rows, err := s.Pool().Query(ctx, `SELECT e.type, d.sink FROM event_deliveries d JOIN events e ON e.id = d.event_id ORDER BY e.type, d.sink`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var typ, sink string
		if err := rows.Scan(&typ, &sink); err != nil {
			t.Fatal(err)
		}
		out[typ] = append(out[typ], sink)
	}
	return out
}

func TestTxEventWritesRow(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	mustTx(t, s, func(tx *store.Tx) error {
		return tx.Event("catalog.synced", "catalog_source", "main", map[string]any{"revision": "r1", "addons": []string{"web"}})
	})
	data := oneEvent(t, s, "catalog.synced", "catalog_source", "main", "revision", "addons")
	if data["revision"] != "r1" {
		t.Errorf("data = %v", data)
	}
}

func TestFanOutNoSkipOnLateCommit(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	sinks := []store.SinkFilter{{Name: "s1"}}
	inserted, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.InTx(ctx, func(tx *store.Tx) error {
			if err := tx.Event("test.a", "test", "a", nil); err != nil {
				return err
			}
			close(inserted)
			<-release
			return nil
		})
	}()
	select {
	case <-inserted:
	case err := <-done:
		t.Fatalf("tx A ended early: %v", err)
	}
	addEvent(t, s, "test.b") // a higher seq, committed first
	n, err := s.FanOut(ctx, sinks)
	if err != nil || n != 1 {
		t.Fatalf("first fan-out = %d, %v; want 1", n, err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	n, err = s.FanOut(ctx, sinks)
	if err != nil || n != 1 {
		t.Fatalf("second fan-out = %d, %v; want 1", n, err)
	}
	got := deliveries(t, s)
	if len(got["test.a"]) != 1 || len(got["test.b"]) != 1 {
		t.Errorf("deliveries = %v", got)
	}
	if n, _ := s.FanOut(ctx, sinks); n != 0 {
		t.Errorf("third fan-out = %d, want 0", n)
	}
}

func TestFanOutFiltersByPrefix(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	for _, typ := range []string{"operation.running", "cluster.onboarded", "cluster.offboarded"} {
		addEvent(t, s, typ)
	}
	sinks := []store.SinkFilter{
		{Name: "all"},
		{Name: "ops", Types: []string{"operation."}},
		{Name: "onb", Types: []string{"cluster.onboarded", "breaker."}},
		{Name: "none", Types: []string{"catalog."}},
	}
	if n, err := s.FanOut(ctx, sinks); err != nil || n != 3 {
		t.Fatalf("fan-out = %d, %v", n, err)
	}
	got := deliveries(t, s)
	want := map[string]string{"operation.running": "all,ops", "cluster.onboarded": "all,onb", "cluster.offboarded": "all"}
	for typ, w := range want {
		if g := strings.Join(got[typ], ","); g != w {
			t.Errorf("%s sinks = %q, want %q", typ, g, w)
		}
	}
	// A sink added later gets only new events.
	sinks = append(sinks, store.SinkFilter{Name: "late"})
	if n, err := s.FanOut(ctx, sinks); err != nil || n != 0 {
		t.Fatalf("second fan-out = %d, %v", n, err)
	}
	if g := deliveries(t, s)["cluster.offboarded"]; strings.Join(g, ",") != "all" {
		t.Errorf("late sink got an old event: %v", g)
	}
}

func TestDeliveryLifecycle(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	addEvent(t, s, "catalog.synced")
	if _, err := s.FanOut(ctx, []store.SinkFilter{{Name: "s1"}, {Name: "s2"}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	due, err := s.DueDeliveries(ctx, now, 10)
	if err != nil || len(due) != 2 {
		t.Fatalf("due = %v, %v", due, err)
	}
	d := due[0]
	if d.Event.Type != "catalog.synced" || d.Event.SubjectKey != "main" || d.Event.ID != d.EventID || d.Event.Seq == 0 || string(d.Event.Data) == "" {
		t.Errorf("delivery = %+v", d)
	}
	if c, err := s.DeliveryCounts(ctx); err != nil || c["s1"] != 1 || c["s2"] != 1 {
		t.Errorf("counts = %v, %v", c, err)
	}

	// s1 fails: not due before next_at, due after it with one attempt.
	if err := s.MarkFailed(ctx, d.EventID, "s1", "POST https://hook.example.com: 500", now.Add(time.Minute), false); err != nil {
		t.Fatal(err)
	}
	dueSinks := func(at time.Time) string {
		t.Helper()
		due, err := s.DueDeliveries(ctx, at, 10)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, d := range due {
			names = append(names, d.Sink)
		}
		sort.Strings(names)
		return strings.Join(names, ",")
	}
	if got := dueSinks(now); got != "s2" {
		t.Errorf("due now = %q, want s2", got)
	}
	later := now.Add(2 * time.Minute)
	due, _ = s.DueDeliveries(ctx, later, 10)
	for _, x := range due {
		if x.Sink == "s1" && x.Attempts != 1 {
			t.Errorf("s1 attempts = %d, want 1", x.Attempts)
		}
	}
	if got := dueSinks(later); got != "s1,s2" {
		t.Errorf("due later = %q", got)
	}

	// s2 is delivered; s1 goes dead. Neither is due again.
	if err := s.MarkDelivered(ctx, d.EventID, "s2"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkFailed(ctx, d.EventID, "s1", "POST https://hook.example.com: 500", later, true); err != nil {
		t.Fatal(err)
	}
	if got := dueSinks(later.Add(48 * time.Hour)); got != "" {
		t.Errorf("due after delivered and dead = %q", got)
	}
	if c, err := s.DeliveryCounts(ctx); err != nil || c["s1"] != 0 || c["s2"] != 0 {
		t.Errorf("counts = %v, %v", c, err)
	}

	// The limit caps the batch; a removed sink's deliveries go.
	addEvent(t, s, "catalog.synced")
	addEvent(t, s, "catalog.synced")
	if _, err := s.FanOut(ctx, []store.SinkFilter{{Name: "s1"}, {Name: "s2"}}); err != nil {
		t.Fatal(err)
	}
	// The limit is per sink: 2 events x 2 sinks with limit 1 gives one row
	// per sink.
	if due, _ := s.DueDeliveries(ctx, later, 1); len(due) != 2 || due[0].Sink == due[1].Sink {
		t.Errorf("limited due = %+v, want one row for each of s1 and s2", due)
	}
	if err := s.DropDeliveriesExcept(ctx, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	if got := dueSinks(later); got != "s1,s1" {
		t.Errorf("due after drop = %q", got)
	}
	if err := s.DropDeliveriesExcept(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if got := dueSinks(later); got != "" {
		t.Errorf("due after dropping all = %q", got)
	}
}

func TestPurgeKeepsPending(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	for _, typ := range []string{"old.delivered", "old.pending", "old.nosink", "new.delivered"} {
		addEvent(t, s, typ)
	}
	filter := []store.SinkFilter{{Name: "s1", Types: []string{"old.delivered", "old.pending", "new."}}}
	if _, err := s.FanOut(ctx, filter); err != nil {
		t.Fatal(err)
	}
	addEvent(t, s, "old.unfanned")
	storetest.Exec(t, s, `UPDATE events SET at = now() - interval '8 days' WHERE type LIKE 'old.%'`)
	storetest.Exec(t, s, `UPDATE event_deliveries d SET state = 'DELIVERED' FROM events e WHERE e.id = d.event_id AND e.type IN ('old.delivered', 'new.delivered')`)

	n, err := s.PurgeEvents(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("purged = %d, %v; want 2", n, err)
	}
	for typ, want := range map[string]int{"old.delivered": 0, "old.nosink": 0, "old.pending": 1, "old.unfanned": 1, "new.delivered": 1} {
		if got := len(eventsOf(t, s, typ)); got != want {
			t.Errorf("%s rows = %d, want %d", typ, got, want)
		}
	}
	if got := deliveries(t, s); len(got["old.delivered"]) != 0 || len(got["old.pending"]) != 1 {
		t.Errorf("deliveries = %v", got)
	}
}

func TestClusterInventoryColumns(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	upsert := func(inv string) store.Cluster {
		t.Helper()
		var c store.Cluster
		mustTx(t, s, func(tx *store.Tx) (err error) {
			c, err = tx.UpsertCluster(store.Cluster{Name: "c1", Labels: map[string]string{"env": "dev"}, ArgoCDInstance: "a1", AuthStrategy: "serviceaccount-token",
				InventorySource: inv, Endpoint: adapter.Endpoint{Server: "https://c1.example.com"}})
			return err
		})
		return c
	}
	if c := upsert("inv1"); c.InventorySource != "inv1" {
		t.Errorf("insert inventory = %q", c.InventorySource)
	}
	c := upsert("inv2")
	if c.InventorySource != "inv2" {
		t.Errorf("upsert on conflict inventory = %q, want inv2", c.InventorySource)
	}
	// A new spec from onboarding clears what an inventory said about the old one.
	if err := s.SetInventoryFlags(ctx, "c1", true, "a note"); err != nil {
		t.Fatal(err)
	}
	c = upsert("inv2")
	if c.InventoryMissing || c.InventoryNote != "" {
		t.Errorf("flags after upsert = %v %q, want cleared", c.InventoryMissing, c.InventoryNote)
	}
	b, _ := json.Marshal(c)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["inventory"] != "inv2" || m["inventory_missing"] != false || m["inventory_note"] != "" {
		t.Errorf("cluster JSON = %s", b)
	}

	set := func(labels map[string]string) bool {
		t.Helper()
		var changed bool
		mustTx(t, s, func(tx *store.Tx) (err error) {
			changed, err = tx.SetClusterInventoryData("c1", labels)
			return err
		})
		return changed
	}
	if !set(map[string]string{"tier": "1"}) {
		t.Error("first write not changed")
	}
	c1, _ := s.GetCluster(ctx, "c1")
	if c1.RV != c.RV+1 || c1.Labels["tier"] != "1" {
		t.Errorf("after change: rv %d (was %d), %+v", c1.RV, c.RV, c1)
	}
	if set(map[string]string{"tier": "1"}) {
		t.Error("same data reported changed")
	}
	if c2, _ := s.GetCluster(ctx, "c1"); c2.RV != c1.RV {
		t.Errorf("rv bumped without a change: %d -> %d", c1.RV, c2.RV)
	}
	if !set(map[string]string{"tier": "2"}) {
		t.Error("a changed label is not reported")
	}
	err := s.InTx(ctx, func(tx *store.Tx) error { _, err := tx.SetClusterInventoryData("nope", nil); return err })
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown cluster err = %v", err)
	}

	c3, _ := s.GetCluster(ctx, "c1")
	if err := s.SetInventoryFlags(ctx, "c1", true, "inventory reports endpoint https://x.example.com"); err != nil {
		t.Fatal(err)
	}
	c4, _ := s.GetCluster(ctx, "c1")
	if !c4.InventoryMissing || !strings.HasPrefix(c4.InventoryNote, "inventory reports") || c4.RV != c3.RV {
		t.Errorf("after flags: %+v (rv was %d)", c4, c3.RV)
	}
}

func TestSyncStatusRoundTrip(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	t1 := time.Now().UTC().Truncate(time.Second)
	if err := s.PutSyncStatus(ctx, store.SyncStatus{Kind: store.SyncCatalog, Name: "main", Revision: "abc", LastAttemptAt: &t1, LastSuccessAt: &t1,
		Errors: map[string]string{"web": "versions/1.yaml: unknown field"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSyncStatus(ctx, store.SyncStatus{Kind: store.SyncInventory, Name: "inv1", LastAttemptAt: &t1}); err != nil {
		t.Fatal(err)
	}
	// A failed attempt: no new revision, no new success.
	t2 := t1.Add(time.Minute)
	if err := s.PutSyncStatus(ctx, store.SyncStatus{Kind: store.SyncCatalog, Name: "main", Error: "fetch: 401", LastAttemptAt: &t2}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListSyncStatus(ctx, store.SyncCatalog)
	if err != nil || len(got) != 1 {
		t.Fatalf("list = %v, %v", got, err)
	}
	g := got[0]
	if g.Name != "main" || g.Revision != "abc" || g.Error != "fetch: 401" || len(g.Errors) != 0 ||
		g.LastAttemptAt == nil || !g.LastAttemptAt.Equal(t2) || g.LastSuccessAt == nil || !g.LastSuccessAt.Equal(t1) {
		t.Errorf("status = %+v", g)
	}
	inv, _ := s.ListSyncStatus(ctx, store.SyncInventory)
	if len(inv) != 1 || inv[0].Errors == nil || inv[0].LastSuccessAt != nil {
		t.Errorf("inventory status = %+v", inv)
	}
	if err := s.PutSyncStatus(ctx, store.SyncStatus{Kind: "other", Name: "x"}); err == nil {
		t.Error("unknown kind accepted")
	}
}

// TestDueDeliveriesLimitIsPerSink: a sink with more old due rows than the
// limit does not push another sink's newer rows out of the batch.
func TestDueDeliveriesLimitIsPerSink(t *testing.T) {
	s := storetest.New(t)
	for i := 0; i < 5; i++ {
		addEvent(t, s, "a.x")
	}
	if _, err := s.FanOut(ctx, []store.SinkFilter{{Name: "a", Types: []string{"a."}}}); err != nil {
		t.Fatal(err)
	}
	// b's rows come later, with a later next_at.
	addEvent(t, s, "b.x")
	addEvent(t, s, "b.x")
	if _, err := s.FanOut(ctx, []store.SinkFilter{{Name: "b", Types: []string{"b."}}}); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, s, `UPDATE event_deliveries SET next_at = now() - interval '1 hour' WHERE sink = 'a'`)
	due, err := s.DueDeliveries(ctx, time.Now().Add(time.Minute), 3)
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	var lastSeq int64
	for i, d := range due {
		n[d.Sink]++
		if d.Sink == "a" {
			if i > 0 && d.Event.Seq < lastSeq {
				t.Errorf("sink a rows are not oldest first")
			}
			lastSeq = d.Event.Seq
		}
	}
	if n["a"] != 3 || n["b"] != 2 {
		t.Errorf("due per sink = %v, want a 3 (the limit) and b 2", n)
	}
	if due[0].Sink != "a" {
		t.Errorf("first row is sink %q, want a (the oldest next_at)", due[0].Sink)
	}
}
