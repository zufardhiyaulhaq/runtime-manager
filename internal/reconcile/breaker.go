package reconcile

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// ErrBreakerTripped is a cascade delete that the delete breaker did not send.
// It is about the deletes of one ArgoCD instance, not the whole worker: the
// caller shows breakerMessage on its Operation and goes on with the pass.
var ErrBreakerTripped = errors.New("delete breaker tripped")

// errWaitForSlot is a cascade delete of an offboard that waits for its turn: the
// offboard sent all that it may send in one minute. Nothing tripped, and the next
// passes send the rest.
var errWaitForSlot = errors.New("waiting for a free slot of the delete breaker")

// breakerWindow is how far back the breaker counts cascade deletes.
const breakerWindow = time.Minute

// breaker is the leader's memory of the cascade deletes of one ArgoCD
// instance. The trip itself lives on the argocd_instances row, so a new
// leader still sees it; only the window starts empty.
//
// Clusters are worked on in parallel, so mu is held from the read of the row to
// the decision, and to the write of a trip. With an older answer of the row, a
// trip by another goroutine would look like a reset and empty the window.
// Nothing asks for mu while it holds a database connection.
type breaker struct {
	mu sync.Mutex
	// recent holds each Application with a cascade delete in the window,
	// keyed by "<namespace>/<name>".
	recent map[string]sentDelete
	// tripped is the row's state at the last read; at is its trip time
	// (zero when this leader tripped it and has not read the row since).
	tripped bool
	at      time.Time
}

// source is where a delete comes from: the cluster, and if its offboard sends it.
type source struct {
	cluster  string
	offboard bool
}

// sentDelete is one cascade delete in the window.
type sentDelete struct {
	at   time.Time
	from source
}

func breakerMessage(argocdName string) string {
	return fmt.Sprintf("delete breaker tripped on ArgoCD instance %s; an admin must reset it", argocdName)
}

// breakerOf returns the breaker of an instance.
func (m *Manager) breakerOf(argocdName string) *breaker {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.breakers[argocdName]
	if !ok {
		b = &breaker{recent: map[string]sentDelete{}}
		m.breakers[argocdName] = b
	}
	return b
}

// syncBreaker reads the trip state from the instance row, sets the gauge and
// reports whether the breaker is tripped. The API resets the row, maybe in
// another process, so the leader learns of a reset here: when the row goes
// from tripped to not tripped, or its trip time changes, the window is
// emptied. A missing row is not tripped and changes nothing in memory.
func (m *Manager) syncBreaker(ctx context.Context, argocdName string) (bool, error) {
	b := m.breakerOf(argocdName)
	b.mu.Lock()
	defer b.mu.Unlock()
	return m.readBreaker(ctx, b, argocdName)
}

// readBreaker is syncBreaker with b.mu held.
func (m *Manager) readBreaker(ctx context.Context, b *breaker, argocdName string) (bool, error) {
	row, err := m.d.Store.GetArgoCDInstance(ctx, argocdName)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tripped := row.DeleteBreakerTrippedAt != nil
	switch {
	case !tripped && b.tripped:
		clear(b.recent)
		b.tripped, b.at = false, time.Time{}
	case tripped:
		if b.tripped && !b.at.IsZero() && !b.at.Equal(*row.DeleteBreakerTrippedAt) {
			clear(b.recent) // reset and tripped again since the last read
		}
		b.tripped, b.at = true, *row.DeleteBreakerTrippedAt
	}
	m.setBreakerGauge(argocdName, tripped)
	return tripped, nil
}

func (m *Manager) setBreakerGauge(argocdName string, tripped bool) {
	if m.d.Metrics == nil {
		return
	}
	v := 0.0
	if tripped {
		v = 1
	}
	m.d.Metrics.DeleteBreakerTripped.WithLabelValues(argocdName).Set(v)
}

