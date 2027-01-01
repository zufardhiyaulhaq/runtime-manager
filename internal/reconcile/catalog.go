package reconcile

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// CatalogSyncer syncs catalog sources.
type CatalogSyncer interface {
	// Sync syncs one source. full is true until one sync of its loop works: the
	// source is read in full, not only the changes since the last revision, so
	// a change of its settings or of the parse rules is applied at once.
	Sync(ctx context.Context, name string, full bool) error
	// Loops returns the sources that must sync now, by name.
	Loops(ctx context.Context) (map[string]CatalogLoop, error)
}

// CatalogLoop is how a catalog source syncs. Key changes with each change of the
// source, and then its loop starts again.
type CatalogLoop = store.SyncLoop

// listRetry is the wait after a list of the loops that failed.
const listRetry = 5 * time.Second

// syncLoops runs one loop for each catalog source, or for each inventory, and
// follows the list of them.
type syncLoops struct {
	m    *Manager
	what string // for the log
	// list returns the loops that must run now, by name.
	list func(ctx context.Context) (map[string]store.SyncLoop, error)
	// one is the loop of one name. It runs until ctx ends.
	one func(ctx context.Context, name string, every time.Duration, trigger <-chan struct{})
	// payload is the notification of a changed list. triggerPrefix and a name is
	// the one that asks for a sync now; "" means that there is none.
	payload, triggerPrefix string

	changed chan struct{} // the list may have changed

	mu       sync.Mutex
	triggers map[string]chan struct{} // of each running loop
}

func (m *Manager) catalogLoops() *syncLoops {
	return &syncLoops{m: m, what: "catalog sources", list: m.d.Catalog.Loops, one: m.syncCatalog,
		payload: store.CatalogSourcesPayload, triggerPrefix: catalog.SyncPayloadPrefix,
		changed: make(chan struct{}, 1), triggers: map[string]chan struct{}{}}
}

func (m *Manager) inventoryLoops() *syncLoops {
	return &syncLoops{m: m, what: "inventories", list: m.d.Inventory.Loops, one: m.resyncInventory,
		payload: store.InventoriesPayload, changed: make(chan struct{}, 1), triggers: map[string]chan struct{}{}}
}

// notified handles a notification for these loops and reports whether it was one.
// A trigger for a source with no loop is dropped: a new loop starts with a sync.
func (l *syncLoops) notified(payload string) bool {
	if payload == l.payload {
		poke(l.changed)
		return true
	}
	name, ok := strings.CutPrefix(payload, l.triggerPrefix)
	if !ok || l.triggerPrefix == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if t, ok := l.triggers[name]; ok {
		poke(t)
	}
	return true
}

// poke sends to a channel of size 1; when one is already waiting, that is enough.
func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// run starts, restarts and stops loops until ctx ends, and then waits for them.
func (l *syncLoops) run(ctx context.Context) {
	type loop struct {
		store.SyncLoop
		cancel context.CancelFunc
	}
	running := map[string]loop{}
	// ended closes when the last loop of a name ended, also of a stopped one.
	ended := map[string]chan struct{}{}
	var wg sync.WaitGroup
	defer wg.Wait()

	stop := func(name string) {
		running[name].cancel()
		delete(running, name)
		l.mu.Lock()
		delete(l.triggers, name)
		l.mu.Unlock()
	}
	start := func(name string, c store.SyncLoop) {
		lctx, cancel := context.WithCancel(ctx)
		trigger, done, before := make(chan struct{}, 1), make(chan struct{}), ended[name]
		running[name], ended[name] = loop{c, cancel}, done
		l.mu.Lock()
		l.triggers[name] = trigger
		l.mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done)
			defer cancel()
			if before != nil {
				<-before // the old sync may still write
			}
			l.one(lctx, name, c.Every, trigger)
		}()
	}

	for {
		wait := l.m.d.ListEvery
		want, err := l.list(ctx)
		if err != nil {
			// Not an empty list: every loop goes on.
			if ctx.Err() == nil {
				l.m.d.Logger.Warn("reconciler: list the "+l.what, "err", err)
			}
			wait = min(wait, listRetry)
		} else {
			for name, r := range running {
				if want[name] != r.SyncLoop {
					stop(name)
				}
			}
			for name, c := range want {
				if _, ok := running[name]; !ok {
					start(name, c)
				}
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-l.changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// syncCatalog syncs one catalog source at the start (a full read, see
// CatalogSyncer), then on each tick of its interval and on each trigger,
// until ctx ends. Syncs of one source start
// at least CatalogMinGap apart: the triggers and ticks that come within the
// gap merge into one sync at its end. A failed sync is in the source's sync
// status; the next trigger or tick tries again.
func (m *Manager) syncCatalog(ctx context.Context, name string, every time.Duration, trigger <-chan struct{}) {
	if every <= 0 {
		every = 5 * time.Minute
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	var last time.Time // when the last sync started
	pending := true    // the first sync runs at the start
	// A sync that failed can have stored no error, so the next one is full too.
	full := true
	var wait *time.Timer
	defer func() {
		if wait != nil {
			wait.Stop()
		}
	}()
	for {
		if ctx.Err() != nil {
			return
		}
		if pending && wait == nil {
			d := m.d.CatalogMinGap - time.Since(last)
			if last.IsZero() || d <= 0 {
				pending = false
				last = time.Now()
				err := m.d.Catalog.Sync(ctx, name, full)
				if err == nil {
					full = false
				} else if ctx.Err() == nil {
					m.d.Logger.Warn("reconciler: catalog sync failed", "source", name, "err", err)
				}
				continue
			}
			wait = time.NewTimer(d)
		}
		var waitC <-chan time.Time
		if wait != nil {
			waitC = wait.C
		}
		select {
		case <-ctx.Done():
			return
		case <-trigger:
			pending = true
		case <-tick.C:
			pending = true
		case <-waitC:
			wait = nil
		}
	}
}
