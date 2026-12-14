package store_test

import (
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// An Operation that runs during the upgrade starts with no active time, whatever
// its age. The same for one that an older build writes on the new schema: such a
// build can still be the leader during a rollout, although its /readyz answers 503.
func TestMigrate0009RunningOperation(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t)
	migrateTo(t, s, 8)
	const insert = `INSERT INTO operations (kind, cluster, instance, state, started_at, created_at) VALUES ('install', 'c1', $1, 'RUNNING', now() - interval '3 hours', now() - interval '3 hours')`
	storetest.Exec(t, s, insert, "before")
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, s, insert, "older-build")
	now := time.Now()
	for _, name := range []string{"before", "older-build"} {
		op, err := s.RunningOperation(ctx, "c1", name)
		if err != nil || op == nil {
			t.Fatalf("%s: %v %v", name, op, err)
		}
		for n, want := range []time.Duration{0, time.Minute} {
			got, err := s.ProgressOperation(ctx, op.ID, "m", now.Add(time.Duration(n)*time.Minute), 2*time.Minute, false)
			if err != nil || got != want {
				t.Errorf("%s: active time of call %d = %s, %v, want %s", name, n, got, err, want)
			}
		}
	}
}

func TestProgressOperation(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	var op store.Operation
	if err := s.InTx(ctx, func(tx *store.Tx) (err error) {
		op, err = tx.CreateOperation(store.Operation{Kind: "install", Cluster: "c1", Instance: "a", State: store.OpWaitingApproval})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	step := func(after time.Duration, msg string, reset bool, want time.Duration) {
		t.Helper()
		at = at.Add(after)
		if got, err := s.ProgressOperation(ctx, op.ID, msg, at, 2*time.Minute, reset); err != nil || got != want {
			t.Errorf("active time = %s, %v, want %s", got, err, want)
		}
	}
	// The wait for an approval is no active time, and an approved Operation
	// starts at 0.
	step(0, "waiting", false, 0)
	if err := s.InTx(ctx, func(tx *store.Tx) error { _, err := tx.StartWaitingOperation(op.ID, 1); return err }); err != nil {
		t.Fatal(err)
	}
	step(time.Hour, "one", false, 0)
	step(1500*time.Millisecond, "two", false, 1500*time.Millisecond)
	step(5*time.Hour, "two", false, 2*time.Minute+1500*time.Millisecond) // an outage
	step(-time.Hour, "two", false, 2*time.Minute+1500*time.Millisecond)  // the clock went back
	before, err := s.GetOperation(ctx, op.ID)
	if err != nil || before.Message != "two" {
		t.Errorf("operation = %+v, %v", before, err)
	}
	step(time.Second, "two", true, 0)
	step(time.Second, "two", false, time.Second)
	if after, _ := s.GetOperation(ctx, op.ID); !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Error("updated_at moved although nothing that the API shows changed")
	}
	if err := s.FinishOperation(ctx, op.ID, store.OpSucceeded, "done"); err != nil {
		t.Fatal(err)
	}
	step(time.Minute, "late", false, 0)
	if o, _ := s.GetOperation(ctx, op.ID); o.Message != "done" {
		t.Errorf("message of an ended operation = %q", o.Message)
	}
	if _, err := s.ProgressOperation(ctx, "nope", "m", at, time.Minute, false); err != nil {
		t.Errorf("a malformed id: %v", err)
	}
}
