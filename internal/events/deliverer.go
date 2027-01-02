// Package events sends the events of the outbox to the configured sinks.
//
// SQL triggers and (*store.Tx).Event write events in the same transaction as
// the change. On the leader, each Pass fans every new event out to the sinks
// that want it (one delivery row per sink), then sends the deliveries that
// are due. Each delivery has its own retry state, so a failing sink never
// holds back another one. Delivery is at least once: a receiver drops
// repeats by the event id.
package events

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/metrics"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// The delivery rules.
const (
	// InFlight is the most sends one sink has at the same time.
	InFlight = 4
	// SendTimeout is the limit of one Send.
	SendTimeout = 10 * time.Second
	// FirstRetry is the wait after the first failure. It doubles with each
	// failure, up to MaxRetry.
	FirstRetry = 10 * time.Second
	MaxRetry   = time.Hour
	// DeadAfter is how long after the event a failed delivery is given up.
	DeadAfter = 24 * time.Hour
	// Keep is how long an event is kept once no delivery of it is PENDING.
	Keep = 7 * 24 * time.Hour
	// PurgeEvery is how often a Pass deletes old events.
	PurgeEvery = time.Hour
)

const (
	// batch is the most deliveries of one sink that one Pass reads.
	batch = 500
	// sendBudget is the default of Deliverer.SendBudget.
	sendBudget = 30 * time.Second
	// maxErrLen is the most bytes of an error kept in last_error.
	maxErrLen = 1000
)

// Sinks gives every sink that gets events, by name. Each Pass asks once.
type Sinks interface {
	Sinks(ctx context.Context) (map[string]adapter.EventSink, error)
}

// Deliverer sends events to sinks. Filters names the sinks of the server
// config and the event types each one wants; the store knows the other ones.
// Metrics and Logger are optional.
type Deliverer struct {
	Store   *store.Store
	Sinks   Sinks
	Filters []store.SinkFilter
	Now     func() time.Time
	Metrics *metrics.M
	Logger  *slog.Logger
	// SendBudget is how long each sink may start new sends in one Pass
	// (0 means 30 s). After it, the sink's other deliveries wait for the
	// next Pass, so a slow sink holds back the next Pass by at most this
	// plus one send.
	SendBudget time.Duration

	// mu makes passes run one after another: DueDeliveries does not claim
	// rows, so two passes at the same time would send an event twice.
	mu        sync.Mutex
	dropped   bool
	lastPurge time.Time
	// gauged are the sinks that have a pending gauge.
	gauged map[string]bool
}

// RetryAfter is the wait after a failed send of a delivery that had
// attempts failed sends before: 10 s, doubling, at most 1 h.
func RetryAfter(attempts int) time.Duration {
	d := FirstRetry
	for i := 0; i < attempts && d < MaxRetry; i++ {
		d *= 2
	}
	return min(d, MaxRetry)
}

// Pass fans out new events, sends the due deliveries (at most InFlight at a
// time per sink, all sinks at the same time), marks each one, and once an
// hour deletes old events. A failed send is not an error of the Pass; it is
// kept on its delivery. When the sinks cannot be read, the Pass ends before it
// fans anything out, so no event misses a sink.
func (d *Deliverer) Pass(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	sinks, err := d.Sinks.Sinks(ctx)
	if err != nil {
		return err
	}
	if !d.dropped {
		// A sink removed from the config gets nothing more.
		if err := d.Store.DropUnknownDeliveries(ctx, d.names()); err != nil {
			return err
		}
		d.dropped = true
	}
	if _, err := d.Store.FanOut(ctx, d.Filters); err != nil {
		return err
	}
	due, err := d.Store.DueDeliveries(ctx, now, batch)
	if err != nil {
		return err
	}
	bySink := map[string][]store.Delivery{}
	for _, dl := range due {
		if _, ok := sinks[dl.Sink]; ok {
			bySink[dl.Sink] = append(bySink[dl.Sink], dl)
		}
	}
	var (
		wg   sync.WaitGroup
		emu  sync.Mutex
		errs []error
	)
	for name, list := range bySink {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := d.sendAll(ctx, sinks[name], list); err != nil {
				emu.Lock()
				errs = append(errs, err)
				emu.Unlock()
			}
		}()
	}
	wg.Wait()

	if d.lastPurge.IsZero() || now.Sub(d.lastPurge) >= PurgeEvery {
		if _, err := d.Store.PurgeEvents(ctx, now.Add(-Keep)); err != nil {
			errs = append(errs, err)
		} else {
			d.lastPurge = now
		}
	}
	if err := d.setPending(ctx, sinks); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// sendAll sends one sink's deliveries, at most InFlight at a time, and
