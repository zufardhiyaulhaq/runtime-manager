package reconcile

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// maxPushes is how many cluster locks the workers hold at the same time, with up
// to 4 workers. The store has store.LockConnections for these locks, and the calls
// of users need them too.
const maxPushes = 4

// maxAllPushes is the same with more workers, where each one still has a slot: at
// least 2 connections stay free for the calls of users.
const maxAllPushes = store.LockConnections - 2

// clusterLimit is how many clusters one pass works on at the same time. Each
// one uses at most one connection of the database pool, and holds it while it
// waits for a write to ArgoCD. So each worker gets an equal part of half of the
// pool, and the API has the rest. An ArgoCD that is slow does not hold up another
// one. The least is 1 cluster for each worker: with more workers than half of
// the connections, they take more than half.
func (m *Manager) clusterLimit() int {
	half := int(m.d.Store.Pool().Config().MaxConns) / 2
	share := half / max(1, int(m.workers.Load()))
	return max(1, min(m.d.Config.ClusterConcurrency, share))
}

// pushSlots limits the cluster locks that one pass holds at the same time. Each
// ArgoCD instance has its own, so a slow one does not hold up the pushes to
// another. They can wait for each other only with more than maxAllPushes instances,
// and for a short time after instances were added: a pass that already runs keeps
// the larger part that it got at its start.
type pushSlots struct {
	own chan struct{}
	all chan struct{} // of the Manager, for every instance
}

// newPushSlots gives the worker its equal part of maxPushes, at least 1.
func (m *Manager) newPushSlots() pushSlots {
	return pushSlots{own: make(chan struct{}, max(1, maxPushes/max(1, int(m.workers.Load())))), all: m.pushes}
}

// take waits for a slot. Take one before a cluster lock, and call release after
// the lock is free.
func (s pushSlots) take(ctx context.Context) (release func(), err error) {
	select {
	case s.own <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case s.all <- struct{}{}:
		return func() { <-s.all; <-s.own }, nil
	case <-ctx.Done():
		<-s.own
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
