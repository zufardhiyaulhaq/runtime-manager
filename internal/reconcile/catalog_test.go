package reconcile_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
)

// fakeCatalogSync counts the syncs of each catalog source and keeps the
// full flag of each.
type fakeCatalogSync struct {
	mu    sync.Mutex
	calls map[string]int
	fulls map[string][]bool
}

func (f *fakeCatalogSync) Sync(_ context.Context, name string, full bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[name]++
	if f.fulls == nil {
		f.fulls = map[string][]bool{}
	}
	f.fulls[name] = append(f.fulls[name], full)
	return nil
}

func (f *fakeCatalogSync) fullFlags(name string) []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bool(nil), f.fulls[name]...)
}

func (f *fakeCatalogSync) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

// randomName keeps the notifications of parallel test packages apart: the
// NOTIFY channel is shared by every schema of the database.
func randomName(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func TestSyncCoalesces(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: time.Hour})
	cs := &fakeCatalogSync{calls: map[string]int{}}
	hook, fast := randomName("hook-"), randomName("fast-")
	const gap = 500 * time.Millisecond
	e.deps.Catalog = cs
	e.deps.CatalogIntervals = map[string]time.Duration{hook: time.Hour, fast: 10 * time.Millisecond}
	e.deps.CatalogMinGap = gap
	m := reconcile.New(e.deps)
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { defer close(done); _ = m.Run(ctx) }()
	defer func() { cancel(); <-done }()

	// Each source syncs once when the leader starts.
	waitFor(t, 5*time.Second, "the first sync", func() bool { return cs.count(hook) == 1 })
	start := time.Now()
	notify := func(payload string) {
		if _, err := e.store.Pool().Exec(bg, `SELECT pg_notify('runtime_manager', $1)`, payload); err != nil {
			t.Fatal(err)
		}
	}
	// 5 triggers within the gap, and one for a source that is not
	// configured, merge into one sync at the end of the gap.
	notify("catalog-sync:" + randomName("unknown-"))
	for range 5 {
		notify("catalog-sync:" + hook)
	}
	time.Sleep(gap / 4)
	if n := cs.count(hook); n != 1 && time.Since(start) < gap {
		t.Fatalf("syncs = %d inside the gap, want 1", n)
	}
	waitFor(t, 5*time.Second, "the merged sync", func() bool { return cs.count(hook) == 2 })
	if d := time.Since(start); d < gap/2 {
		t.Errorf("merged sync ran %s after the triggers; it must wait for the gap", d)
	}
	time.Sleep(2 * gap)
	if n := cs.count(hook); n != 2 {
		t.Errorf("syncs = %d, want 2: 5 triggers in one gap are one sync", n)
	}

	// A trigger after the gap runs at once.
	before := time.Now()
	notify("catalog-sync:" + hook)
	waitFor(t, 5*time.Second, "a sync after the gap", func() bool { return cs.count(hook) == 3 })
	if d := time.Since(before); d > gap {
		t.Errorf("a trigger after the gap waited %s", d)
	}

	// The interval ticker is a trigger too, and the gap still holds.
	n := cs.count(fast)
	if el := time.Since(start) + gap; n < 2 || n > int(el/gap)+2 {
		t.Errorf("fast syncs = %d in %s with a %s gap", n, el, gap)
	}
}

// The first sync of each source in a leader term is a full read; the next
// ones in the term are not. A new term starts with a full read again.
func TestFirstSyncOfTermIsFull(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: time.Hour})
	cs := &fakeCatalogSync{calls: map[string]int{}}
	src := randomName("term-")
	e.deps.Catalog = cs
	e.deps.CatalogIntervals = map[string]time.Duration{src: time.Hour}
	e.deps.CatalogMinGap = 10 * time.Millisecond
	term := func(syncs int) {
		t.Helper()
		m := reconcile.New(e.deps)
		ctx, cancel := context.WithCancel(bg)
		done := make(chan struct{})
		go func() { defer close(done); _ = m.Run(ctx) }()
		defer func() { cancel(); <-done }()
		want := cs.count(src) + 1
		waitFor(t, 5*time.Second, "the first sync", func() bool { return cs.count(src) == want })
		for i := 1; i < syncs; i++ {
			time.Sleep(20 * time.Millisecond)
			if _, err := e.store.Pool().Exec(bg, `SELECT pg_notify('runtime_manager', $1)`, "catalog-sync:"+src); err != nil {
				t.Fatal(err)
			}
			want++
			waitFor(t, 5*time.Second, "a triggered sync", func() bool { return cs.count(src) == want })
		}
	}
	term(2)
	term(1)
	if got, want := cs.fullFlags(src), []bool{true, false, true}; !reflect.DeepEqual(got, want) {
		t.Errorf("full flags = %v, want %v", got, want)
	}
}
