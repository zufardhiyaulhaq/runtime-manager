package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Tracking metadata: what ArgoCD (the annotation, v3) or an older setup (the
// label) puts on each object to say which Application owns it. A new
// Application name changes it on every object, so it is not a real
// difference.
const (
	trackingAnnotation = "argocd.argoproj.io/tracking-id"
	trackingLabel      = "app.kubernetes.io/instance"
)

// maxAdoptDiffs is how many differing objects an adopt names.
const maxAdoptDiffs = 5

// imported handles an IMPORTED row: the reconciler leaves it alone unless an
// adopt Operation runs for its current generation.
func (m *Manager) imported(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, i store.Instance) error {
	op, err := m.d.Store.RunningOperation(ctx, cl.Name, i.Instance)
	if err != nil || op == nil || op.Kind != "adopt" || op.TargetGeneration != i.Generation {
		return err
	}
	err = m.adopt(ctx, c, inst, cl, i, op)
	if err == nil || workerWide(err) {
		return err
	}
	// ArgoCD refused this one object: show it on the Operation and let it
	// time out, but keep going with the other instances.
	if perr := m.progress(ctx, op, "ArgoCD refused the change", err.Error()); perr != nil {
		return perr
	}
	return err
}

// adopt moves an adopt Operation one step. It never deletes anything, and it
// turns auto-sync on only after ArgoCD compared the live objects with the
// current source and every object matched.
//
//  1. Create or update the Application with the row's release name and no
//     automated sync.
//  2. Wait until ArgoCD compared it with that source (Synced or OutOfSync).
//  3. Stop on a SharedResourceWarning.
//  4. When OutOfSync, compare each object's normalized live state with its
//     predicted state, without tracking metadata.
//  5. Clean: turn auto-sync on and make the row MANAGED. Any difference: the
//     Operation FAILED, the row stays IMPORTED, the Application stays as it
//     is with auto-sync off.
func (m *Manager) adopt(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, i store.Instance, op *store.Operation) error {
	desired, _, _, err := m.d.Instances.Desired(ctx, cl, i, inst.Namespace)
	if err != nil {
		return m.progress(ctx, op, err.Error(), "")
	}
	manual := withoutAutoSync(desired)
	live, ok, err := m.ensureApp(ctx, c, inst, cl, manual)
	if err != nil || !ok {
		return err
	}
	st := live.Status
	// Only a comparison with today's source counts. Waiting is never clean.
	if !sameJSON(st.Sync.ComparedTo.Source, desired.Spec.Source) || (st.Sync.Status != "Synced" && st.Sync.Status != "OutOfSync") {
		return m.progress(ctx, op, "waiting for ArgoCD to compare", "")
	}
	var shared []string
	for _, cond := range st.Conditions {
		if cond.Type == "SharedResourceWarning" {
			shared = append(shared, cond.Message)
		}
	}
	if len(shared) > 0 {
		return m.d.Store.FinishOperation(ctx, op.ID, store.OpFailed, "adopt stopped: "+strings.Join(shared, "; "))
	}
	if st.Sync.Status == "OutOfSync" {
		items, err := c.ManagedResources(ctx, desired.Metadata.Name, inst.Namespace, onboard.ProjectName(cl.Name))
		if err != nil {
			return err
		}
		if len(items) == 0 {
			// OutOfSync with nothing listed: ArgoCD has not given the
			// objects yet.
			return m.progress(ctx, op, "waiting for ArgoCD to list the objects", "")
		}
		if diffs := resourceDiffs(items); len(diffs) > 0 {
			msg := "adopt stopped: " + strings.Join(diffs[:min(len(diffs), maxAdoptDiffs)], "; ")
			if n := len(diffs) - maxAdoptDiffs; n > 0 {
				msg += fmt.Sprintf("; and %d more", n)
			}
			return m.d.Store.FinishOperation(ctx, op.ID, store.OpFailed, msg)
		}
	}
	return m.adopted(ctx, c, cl, i, op, desired, st)
}

// adopted turns auto-sync on and makes the row MANAGED. One transaction
// holds a share lock on the cluster and locks the instance row and the
// Operation while it upserts the Application, so the upsert happens only
// while the cluster is READY, the row is still the IMPORTED row at the
// Operation's generation, and the Operation still runs. A re-import, which
// supersedes the Operation, waits for this or runs first and stops it.
func (m *Manager) adopted(ctx context.Context, c *argocd.Client, cl store.Cluster, i store.Instance, op *store.Operation, desired api.Application, st api.ApplicationStatus) error {
	return m.d.Store.InTx(ctx, func(tx *store.Tx) error {
		state, err := tx.ClusterState(cl.Name)
		if errors.Is(err, store.ErrNotFound) || (err == nil && state != store.ClusterReady) {
			return nil
		}
		if err != nil {
			return err
		}
		row, err := tx.GetInstanceForUpdate(cl.Name, i.Instance)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.ManagementMode != "IMPORTED" || row.Generation != op.TargetGeneration {
			return nil
		}
		cur, err := tx.GetOperationForUpdate(op.ID)
		if err != nil {
			return err
		}
		if cur.State != store.OpRunning {
			return nil // someone else ended it
		}
		if _, err := c.UpsertApplication(ctx, desired); err != nil {
			return err
		}
		if err := tx.SetInstanceManagementMode(cl.Name, i.Instance, "MANAGED"); err != nil {
			return err
		}
		// The import may have left the status of an older install (DISABLED,
		// an old error). The normal pass takes it from here.
		if err := tx.SetInstanceStatus(cl.Name, i.Instance, store.InstanceStatus{State: store.StateApplying, Health: st.Health.Status, Warnings: []string{}}); err != nil {
			return err
		}
		if err := tx.FinishOperation(op.ID, store.OpSucceeded, "adopted"); err != nil {
			return err
		}
		after, err := tx.GetInstanceForUpdate(cl.Name, i.Instance)
		if err != nil {
			return err
		}
		return tx.Audit(store.AuditEntry{Actor: op.Actor, Action: "adopted", ObjectKind: "instance", ObjectKey: cl.Name + "/" + i.Instance, Before: row, After: after})
	})
}

// withoutAutoSync returns a copy of app with no automated sync. The sync
// options stay.
func withoutAutoSync(app api.Application) api.Application {
	if app.Spec.SyncPolicy == nil {
		return app
	}
	policy := *app.Spec.SyncPolicy
	policy.Automated = nil
	app.Spec.SyncPolicy = &policy
	return app
}

// StripTracking removes the tracking metadata from an object: the
// argocd.argoproj.io/tracking-id annotation, the app.kubernetes.io/instance
// label, and an annotations or labels map that is then empty.
func StripTracking(obj map[string]any) {
	md, ok := obj["metadata"].(map[string]any)
	if !ok {
		return
	}
	for field, key := range map[string]string{"annotations": trackingAnnotation, "labels": trackingLabel} {
		m, ok := md[field].(map[string]any)
		if !ok {
			continue
		}
		delete(m, key)
		if len(m) == 0 {
			delete(md, field)
		}
	}
}

// resourceDiffs lists the objects whose live state is not what the chart
// predicts, sorted, as "kind/namespace/name: <first differing JSON path>".
// A missing live object is "missing"; a live object the chart does not have
// is "not in the chart". A state that cannot be read is a difference too.
func resourceDiffs(items []api.ResourceDiff) []string {
	items = append([]api.ResourceDiff(nil), items...)
	sort.Slice(items, func(a, b int) bool {
		x, y := items[a], items[b]
		return x.Group+"\x00"+x.Kind+"\x00"+x.Namespace+"\x00"+x.Name < y.Group+"\x00"+y.Kind+"\x00"+y.Namespace+"\x00"+y.Name
	})
	var out []string
	for _, it := range items {
		id := it.Kind + "/" + it.Name
		if it.Namespace != "" {
			id = it.Kind + "/" + it.Namespace + "/" + it.Name
		}
		liveGone := it.LiveState == "null" || it.NormalizedLiveState == "null"
		switch {
		case liveGone && it.PredictedLiveState == "null":
			continue // in neither: nothing to compare
		case liveGone:
			out = append(out, id+": missing")
			continue
		case it.PredictedLiveState == "null":
			out = append(out, id+": not in the chart")
			continue
		}
		var live, predicted map[string]any
		if json.Unmarshal([]byte(it.NormalizedLiveState), &live) != nil || json.Unmarshal([]byte(it.PredictedLiveState), &predicted) != nil || live == nil || predicted == nil {
			out = append(out, id+": cannot read the state")
			continue
		}
		StripTracking(live)
		StripTracking(predicted)
		if path, differ := firstDiff("", live, predicted); differ {
			if path == "" {
				path = "(root)"
			}
			out = append(out, id+": "+path)
		}
	}
	return out
}

// firstDiff walks a and b in a fixed order (map keys sorted, arrays by index)
// and returns the path of the first place they differ.
func firstDiff(path string, a, b any) (string, bool) {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			return path, true
		}
		keys := make([]string, 0, len(x)+len(y))
		for k := range x {
			keys = append(keys, k)
		}
		for k := range y {
			if _, ok := x[k]; !ok {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			va, oka := x[k]
			vb, okb := y[k]
			p := joinKey(path, k)
			if oka != okb {
				return p, true
			}
			if d, differ := firstDiff(p, va, vb); differ {
				return d, true
			}
		}
		return "", false
	case []any:
		y, ok := b.([]any)
		if !ok {
			return path, true
		}
		for n := 0; n < len(x) && n < len(y); n++ {
			if d, differ := firstDiff(path+"["+strconv.Itoa(n)+"]", x[n], y[n]); differ {
				return d, true
			}
		}
		if len(x) != len(y) {
			return path + "[" + strconv.Itoa(min(len(x), len(y))) + "]", true
		}
		return "", false
	default:
		if !reflect.DeepEqual(a, b) {
			return path, true
		}
		return "", false
	}
}

// joinKey adds a map key to a path: spec.replicas, or
// metadata.labels["app.kubernetes.io/name"] for a key with a dot or slash.
func joinKey(path, k string) string {
	if strings.ContainsAny(k, `./[]"`) {
		return path + "[" + strconv.Quote(k) + "]"
	}
	if path == "" {
		return k
	}
	return path + "." + k
}
