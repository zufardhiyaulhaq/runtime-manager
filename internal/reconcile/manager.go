// Package reconcile turns desired state in Postgres into ArgoCD objects and
// reads their status back. One replica leads (a Postgres advisory lock) and
// runs one worker per ArgoCD instance. It is level-triggered: LISTEN/NOTIFY
// wakes workers early, a timer wakes them anyway.
package reconcile

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterops"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/metrics"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Deps are the reconciler's dependencies.
type Deps struct {
	Store     *store.Store
	Registry  adapter.ArgoCDRegistry
	Instances *instances.Service
	// ClusterOps runs approved endpoint changes (optional).
	ClusterOps  *clusterops.Service
	Login       clusterlogin.Deps
	NewArgoCD   func(adapter.ArgoCDInstance) *argocd.Client
	Config      config.Reconcile
	Metrics     *metrics.M
	Logger      *slog.Logger
	Now         func() time.Time
	LeaderRetry time.Duration
	// Approval, when set, is polled by the leader every ApprovalInterval
	// (0 means 2 minutes) for the decisions of waiting Operations.
	Approval         *approval.Service
	ApprovalInterval time.Duration
	// AutoInstalls, when set, finishes the automatic installs of onboard calls that
	// ended too early. The leader runs it every AutoInstallsInterval (0 means 1
	// minute).
	AutoInstalls         AutoInstaller
	AutoInstallsInterval time.Duration
	// Events, when set, sends the events of the outbox. The leader runs
	// one Pass every EventsInterval (0 means 5 s), one after another.
	Events         EventDeliverer
	EventsInterval time.Duration
	// Inventory, when set, re-reads each inventory of its Loops on the leader:
	// once at the start, then on its interval. The leader reads the Loops again
	// on each 'inventories' notification and every ListEvery.
	Inventory InventoryResyncer
	// Catalog, when set, syncs each catalog source of its Loops on the
	// leader: once at the start, then on its interval and on each
	// 'catalog-sync:<name>' notification. One source syncs at most once
	// per CatalogMinGap (0 means 10 s); triggers in between merge into one
	// sync at the end of the gap. The leader reads the Loops again on each
	// 'catalog-sources' notification and every ListEvery.
	Catalog       CatalogSyncer
	CatalogMinGap time.Duration
	// ListEvery is how often the leader reads the Loops of Inventory and Catalog
	// (0 means 1 minute), in case a notification was lost.
	ListEvery time.Duration
	// Sessions, when set, is the store of login sessions. The leader counts
	// the live ones (seen within SessionIdle) into the sessions_active
	// gauge every SessionsCountInterval (0 means 1 minute), and deletes the
	// expired sessions and login states every SessionsPurgeInterval (0
	// means 1 hour). Both run once at the start too. SessionIdle must be
	// the idle timeout of the login; 0 means 2 hours (the login's default),
	// because with 0 the purge would delete every session.
	Sessions              SessionStore
	SessionIdle           time.Duration
	SessionsCountInterval time.Duration
	SessionsPurgeInterval time.Duration
}

// SessionStore counts and purges login sessions.
type SessionStore interface {
	CountActiveSessions(ctx context.Context, idle time.Duration) (int64, error)
	PurgeLogin(ctx context.Context, idle time.Duration) (sessions, logins int64, err error)
}

// InventoryResyncer re-reads the inventories.
type InventoryResyncer interface {
	// Resync re-reads one inventory and applies what changed.
	Resync(ctx context.Context, name string) error
	// Loops returns the inventories that must be re-read now, by name.
	Loops(ctx context.Context) (map[string]store.SyncLoop, error)
}

// AutoInstaller finishes the automatic installs that no onboard call finished.
type AutoInstaller interface {
	FinishAutoInstalls(ctx context.Context) error
}

// EventDeliverer runs one delivery pass of the event outbox.
type EventDeliverer interface {
	Pass(ctx context.Context) error
}