// starts no new send once the sink's own SendBudget is used. It returns the
// errors of marking rows.
func (d *Deliverer) sendAll(ctx context.Context, sink adapter.EventSink, list []store.Delivery) error {
	budget := d.SendBudget
	if budget <= 0 {
		budget = sendBudget
	}
	stop := d.now().Add(budget)
	sem := make(chan struct{}, InFlight)
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, dl := range list {
		if ctx.Err() != nil || d.now().After(stop) {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			if err := d.sendOne(ctx, sink, dl); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (d *Deliverer) sendOne(ctx context.Context, sink adapter.EventSink, dl store.Delivery) error {
	sctx, cancel := context.WithTimeout(ctx, SendTimeout)
	err := sink.Send(sctx, toAdapter(dl.Event))
	cancel()
	if err == nil {
		return d.Store.MarkDelivered(ctx, dl.EventID, dl.Sink)
	}
	if ctx.Err() != nil {
		// The leader stops: this failure is ours, not the sink's.
		return nil
	}
	now := d.now()
	dead := now.Sub(dl.Event.At) >= DeadAfter
	if err := d.Store.MarkFailed(ctx, dl.EventID, dl.Sink, clip(err.Error()), now.Add(RetryAfter(dl.Attempts)), dead); err != nil {
		return err
	}
	if dead {
		if d.Metrics != nil {
			d.Metrics.EventDeliveriesDead.WithLabelValues(dl.Sink).Inc()
		}
		d.logger().Warn("events: delivery is dead", "sink", dl.Sink, "event", dl.EventID, "type", dl.Event.Type, "attempts", dl.Attempts+1, "err", err)
	} else {
		d.logger().Debug("events: send failed", "sink", dl.Sink, "event", dl.EventID, "attempts", dl.Attempts+1, "err", err)
	}
	return nil
}

// setPending sets the pending gauge of every sink, 0 for a sink with nothing
// pending, and removes the one of a sink that is gone.
func (d *Deliverer) setPending(ctx context.Context, sinks map[string]adapter.EventSink) error {
	if d.Metrics == nil {
		return nil
	}
	counts, err := d.Store.DeliveryCounts(ctx)
	if err != nil {
		return err
	}
	for name := range d.gauged {
		if _, ok := sinks[name]; !ok {
			d.Metrics.EventDeliveriesPending.DeleteLabelValues(name)
		}
	}
	d.gauged = make(map[string]bool, len(sinks))
	for name := range sinks {
		d.gauged[name] = true
		d.Metrics.EventDeliveriesPending.WithLabelValues(name).Set(float64(counts[name]))
	}
	return nil
}

func (d *Deliverer) names() []string {
	out := make([]string, 0, len(d.Filters))
	for _, f := range d.Filters {
		out = append(out, f.Name)
	}
	return out
}

func (d *Deliverer) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Deliverer) logger() *slog.Logger {
	if d.Logger != nil {
		return d.Logger
	}
	return slog.Default()
}

func toAdapter(e store.Event) adapter.Event {
	return adapter.Event{ID: e.ID, Type: e.Type, Time: e.At, Subject: adapter.EventSubject{Kind: e.SubjectKind, Key: e.SubjectKey}, Data: e.Data}
}

// clip keeps the first maxErrLen bytes of s, cut at a rune boundary.
func clip(s string) string {
	if len(s) <= maxErrLen {
		return s
	}
	return strings.ToValidUTF8(s[:maxErrLen], "")
}
