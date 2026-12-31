package reconcile_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"maps"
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
	// loops is the answer of Loops, or listErr.
	loops   map[string]reconcile.CatalogLoop
	listErr error
	lists   int
	// slow, when set, holds a sync until the channel closes, even after its ctx
	// ended. active and most count the syncs of a name that run at one time.
	slow         chan struct{}
	active, most map[string]int
	fail         int // this many syncs fail first
}

func every(d time.Duration, names ...string) map[string]reconcile.CatalogLoop {
	out := map[string]reconcile.CatalogLoop{}
	for _, n := range names {
		out[n] = reconcile.CatalogLoop{Every: d, Key: "config"}
	}
	return out
}

func (f *fakeCatalogSync) Loops(context.Context) (map[string]reconcile.CatalogLoop, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	return maps.Clone(f.loops), f.listErr
}

func (f *fakeCatalogSync) set(loops map[string]reconcile.CatalogLoop, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loops, f.listErr = loops, err
}

func (f *fakeCatalogSync) listed() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists
}

func (f *fakeCatalogSync) Sync(_ context.Context, name string, full bool) error {
	f.mu.Lock()
	if f.active == nil {
		f.active, f.most = map[string]int{}, map[string]int{}
	}
	f.active[name]++
	f.most[name] = max(f.most[name], f.active[name])
	slow := f.slow
	f.mu.Unlock()
	if slow != nil {
		<-slow
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active[name]--
	defer func() { f.fail-- }()
	f.calls[name]++
	if f.fulls == nil {
		f.fulls = map[string][]bool{}
	}
	f.fulls[name] = append(f.fulls[name], full)
	if f.fail > 0 {
		return errors.New("the database is away")
	}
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
	hook, fast := randomName("hook-"), randomName("fast-")
	cs := &fakeCatalogSync{calls: map[string]int{}, loops: map[string]reconcile.CatalogLoop{hook: {Every: time.Hour}, fast: {Every: 10 * time.Millisecond}}}
	const gap = 500 * time.Millisecond
	e.deps.Catalog = cs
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
	src := randomName("term-")
	cs := &fakeCatalogSync{calls: map[string]int{}, loops: every(time.Hour, src)}
	e.deps.Catalog = cs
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

// lead runs a leader with cs and returns a func that sends a notification.
func leadCatalog(t *testing.T, cs *fakeCatalogSync, listEvery time.Duration) func(payload string) {
	t.Helper()
	e := newEnv(t, config.Reconcile{Interval: time.Hour})
	e.deps.Catalog, e.deps.CatalogMinGap, e.deps.CatalogListEvery = cs, time.Millisecond, listEvery
	m := reconcile.New(e.deps)
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { defer close(done); _ = m.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return func(payload string) {
		t.Helper()
		if _, err := e.store.Pool().Exec(bg, `SELECT pg_notify('runtime_manager', $1)`, payload); err != nil {
			t.Fatal(err)
		}
	}
}

// The leader follows the list of sources with no restart.
func TestCatalogLoopsFollowTheList(t *testing.T) {
	a, b := randomName("a-"), randomName("b-")
	cs := &fakeCatalogSync{calls: map[string]int{}, loops: every(time.Hour, a)}
	notify := leadCatalog(t, cs, time.Hour)
	waitFor(t, 5*time.Second, "the first sync of a", func() bool { return cs.count(a) == 1 })

	// A new source: its loop starts, and a is left alone.
	cs.set(every(time.Hour, a, b), nil)
	notify("catalog-sources")
	waitFor(t, 5*time.Second, "the first sync of b", func() bool { return cs.count(b) == 1 })
	notify("catalog-sync:" + b)
	waitFor(t, 5*time.Second, "a triggered sync of the new source", func() bool { return cs.count(b) == 2 })

	// A changed one starts again, with a full read. Its trigger still works.
	l := every(time.Hour, a, b)
	l[b] = reconcile.CatalogLoop{Every: time.Hour, Key: "2/later"}
	cs.set(l, nil)
	notify("catalog-sources")
	waitFor(t, 5*time.Second, "a sync of the changed source", func() bool { return cs.count(b) == 3 })
	notify("catalog-sync:" + b)
	waitFor(t, 5*time.Second, "a trigger of the changed source", func() bool { return cs.count(b) == 4 })
	if got, want := cs.fullFlags(b), []bool{true, false, true, false}; !reflect.DeepEqual(got, want) {
		t.Errorf("full flags of b = %v, want %v", got, want)
	}

	// A source that is gone: no more syncs.
	cs.set(every(time.Hour, a), nil)
	n := cs.listed()
	notify("catalog-sources")
	waitFor(t, 5*time.Second, "the list", func() bool { return cs.listed() > n })
	time.Sleep(50 * time.Millisecond)
	notify("catalog-sync:" + b)
	notify("catalog-sync:" + a)
	waitFor(t, 5*time.Second, "a sync of a", func() bool { return cs.count(a) == 2 })
	if n := cs.count(b); n != 4 {
		t.Errorf("syncs of a source that is gone = %d, want 4", n)
	}
}

func TestCatalogLoopsFindALostNotification(t *testing.T) {
	a := randomName("a-")
	cs := &fakeCatalogSync{calls: map[string]int{}}
	leadCatalog(t, cs, 20*time.Millisecond)
	waitFor(t, 5*time.Second, "the first list", func() bool { return cs.listed() > 0 })
	cs.set(every(time.Hour, a), nil)
	waitFor(t, 5*time.Second, "a sync with no notification", func() bool { return cs.count(a) == 1 })
}

// A list that fails is not an empty list: every loop goes on.
func TestCatalogLoopsSurviveAnError(t *testing.T) {
	a := randomName("a-")
	cs := &fakeCatalogSync{calls: map[string]int{}, loops: every(time.Hour, a)}
	notify := leadCatalog(t, cs, 20*time.Millisecond)
	waitFor(t, 5*time.Second, "the first sync", func() bool { return cs.count(a) == 1 })
	cs.set(nil, errors.New("the database is down"))
	n := cs.listed()
	waitFor(t, 5*time.Second, "a failed list", func() bool { return cs.listed() > n+1 })
	notify("catalog-sync:" + a)
	waitFor(t, 5*time.Second, "a sync after the failed list", func() bool { return cs.count(a) == 2 })
}

// A changed source waits for the end of its old sync: 2 syncs of one name at a
// time could write the addons of both.
func TestCatalogLoopWaitsForTheOldOne(t *testing.T) {
	a, b := randomName("a-"), randomName("b-")
	slow := make(chan struct{})
	cs := &fakeCatalogSync{calls: map[string]int{}, loops: every(time.Hour, a), slow: slow}
	notify := leadCatalog(t, cs, time.Hour)
	active := func(name string) int { cs.mu.Lock(); defer cs.mu.Unlock(); return cs.active[name] }
	waitFor(t, 5*time.Second, "a sync that hangs", func() bool { return active(a) == 1 })
	for _, key := range []string{"2", "3"} {
		l := every(time.Hour, a, b)
		l[a] = reconcile.CatalogLoop{Every: time.Hour, Key: key}
		n := cs.listed()
		cs.set(l, nil)
		notify("catalog-sources")
		waitFor(t, 5*time.Second, "the list", func() bool { return cs.listed() > n })
	}
	// Another source does not wait for it.
	waitFor(t, 5*time.Second, "a sync of another source", func() bool { return active(b) == 1 })
	close(slow)
	waitFor(t, 5*time.Second, "the sync of the new loop", func() bool { return cs.count(a) == 2 })
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.most[a] != 1 {
		t.Errorf("syncs of one source at one time = %d, want 1", cs.most[a])
	}
}

// Until one sync of a loop works, the next one is full too. Otherwise a short
// database error during the first sync after an edit loses the edit: the source
// answers "nothing changed" from then on.
func TestCatalogFullUntilItWorks(t *testing.T) {
	a := randomName("a-")
	cs := &fakeCatalogSync{calls: map[string]int{}, loops: every(time.Hour, a), fail: 2}
	notify := leadCatalog(t, cs, time.Hour)
	for n := 1; n <= 4; n++ {
		waitFor(t, 5*time.Second, "a sync", func() bool { return cs.count(a) == n })
		time.Sleep(5 * time.Millisecond)
		notify("catalog-sync:" + a)
	}
	if got, want := cs.fullFlags(a)[:4], []bool{true, true, true, false}; !reflect.DeepEqual(got, want) {
		t.Errorf("full flags = %v, want %v", got, want)
	}
}