// Manager runs the reconciler while it holds the leader lock.
type Manager struct {
	d      Deps
	leader atomic.Bool

	// workers is how many ArgoCD instances have a worker (see clusterLimit).
	workers atomic.Int32
	// pushes has one element for each cluster lock that a worker holds or is
	// about to take (see pushSlots).
	pushes chan struct{}

	// mu guards the map breakers, not what is in it: the delete breaker
	// window of each ArgoCD instance, kept in leader memory (see deleteApp).
	mu       sync.Mutex
	breakers map[string]*breaker

	// scanMu guards scans: the time of the last orphan scan of each
	// cluster, kept in leader memory (see orphans).
	scanMu sync.Mutex
	scans  map[string]time.Time

	// recordMu guards recordChecks: the last check for other ArgoCD records with
	// the name of each cluster, kept in leader memory (see checkRecords).
	recordMu     sync.Mutex
	recordChecks map[string]recordCheck

	// errMu guards errTimes: when the text of an ArgoCD failure was last
	// written on each row, kept in leader memory (see steadyError).
	errMu    sync.Mutex
	errTimes map[string]time.Time

	// lateAnswer is the constant of that name; tests change it.
	lateAnswer time.Duration
	// stopMu guards stoppedAt: the instance at which the calls of a cluster
	// stopped in the last pass, kept in leader memory (see firstStep).
	stopMu    sync.Mutex
	stoppedAt map[string]stop

	// deletedMu guards deleted: what the running offboard of each cluster did so
	// far, kept in leader memory (see offboardDeletes).
	deletedMu sync.Mutex
	deleted   map[string]offboardDeletes
}

// New returns a Manager.
func New(d Deps) *Manager {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Config.CredentialRefresh == 0 {
		d.Config.CredentialRefresh = time.Hour
	}
	if d.LeaderRetry == 0 {
		d.LeaderRetry = 5 * time.Second
	}
	if d.ApprovalInterval <= 0 {
		d.ApprovalInterval = 2 * time.Minute
	}
	if d.AutoInstallsInterval <= 0 {
		d.AutoInstallsInterval = time.Minute
	}
	if d.EventsInterval <= 0 {
		d.EventsInterval = 5 * time.Second
	}
	if d.CatalogMinGap <= 0 {
		d.CatalogMinGap = 10 * time.Second
	}
	if d.ListEvery <= 0 {
		d.ListEvery = time.Minute
	}
	if d.Sessions != nil && d.SessionIdle <= 0 {
		d.SessionIdle = 2 * time.Hour
	}
	if d.SessionsCountInterval <= 0 {
		d.SessionsCountInterval = time.Minute
	}
	if d.SessionsPurgeInterval <= 0 {
		d.SessionsPurgeInterval = time.Hour
	}
	if d.Config.MaxCascadeDeletesPerMinute <= 0 {
		d.Config.MaxCascadeDeletesPerMinute = 10
	}
	if d.Config.OrphanScanInterval <= 0 {
		d.Config.OrphanScanInterval = time.Hour
	}
	if d.Config.ClusterConcurrency <= 0 {
		d.Config.ClusterConcurrency = 10
	}
	return &Manager{d: d, breakers: map[string]*breaker{}, scans: map[string]time.Time{}, recordChecks: map[string]recordCheck{}, errTimes: map[string]time.Time{},
		pushes: make(chan struct{}, maxAllPushes), lateAnswer: lateAnswer, stoppedAt: map[string]stop{}, deleted: map[string]offboardDeletes{}}
}

// IsLeader reports whether this replica runs the workers now.
func (m *Manager) IsLeader() bool { return m.leader.Load() }

