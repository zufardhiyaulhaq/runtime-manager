package reconcile

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// maxPushes is how many cluster locks the workers hold at the same time. The
// store has few connections for these locks, and the calls of users need them
// too.
const maxPushes = 4

// clusterLimit is how many clusters one pass works on at the same time. Each
// one uses at most one connection of the database pool, and holds it while it
// waits for a write to ArgoCD. So all workers together take at most half of the
// pool, and the API has the rest. Each worker gets an equal part: an ArgoCD that
// is slow does not hold up another one.
func (m *Manager) clusterLimit() int {
	half := int(m.d.Store.Pool().Config().MaxConns) / 2
	share := half / max(1, int(m.workers.Load()))
	return max(1, min(m.d.Config.ClusterConcurrency, share))
}

// pushSlot waits for one of the maxPushes slots. Take one before a cluster lock,
// and call release after the lock is free.
func (m *Manager) pushSlot(ctx context.Context) (release func(), err error) {
	select {
	case m.pushes <- struct{}{}:
		return func() { <-m.pushes }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// eachCluster calls work for every cluster, at most limit at the same time and in
// the order of the list. After work returned false, or ctx ended, no new call
// starts. It returns when every call ended, so nothing goes on after the pass. A
// panic in work ends the process, as one in the pass itself does.
func eachCluster(ctx context.Context, limit int, clusters []store.Cluster, work func(store.Cluster) bool) {
	var next atomic.Int64
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range min(limit, len(clusters)) {
		wg.Go(func() {
			for ctx.Err() == nil && !stop.Load() {
				n := int(next.Add(1)) - 1
				if n >= len(clusters) {
					return
				}
				if !work(clusters[n]) {
					stop.Store(true)
				}
			}
		})
	}
	wg.Wait()
}