// deleteApp sends one Application delete. Every Application delete of the
// reconciler goes through it.
//
// A non-cascade delete leaves every object on the cluster, so it is always
// sent. A cascade delete is refused with ErrBreakerTripped while the row of
// the instance is tripped. Otherwise it counts the cascade deletes of the last
// 60 s; when MaxCascadeDeletesPerMinute are already there, it trips the
// breaker on the row and sends nothing. An Application counts once in the
// window: sending its delete again (it is still being deleted) adds nothing.
//
// An offboard removes one cluster on purpose, so it does not trip the breaker
// alone: it waits with errWaitForSlot (see takeSlot). Deletes on more than one
// cluster, or of many separate uninstalls, still trip it.
func (m *Manager) deleteApp(ctx context.Context, c *argocd.Client, argocdName string, from source, name, appNS, project string, cascade bool) error {
	if !cascade {
		err := c.DeleteApplication(ctx, name, appNS, project, false)
		m.countDelete(argocdName, false, err)
		return err
	}
	key, now := appNS+"/"+name, m.d.Now()
	b := m.breakerOf(argocdName)
	again, err := m.takeSlot(ctx, b, argocdName, from, name, key, now)
	if err != nil {
		return err
	}
	err = c.DeleteApplication(ctx, name, appNS, project, true)
	if errors.Is(err, argocd.ErrNotFound) && !again {
		// Nothing was deleted: give the slot back. Until now it counted, so
		// with clusters in parallel it can trip the breaker one delete early.
		b.mu.Lock()
		if d, ok := b.recent[key]; ok && d.at.Equal(now) {
			delete(b.recent, key)
		}
		b.mu.Unlock()
	}
	m.countDelete(argocdName, true, err)
	return err
}

// takeSlot counts the cascade delete of one Application in the window before it
// is sent, or refuses it with ErrBreakerTripped or errWaitForSlot. again is true
// when the Application was already counted.
//
// The offboard of one cluster takes at most all slots but one, so that a single
// uninstall on another cluster in the same minute does not find the window full.
// With that many of its own deletes in the window, its next one waits. This says
// nothing about other deletes: the offboards of 2 clusters fill the window
// together and trip.
//
// A new leader starts with an empty window. A paced offboard then goes on at once,
// so in the minute of a leader change it can send up to 2 times as many.
func (m *Manager) takeSlot(ctx context.Context, b *breaker, argocdName string, from source, name, key string, now time.Time) (again bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tripped, err := m.readBreaker(ctx, b, argocdName)
	if err != nil {
		return false, err
	}
	if tripped {
		return false, ErrBreakerTripped
	}
	own := 0 // the deletes of the same source
	for k, d := range b.recent {
		switch {
		case now.Sub(d.at) > breakerWindow:
			delete(b.recent, k)
		case d.from == from:
			own++
		}
	}
	if _, again := b.recent[key]; again {
		return true, nil
	}
	limit := m.d.Config.MaxCascadeDeletesPerMinute
	if from.offboard && own >= offboardSlots(limit) {
		return false, errWaitForSlot
	}
	if len(b.recent) < limit {
		b.recent[key] = sentDelete{now, from}
		return false, nil
	}
	msg := fmt.Sprintf("%d cascade deletes in one minute; the delete of Application %s was not sent", limit, name)
	if err := m.d.Store.TripDeleteBreaker(ctx, argocdName, msg); err != nil {
		// Not tripped on the row: the full window refuses the next
		// cascade delete too, and tries again.
		return false, fmt.Errorf("trip the delete breaker: %w", err)
	}
	b.tripped, b.at = true, time.Time{}
	m.setBreakerGauge(argocdName, true)
	m.d.Logger.Error("reconciler: delete breaker tripped; an admin must reset it",
		"argocd", argocdName, "application", name, "max_cascade_deletes_per_minute", limit)
	return false, ErrBreakerTripped
}

// offboardSlots is how many of the limit one offboard may use: all but one, and at
// least one.
func offboardSlots(limit int) int { return max(1, limit-1) }

// beingDeleted reports an Application that ArgoCD is still deleting: a delete
// was accepted and its finalizer has not finished. The reconciler sends it no
// second delete, so the breaker never counts it twice.
func beingDeleted(a api.Application) bool {
	return a.Metadata.DeletionTimestamp != nil
}

// countDelete counts a delete that ArgoCD accepted.
func (m *Manager) countDelete(argocdName string, cascade bool, err error) {
	if err != nil || m.d.Metrics == nil {
		return
	}
	m.d.Metrics.ApplicationDeletes.WithLabelValues(argocdName, fmt.Sprint(cascade)).Inc()
}