// Run blocks until ctx ends, trying to lead every LeaderRetry.
func (m *Manager) Run(ctx context.Context) error {
	for {
		if err := m.tryLead(ctx); err != nil && ctx.Err() == nil {
			m.d.Logger.Warn("reconciler: leadership ended", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(m.d.LeaderRetry):
		}
	}
}

// tryLead holds a session-level advisory lock on a dedicated connection. The
// lock key includes the schema, so stores in separate schemas do not share it.
// Closing the connection releases the lock.
func (m *Manager) tryLead(ctx context.Context) error {
	conn, err := pgx.ConnectConfig(ctx, m.d.Store.ConnConfig())
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext('runtime-manager/' || current_schema()))`).Scan(&got); err != nil {
		return err
	}
	if !got {
		return nil
	}
	if _, err := conn.Exec(ctx, `LISTEN runtime_manager`); err != nil {
		return err
	}
	m.leader.Store(true)
	defer m.leader.Store(false)
	m.d.Logger.Info("reconciler: leading")
	return m.lead(ctx, conn)
}

type worker struct {
	wake   chan struct{}
	cancel context.CancelFunc
	done   chan struct{} // closed when its last pass ended
}

func (w *worker) poke() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) lead(ctx context.Context, conn *pgx.Conn) error {
	lctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()

	var loops []*syncLoops
	if m.d.Inventory != nil {
		loops = append(loops, m.inventoryLoops())
	}
	if m.d.Catalog != nil {
		loops = append(loops, m.catalogLoops())
	}

	notes := make(chan string, 64)
	lost := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			n, err := conn.WaitForNotification(lctx)
			if err != nil {
				if lctx.Err() == nil {
					lost <- err
				}
				return
			}
			if slices.ContainsFunc(loops, func(l *syncLoops) bool { return l.notified(n.Payload) }) {
				continue // it is not for the workers
			}
			select {
			case notes <- n.Payload:
			default: // a full queue already holds a wake-up
			}
		}
	}()

	if m.d.Approval != nil {
		wg.Add(1)
		go func() { defer wg.Done(); m.pollApprovals(lctx) }()
	}
	if m.d.AutoInstalls != nil {
		wg.Add(1)
		go func() { defer wg.Done(); m.finishAutoInstalls(lctx) }()
	}
	if m.d.Events != nil {
		wg.Add(1)
		go func() { defer wg.Done(); m.deliverEvents(lctx) }()
	}
	for _, l := range loops {
		wg.Add(1)
		go func() { defer wg.Done(); l.run(lctx) }()
	}
	if m.d.Sessions != nil {
		wg.Add(1)
		go func() { defer wg.Done(); m.countSessions(lctx) }()
		wg.Add(1)
		go func() { defer wg.Done(); m.purgeLogin(lctx) }()
	}

	workers := map[string]*worker{}
	// stopped holds the last worker of an instance that has none now. Its
	// last pass may still end while the instance comes back.
	stopped := map[string]*worker{}
	syncWorkers := func() {
		// List may return the instances it could resolve together with an
		// error for the others. Start what it returned; stop nothing on an
		// error, so one bad credential cannot stop the other workers.
		list, err := m.d.Registry.List(lctx)
		if err != nil {
			m.d.Logger.Warn("reconciler: list ArgoCD instances", "err", err)
		}
		// An instance without a token is not in the list, so it has no worker.
		if err := m.d.Store.NoteMissingTokens(lctx); err != nil && lctx.Err() == nil {
			m.d.Logger.Warn("reconciler: note the missing tokens", "err", err)
		}
		seen := map[string]bool{}
		for _, inst := range list {
			seen[inst.Name] = true
			if _, ok := workers[inst.Name]; ok {
				continue
			}
			wctx, wcancel := context.WithCancel(lctx)
			w := &worker{wake: make(chan struct{}, 1), cancel: wcancel, done: make(chan struct{})}
			workers[inst.Name] = w
			old := stopped[inst.Name]
			delete(stopped, inst.Name)
			wg.Add(1)
			go func(name string) {
				defer wg.Done()
				defer close(w.done)
				if old != nil {
					<-old.done // 2 passes of one instance never overlap
				}
				m.runWorker(wctx, name, w.wake)
			}(inst.Name)
		}
		for name, w := range workers {
			if err == nil && !seen[name] {
				w.cancel()
				delete(workers, name)
				stopped[name] = w
			}
		}
		m.workers.Store(int32(len(workers)))
	}
	wakeAll := func() {
		for _, w := range workers {
			w.poke()
		}
	}

	_ = m.Housekeep(lctx)
	lastHK := m.d.Now()
	syncWorkers()
	wakeAll()
	tick := time.NewTicker(m.d.Config.Interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-lost:
			return err
		case p := <-notes:
			if w, ok := workers[p]; ok && p != "*" {
				w.poke()
				continue
			}
			syncWorkers()
			wakeAll()
		case <-tick.C:
			syncWorkers()
			wakeAll()
			if m.d.Now().Sub(lastHK) >= time.Hour {
				_ = m.Housekeep(lctx)
				lastHK = m.d.Now()
			}
		}
	}
}

// pollApprovals asks the gates for the decisions of waiting Operations, once
// at the start and then every ApprovalInterval, until ctx ends.
func (m *Manager) pollApprovals(ctx context.Context) {
	tick := time.NewTicker(m.d.ApprovalInterval)
	defer tick.Stop()
	for {
		if err := m.d.Approval.Poll(ctx); err != nil && ctx.Err() == nil {
			m.d.Logger.Error("reconciler: approval poll failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// finishAutoInstalls runs one pass of AutoInstalls at the start and then one every
// AutoInstallsInterval, until ctx ends.
func (m *Manager) finishAutoInstalls(ctx context.Context) {
	tick := time.NewTicker(m.d.AutoInstallsInterval)
	defer tick.Stop()
	for {
		if err := m.d.AutoInstalls.FinishAutoInstalls(ctx); err != nil && ctx.Err() == nil {
			m.d.Logger.Error("reconciler: pass for the automatic installs failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// deliverEvents runs one event pass at the start and then one every
// EventsInterval, until ctx ends. A pass never runs next to another one: a
// slow pass makes the ticker drop ticks.
func (m *Manager) deliverEvents(ctx context.Context) {
	tick := time.NewTicker(m.d.EventsInterval)
	defer tick.Stop()
	for {
		if err := m.d.Events.Pass(ctx); err != nil && ctx.Err() == nil {
			m.d.Logger.Error("reconciler: event delivery pass failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// resyncInventory re-reads one inventory at the start and then every
// interval, until ctx ends. A failed re-read is in the inventory's sync
// status; the next tick tries again. A slow re-read makes the ticker drop
// ticks, so 2 re-reads of one inventory never run at the same time.
func (m *Manager) resyncInventory(ctx context.Context, name string, every time.Duration, _ <-chan struct{}) {
	if every <= 0 {
		every = time.Hour
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := m.d.Inventory.Resync(ctx, name); err != nil && ctx.Err() == nil {
			m.d.Logger.Warn("reconciler: inventory re-read failed", "inventory", name, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// countSessions sets the sessions_active gauge at the start and then every
// SessionsCountInterval, until ctx ends. Then it sets the gauge to 0: only
// the leader reports a value, so a sum across replicas does not count the
// sessions twice after a failover.
func (m *Manager) countSessions(ctx context.Context) {
	tick := time.NewTicker(m.d.SessionsCountInterval)
	defer tick.Stop()
	if m.d.Metrics != nil {
		defer m.d.Metrics.SessionsActive.Set(0)
	}
	for {
		n, err := m.d.Sessions.CountActiveSessions(ctx, m.d.SessionIdle)
		switch {
		case err != nil && ctx.Err() == nil:
			m.d.Logger.Warn("reconciler: count sessions failed", "err", err)
		case err == nil && m.d.Metrics != nil:
			m.d.Metrics.SessionsActive.Set(float64(n))
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// purgeLogin deletes the expired sessions and login states at the start and
// then every SessionsPurgeInterval, until ctx ends.
func (m *Manager) purgeLogin(ctx context.Context) {
	tick := time.NewTicker(m.d.SessionsPurgeInterval)
	defer tick.Stop()
	for {
		sessions, logins, err := m.d.Sessions.PurgeLogin(ctx, m.d.SessionIdle)
		switch {
		case err != nil && ctx.Err() == nil:
			m.d.Logger.Warn("reconciler: purge of expired logins failed", "err", err)
		case err == nil && sessions+logins > 0:
			m.d.Logger.Info("reconciler: purged expired logins", "sessions", sessions, "login_states", logins)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Backoff is the wait after n+1 failed passes in a row: 1 s doubling, capped at max.
func Backoff(n int, max time.Duration) time.Duration {
	d := time.Second
	for i := 0; i < n && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}
	return d
}

func (m *Manager) runWorker(ctx context.Context, name string, wake <-chan struct{}) {
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
		start := time.Now()
		err := m.pass(ctx, name)
		if m.d.Metrics != nil {
			m.d.Metrics.ReconcileDuration.WithLabelValues(name).Observe(time.Since(start).Seconds())
		}
		if err == nil {
			failures = 0
			continue
		}
		if ctx.Err() != nil {
			return
		}
		m.d.Logger.Warn("reconciler: pass failed", "argocd", name, "err", err)
		if workerWide(err) {
			if m.d.Metrics != nil {
				m.d.Metrics.ArgoCDErrors.WithLabelValues(name).Inc()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(Backoff(failures, m.d.Config.MaxBackoff)):
			}
			failures++ // the next timer tick or NOTIFY runs the next pass
		}
	}
}

// Housekeep deletes Operations finished more than 90 days ago and the orphan
// rows of clusters that are gone or not READY, and refreshes the operations
// and orphan gauges.
func (m *Manager) Housekeep(ctx context.Context) error {
	if _, err := m.d.Store.PurgeOperations(ctx, m.d.Now().Add(-90*24*time.Hour)); err != nil {
		return err
	}
	if _, err := m.d.Store.DeleteOrphansOfUnreadyClusters(ctx); err != nil {
		return err
	}
	if m.d.Metrics == nil {
		return nil
	}
	counts, err := m.d.Store.CountOperations(ctx)
	if err != nil {
		return err
	}
	for _, s := range []string{store.OpRunning, store.OpWaitingApproval, store.OpSucceeded, store.OpFailed, store.OpSuperseded, store.OpCancelled} {
		m.d.Metrics.Operations.WithLabelValues(s).Set(float64(counts[s]))
	}
	return m.setOrphanGauge(ctx)
}
