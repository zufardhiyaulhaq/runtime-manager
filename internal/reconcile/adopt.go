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

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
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

// imported handles an IMPORTED row. Unless an adopt Operation runs for its
// current generation, the reconciler only keeps its Application (when there
// is one) from auto-syncing.
func (m *Manager) imported(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, i store.Instance, w *clusterWork) error {
	op, err := m.d.Store.RunningOperation(ctx, cl.Name, i.Instance)
	if err != nil {
		return err
	}
	if op == nil || op.Kind != approval.KindAdopt || op.TargetGeneration != i.Generation {
		return m.keepManual(ctx, c, inst, cl, i, w)
	}
	spanOperation(ctx, op)
	err = m.adopt(ctx, c, inst, cl, i, op, w)
	if err == nil || workerWide(err) {
		return err
	}
	// ArgoCD refused this one object, or it is not ours: show it on the
	// Operation and let it time out, but keep going with the other instances.
	msg, cause := refusal(err)
	if perr := m.progress(ctx, op, msg, cause); perr != nil {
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
//  2. Wait until ArgoCD compared it with that source and destination (Synced
//     or OutOfSync), never in the pass that wrote it.
//  3. Stop on a SharedResourceWarning, unless the Operation lists previous
//     Applications, none of them can still be read, and every live object is
//     tracked by one of them or by ours (an Application removed with
//     cascade=false leaves its tracking-id).
//  4. When OutOfSync, compare each object's normalized live state with its
//     predicted state, without tracking metadata.
//  5. Clean: turn auto-sync on and make the row MANAGED. Any difference: the
//     Operation FAILED, the row stays IMPORTED, the Application stays as it
//     is with auto-sync off.
func (m *Manager) adopt(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, i store.Instance, op *store.Operation, w *clusterWork) error {
	desired, _, _, err := m.d.Instances.Desired(ctx, cl, i, inst.Namespace)
	if err != nil {
		return m.progress(ctx, op, err.Error(), "")
	}
	manual := withoutAutoSync(desired)
	// No list here: auto-sync goes on because of this status, so it is read now.
	live, wrote, ok, err := m.writeApp(ctx, c, inst, cl, manual, w, nil)
	if serr := m.showForeignApp(ctx, cl, i, err); serr != nil {
		return serr
	}
	if err != nil || !ok {
		return err
	}
	st := live.Status
	// Only a comparison of today's Application counts. A pass that wrote the
	// Application read it before the write, so its status is about the old
	// spec. Waiting is never clean.
	if wrote || !currentComparison(st.Sync, desired.Spec) {
		return m.progress(ctx, op, "waiting for ArgoCD to compare", "")
	}
	var shared []string
	for _, cond := range st.Conditions {
		if cond.Type == "SharedResourceWarning" {
			shared = append(shared, cond.Message)
		}
	}
	// items is read at most once a pass, only when a step needs it.
	var items []api.ResourceDiff
	listObjects := func() (bool, error) {
		var err error
		err = m.targetCall(ctx, c, w, func() (err error) {
			items, err = c.ManagedResources(ctx, desired.Metadata.Name, inst.Namespace, w.project)
			return err
		})
		if err != nil {
			return false, err
		}
		if len(items) == 0 {
			// Nothing listed: ArgoCD has not given the objects yet.
			return false, m.progress(ctx, op, "waiting for ArgoCD to list the objects", "")
		}
		return true, nil
	}
	if len(shared) > 0 {
		stop := func() error {
			return m.d.Store.FinishOperation(ctx, op.ID, store.OpFailed, "adopt stopped: "+strings.Join(shared, "; "))
		}
		prev := previousApplications(op)
		if len(prev) == 0 {
			return stop()
		}
		// The list says these Applications were removed. One that is still
		// there would fight with ours over the objects.
		for _, name := range prev {
			found, err := previousExists(ctx, c, name)
			if err != nil {
				return err
			}
			if found {
				return m.d.Store.FinishOperation(ctx, op.ID, store.OpFailed, "adopt stopped: Application "+name+" still exists; delete it first")
			}
		}
		// The objects may still carry the tracking-id of an Application
		// the operator removed. Read each live object's owner, never the
		// warning text.
		if ok, err := listObjects(); !ok {
			return err
		}
		own := []string{desired.Metadata.Name, inst.Namespace + "_" + desired.Metadata.Name}
		if !sharedAccounted(items, own, prev) {
			return stop()
		}
	}
	if st.Sync.Status == "OutOfSync" {
		if items == nil {
			if ok, err := listObjects(); !ok {
				return err
			}
		}
		if diffs := resourceDiffs(items); len(diffs) > 0 {
			msg := "adopt stopped: " + strings.Join(diffs[:min(len(diffs), maxAdoptDiffs)], "; ")
			if n := len(diffs) - maxAdoptDiffs; n > 0 {
				msg += fmt.Sprintf("; and %d more", n)
			}
			return m.d.Store.FinishOperation(ctx, op.ID, store.OpFailed, msg)
		}
	}
	return m.targetCall(ctx, c, w, func() error { return m.adopted(ctx, c, cl, i, op, desired, st) })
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

// previousApplications reads the Applications an adopt Operation says the
// operator removed (params "previous_applications"). Params it cannot read
// give none, which keeps the safe default: a SharedResourceWarning stops.
func previousApplications(op *store.Operation) []string {
	var p struct {
		Prev []string `json:"previous_applications"`
	}
	if len(op.Params) == 0 || json.Unmarshal(op.Params, &p) != nil {
		return nil
	}
	return p.Prev
}

// previousExists reads a previous Application with our client. The name has
// the tracking-id form: "<name>", or "<namespace>_<name>" for an Application
// outside ArgoCD's own namespace (a Kubernetes name has no "_"). ArgoCD's own
// 404 or 403 (our token may not read it) is "not found". Any other error, also
// a 404 or a 403 from a proxy, is returned, so the next pass tries again. A
// name that no Kubernetes object can have does not exist. It is not sent:
// ArgoCD's gateway may have no route for it, and answers as a proxy does.
func previousExists(ctx context.Context, c *argocd.Client, name string) (bool, error) {
	appNS, app, ok := strings.Cut(name, "_")
	if !ok {
		appNS, app = "", name
	}
	if len(validation.IsDNS1123Subdomain(app)) > 0 {
		return false, nil
	}
	_, err := c.GetApplication(ctx, app, appNS, "")
	var ae *argocd.Error
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, argocd.ErrNotFound), errors.As(err, &ae) && ae.Denied():
		return false, nil
	}
	return false, err
}

// trackingApp returns the app part of an object's tracking-id annotation:
// the text before the first ":" ("<name>", or "<namespace>_<name>" for an
// Application outside ArgoCD's own namespace). ok is false when the state
// cannot be read or has no tracking-id.
func trackingApp(state string) (app string, ok bool) {
	var obj struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if json.Unmarshal([]byte(state), &obj) != nil {
		return "", false
	}
	id := obj.Metadata.Annotations[trackingAnnotation]
	app, _, found := strings.Cut(id, ":")
	if !found || app == "" {
		return "", false
	}
	return app, true
}

// sharedAccounted reports whether the previous Applications explain a
// SharedResourceWarning: every live object is tracked by our own Application
// (any name in own) or by one in prev. An object with no live state is
// skipped. A live object with no readable tracking-id, an owner outside the
// lists, no list, or no live object at all is not accounted for.
func sharedAccounted(items []api.ResourceDiff, own, prev []string) bool {
	if len(prev) == 0 {
		return false
	}
	known := map[string]bool{}
	for _, a := range append(append([]string(nil), own...), prev...) {
		known[a] = true
	}
	live := 0
	for _, it := range items {
		state := it.LiveState
		if state == "" {
			state = it.NormalizedLiveState
		}
		if state == "" || state == "null" {
			continue
		}
		live++
		app, ok := trackingApp(state)
		if !ok || !known[app] {
			return false
		}
	}
	return live > 0
}

// currentComparison reports whether ArgoCD compared the live objects with
// spec: Synced or OutOfSync, with the same source, and the same destination
// namespace plus the destination server or name when spec sets them. ArgoCD
// may fill in the destination field spec leaves empty, so only the fields
// spec sets are compared.
func currentComparison(sync api.SyncStatus, spec api.ApplicationSpec) bool {
	if sync.Status != "Synced" && sync.Status != "OutOfSync" {
		return false
	}
	if !sameJSON(sync.ComparedTo.Source, spec.Source) {
		return false
	}
	got, want := sync.ComparedTo.Destination, spec.Destination
	return got.Namespace == want.Namespace &&
		(want.Server == "" || got.Server == want.Server) &&
		(want.Name == "" || got.Name == want.Name)
}

// keepManual turns auto-sync off on the Application of an IMPORTED row that
// no adopt is working on. It is on only when an adopt's last write reached
// ArgoCD but not the database. It writes nothing when there is no
// Application or when the Application is not ours, and never deletes.
func (m *Manager) keepManual(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, i store.Instance, w *clusterWork) error {
	name := cl.Name + "-" + i.Instance
	live, found := w.apps[name]
	var err error
	if !found || autoSyncs(live) {
		live, err = c.GetApplication(ctx, name, inst.Namespace, onboard.ProjectName(cl.Name))
	}
	if errors.Is(err, argocd.ErrNotFound) {
		return m.showForeignApp(ctx, cl, i, nil)
	}
	if err != nil {
		return err
	}
	foreign := checkApp(live)
	if err := m.showForeignApp(ctx, cl, i, foreign); err != nil || foreign != nil {
		return errors.Join(foreign, err)
	}
	if !autoSyncs(live) {
		return nil
	}
	// The row's own spec, without auto-sync. When the row cannot be built
	// (a version the catalog no longer has), only auto-sync changes.
	manual := live
	manual.Status = api.ApplicationStatus{}
	if desired, _, _, err := m.d.Instances.Desired(ctx, cl, i, inst.Namespace); err == nil {
		manual = desired
	}
	manual = withoutAutoSync(manual)
	return m.targetCall(ctx, c, w, func() error {
		_, err := m.d.Store.IfClusterReady(ctx, cl.Name, func() error {
			_, err := c.UpsertApplication(ctx, manual)
			return err
		})
		return err
	})
}

func autoSyncs(app api.Application) bool {
	return app.Spec.SyncPolicy != nil && app.Spec.SyncPolicy.Automated != nil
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
