package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterops"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	rmotel "github.com/zufardhiyaulhaq/runtime-manager/internal/otel"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// endSpan marks the span failed when err is set, and ends it. The error text
// is not put on the span: it can hold anything.
func endSpan(span trace.Span, err error) {
	if err != nil {
		span.SetStatus(codes.Error, "")
	}
	span.End()
}

// spanOperation puts the id of the Operation this step works on, if any, on
// the instance span.
func spanOperation(ctx context.Context, op *store.Operation) {
	if op != nil {
		trace.SpanFromContext(ctx).SetAttributes(rmotel.OperationID.String(op.ID))
	}
}

// pass reconciles every READY cluster of one ArgoCD instance and moves every
// OFFBOARDING one toward OFFBOARDED. Only a READY cluster gets the instance
// logic, the project upsert and the credential refresh.
func (m *Manager) pass(ctx context.Context, name string) (err error) {
	ctx, span := rmotel.Tracer().Start(ctx, "reconcile.pass", trace.WithAttributes(rmotel.ArgoCDInstance.String(name)))
	defer func() { endSpan(span, err) }()
	inst, err := m.d.Registry.Get(ctx, name)
	if err != nil {
		return err
	}
	// Sets the breaker gauge from the row, and notices a reset.
	if _, err := m.syncBreaker(ctx, name); err != nil {
		return err
	}
	c := m.d.NewArgoCD(inst)
	clusters, err := m.d.Store.ClustersOf(ctx, name)
	if err != nil {
		return err
	}
	repos, err := m.d.Instances.ProjectRepos(ctx)
	if err != nil {
		return err
	}
	p := &passWork{c: c, inst: inst, repos: repos, slots: m.newPushSlots()}
	// Every cluster record of the instance, read at most once per pass. A
	// failure is logged here, once for all clusters that need the list.
	p.records = sync.OnceValues(func() ([]api.Cluster, error) {
		recs, err := c.ListClusters(ctx, "", "")
		if err != nil && ctx.Err() == nil {
			m.d.Logger.Warn("reconciler: list the cluster records", "argocd", name, "err", err)
		}
		return recs, err
	})
	var ready []string
	for _, cl := range clusters {
		if cl.State == store.ClusterReady {
			ready = append(ready, cl.Name)
		}
	}
	m.forgetStopped(name, ready)
	var (
		mu            sync.Mutex // guards the rest
		tried, failed int
		last          error    // of a cluster that failed as a whole
		offboards     []string // the OFFBOARDING clusters that failed as a whole
		wide          error    // the first that is workerWide
	)
	eachCluster(ctx, m.clusterLimit(), clusters, func(cl store.Cluster) bool {
		did, err := m.clusterPass(ctx, p, cl)
		mu.Lock()
		defer mu.Unlock()
		if did {
			tried++
		}
		switch {
		case workerWide(err):
			if wide == nil {
				wide = err
			}
			return false
		case isClusterError(err):
			failed, last = failed+1, err
			if cl.State == store.ClusterOffboarding {
				offboards = append(offboards, cl.Name)
			}
		}
		return true
	})
	if err := ctx.Err(); err != nil {
		return err // this replica stops: that says nothing about ArgoCD
	}
	if wide != nil {
		// Now, after the last cluster ended: it may have written a state.
		_ = m.d.Store.SetInstancesUnknown(ctx, ready)
		return wide
	}
	if failed > 0 && failed == tried {
		return fmt.Errorf("%w: %w", errEveryCluster, last)
	}
	// ArgoCD works, so the time of these offboards counts.
	for _, name := range offboards {
		op, err := m.d.Store.RunningClusterOperation(ctx, name, approval.KindOffboard)
		if err == nil && op != nil {
			err = m.progress(ctx, op, op.Message, "")
		}
		if err != nil {
			m.d.Logger.Warn("reconciler: offboard", "cluster", name, "err", err)
		}
	}
	return nil
}

// passWork is what the clusters of one pass share. They are worked on in
// parallel, so nothing in it changes.
type passWork struct {
	c       *argocd.Client
	inst    adapter.ArgoCDInstance
	repos   []string
	slots   pushSlots
	records func() ([]api.Cluster, error)
}

// clusterPass does the work of one cluster in a pass. Every error is logged
// here, except one that is workerWide. did is false when the cluster had no work
// that needs ArgoCD: it then says nothing about ArgoCD.
func (m *Manager) clusterPass(ctx context.Context, p *passWork, cl store.Cluster) (did bool, err error) {
	switch cl.State {
	case store.ClusterOffboarding:
		op, err := m.d.Store.RunningClusterOperation(ctx, cl.Name, approval.KindOffboard)
		if err == nil && op != nil {
			did = true
			err = m.offboard(ctx, p.c, p.inst, cl, op)
		}
		if err != nil && !workerWide(err) {
			m.d.Logger.Warn("reconciler: offboard", "cluster", cl.Name, "err", err)
		}
		return did, err
	case store.ClusterReady:
	default:
		return false, nil
	}
	// A refresh problem is shown on the cluster and logged here, once
	// per pass. It never stops the instance work or the worker.
	if err := m.refresh(ctx, p.c, cl, p.slots); err != nil && ctx.Err() == nil {
		m.d.Logger.Warn("reconciler: refresh credentials", "cluster", cl.Name, "err", err)
	}
	if err := m.checkRecords(ctx, p.records, cl); err != nil && ctx.Err() == nil {
		m.d.Logger.Warn("reconciler: check for other cluster records", "cluster", cl.Name, "err", err)
	}
	err = m.cluster(ctx, p.c, p.inst, cl, p.repos)
	if workerWide(err) {
		return true, err
	}
	if err != nil {
		m.d.Logger.Warn("reconciler: cluster", "cluster", cl.Name, "err", err)
	}
	if isClusterError(err) {
		_ = m.d.Store.SetInstancesUnknown(ctx, []string{cl.Name})
	}
	if err := m.endpoint(ctx, cl, p.slots); err != nil && ctx.Err() == nil {
		m.d.Logger.Warn("reconciler: endpoint change", "cluster", cl.Name, "err", err)
	}
	if isNotOurs(err) || isClusterError(err) {
		// The project is someone else's, and so are the Applications in it:
		// they are not orphans. Or ArgoCD cannot work on this cluster now.
		return true, err
	}
	// A list problem is logged here and never stops the pass.
	if err := m.orphans(ctx, p.c, p.inst, cl); err != nil && ctx.Err() == nil {
		m.d.Logger.Warn("reconciler: orphan scan", "cluster", cl.Name, "err", err)
	}
	return true, err
}

// cluster does the project and Application work of one READY cluster. When
// the AppProject is not ours it changes nothing and returns a notOurs error. A
// failure of ArgoCD itself before the first instance is a clusterError. After
// that an error is about one object: it is logged here, unless it is workerWide.
func (m *Manager) cluster(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, repos []string) error {
	now := m.d.Now()
	if cl.K8sVersion == "" || cl.K8sCheckedAt == nil || now.Sub(*cl.K8sCheckedAt) >= time.Hour {
		// A list, not a GET by name: ArgoCD answers 403 for a name it does
		// not have. An empty list means "not there yet". The list is
		// filtered by server in ArgoCD (the record key, so at most one
		// record), not the whole list for each cluster. The name is
		// checked here, so a record of another cluster is never read.
		recs, err := c.ListClusters(ctx, cl.Name, cl.Endpoint.Server)
		if err != nil {
			return aboutCluster(err)
		}
		for _, rec := range recs {
			if rec.Info.ServerVersion == "" {
				continue
			}
			if err := m.d.Store.SetK8sVersion(ctx, cl.Name, rec.Info.ServerVersion); err != nil {
				return err
			}
			cl.K8sVersion = rec.Info.ServerVersion
			break
		}
	}
	want := onboard.Project(cl.Name, repos)
	got, found, err := c.FindProject(ctx, want.Metadata.Name)
	if err != nil {
		return aboutCluster(err)
	}
	if found && !onboard.ManagedByUs(got.Metadata) {
		return m.foreignProject(ctx, cl)
	}
	if err := m.clearProjectError(ctx, cl); err != nil {
		return err
	}
	if !found || !sameJSON(got.Spec, want.Spec) {
		// Only while the cluster is still READY: an offboard may have
		// started since the pass read it (Review Focus 4).
		ran, err := m.d.Store.IfClusterReady(ctx, cl.Name, func() error {
			_, err := c.UpsertProject(ctx, want)
			return err
		})
		if err != nil {
			return aboutCluster(err)
		}
		if !ran {
			return nil
		}
	}
	list, err := m.d.Store.ClusterInstances(ctx, cl.Name)
	if err != nil {
		return err
	}
	namespaces, err := m.d.Store.ClusterNamespaces(ctx, cl.Name)
	if err != nil {
		return err
	}
	w := &clusterWork{cluster: cl.Name, project: want.Metadata.Name}
	// One list in place of a GET for each Application. It is read after the
	// rows. It is older than the work on the last instance, so it only tells
	// what needs no change (see listed).
	if len(list)+len(namespaces) > 0 {
		all, err := c.ListApplications(ctx, w.project)
		if err != nil {
			return aboutCluster(err)
		}
		w.apps = listed(all, w.project, inst.Namespace)
	}
	healthy := map[string]bool{}
	steps := make([]string, 0, len(list)+1)
	for _, i := range list {
		// Another tool runs an IMPORTED addon, and its health is not known here.
		// It counts as healthy for the addons that depend on it.
		if i.Desired && (i.Health == "Healthy" || i.ManagementMode == "IMPORTED") {
			healthy[i.Addon] = true
		}
		steps = append(steps, i.Instance)
	}
	steps = append(steps, instances.NamespacesInstance) // the last one
	first := m.firstStep(cl.Name, steps)
	for n := range steps {
		n = (first + n) % len(steps)
		w.step = steps[n]
		var err error
		if n == len(list) {
			if err = m.namespaces(ctx, c, inst, cl, namespaces, w); err != nil && !workerWide(err) {
				m.d.Logger.Warn("reconciler: namespaces", "cluster", cl.Name, "err", err)
			}
		} else if err = m.step(ctx, c, inst, cl, list[n], w, healthy); err != nil && !workerWide(err) {
			m.d.Logger.Warn("reconciler: instance", "cluster", cl.Name, "instance", steps[n], "err", err)
		}
		if workerWide(err) {
			return err
		}
	}
	m.setStopped(cl, w.stoppedAt)
	return nil
}

// step does the work of one instance, in its own span.
func (m *Manager) step(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, i store.Instance, w *clusterWork, healthy map[string]bool) (err error) {
	ctx, span := rmotel.Tracer().Start(ctx, "reconcile.instance",
		trace.WithAttributes(rmotel.Cluster.String(cl.Name), rmotel.Instance.String(i.Instance)))
	defer func() { endSpan(span, err) }()
	switch i.ManagementMode {
	case "MANAGED":
		return m.instance(ctx, c, inst, cl, i, w, healthy)
	case "IMPORTED":
		// Adopted when an adopt runs for it; kept manual otherwise.
		return m.imported(ctx, c, inst, cl, i, w)
	}
	return nil
}

// listed returns the Applications of a list that are in project, by name, in the
// namespace appNS. It is only for what a GET by name would also give: without
// appNS, a name that is there 2 times is left out.
//
// ArgoCD leaves out of a list what the token may not see. So an Application that
// is missing here is not gone: read it with a GET before you decide that. And the
// list is older than what you do with it: read an Application again before you
// change or delete it.
func listed(apps []api.Application, project, appNS string) map[string]api.Application {
	out := map[string]api.Application{}
	seen := map[string]int{}
	for _, a := range apps {
		if a.Spec.Project != project || (appNS != "" && a.Metadata.Namespace != appNS) {
			continue
		}
		out[a.Metadata.Name] = a
		seen[a.Metadata.Name]++
	}
	for name, n := range seen {
		if n > 1 {
			delete(out, name)
		}
	}
	return out
}

func (m *Manager) instance(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, i store.Instance, w *clusterWork, healthy map[string]bool) error {
	op, err := m.d.Store.RunningOperation(ctx, cl.Name, i.Instance)
	if err != nil {
		return err
	}
	if op != nil && op.TargetGeneration != i.Generation {
		op = nil // an older operation; SupersedeRunning normally ends it
	}
	spanOperation(ctx, op)
	err = m.apply(ctx, c, inst, cl, i, op, w, healthy)
	if err == nil || workerWide(err) {
		return err
	}
	// ArgoCD refused this one object (a bad source, a forbidden project) or
	// failed on it (it cannot reach the cluster), or the Application is not
	// ours: show it on the instance and let the Operation time out, but keep
	// going with the other instances.
	last := m.steadyError("instance/"+cl.Name+"/"+i.Instance, i.LastError, err, err.Error())
	_ = m.d.Store.SetInstanceStatus(ctx, cl.Name, i.Instance, store.InstanceStatus{State: i.State, Health: i.Health, LastError: last, Warnings: i.Warnings})
	msg, cause := refusal(err)
	if perr := m.progress(ctx, op, msg, cause); perr != nil {
		return perr
	}
	return err
}

// apply moves one instance one step toward its desired state.
func (m *Manager) apply(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, i store.Instance, op *store.Operation, w *clusterWork, healthy map[string]bool) error {
	project := onboard.ProjectName(cl.Name)
	appName := cl.Name + "-" + i.Instance
	if !i.Desired {
		return m.uninstall(ctx, c, inst, cl, i, op, w.apps, appName, project)
	}
	desired, ad, ver, err := m.d.Instances.Desired(ctx, cl, i, inst.Namespace)
	if err != nil {
		_ = m.d.Store.SetInstanceStatus(ctx, cl.Name, i.Instance, store.InstanceStatus{State: i.State, Health: i.Health, LastError: err.Error(), Warnings: i.Warnings})
		return m.progress(ctx, op, err.Error(), "")
	}
	for _, dep := range ad.DependsOn {
		if !healthy[dep] {
			_ = m.d.Store.SetInstanceStatus(ctx, cl.Name, i.Instance, store.InstanceStatus{State: store.StatePending, Health: i.Health, Warnings: i.Warnings})
			return m.progress(ctx, op, "waiting for "+dep+" to be healthy", "")
		}
	}
	live, ok, err := m.ensureApp(ctx, c, inst, cl, desired, w)
	if err != nil || !ok {
		return err
	}
	st := live.Status
	applied := st.Sync.Status == "Synced" && st.Health.Status == "Healthy" && sameJSON(st.Sync.ComparedTo.Source, desired.Spec.Source)
	if st.Health.Status == "Healthy" {
		healthy[i.Addon] = true
	}
	status := store.InstanceStatus{State: store.StateApplying, Health: st.Health.Status, LastError: argoMessage(st), Warnings: []string{}}
	if applied {
		status.State, status.ObservedGeneration, status.LastError = store.StateReady, i.Generation, ""
	}
	if cl.K8sVersion != "" && !instances.Fits(ver, cl.K8sVersion) {
		status.Warnings = []string{"incompatible"}
	}
	if err := m.d.Store.SetInstanceStatus(ctx, cl.Name, i.Instance, status); err != nil {
		return err
	}
	if op == nil {
		return nil
	}
	if applied {
		return m.d.Store.FinishOperation(ctx, op.ID, store.OpSucceeded, "synced and healthy")
	}
	return m.progress(ctx, op, fmt.Sprintf("sync %s, health %s", orDash(st.Sync.Status), orDash(st.Health.Status)), argoMessage(st))
}

// ensureApp makes the Application match desired, and returns the live one.
// It creates a missing Application and upserts one that differs, but only
// while the cluster is still READY: an offboard may have started since the
// pass read it (Review Focus 4). ok is false when it wrote nothing for that
// reason, and the caller must stop. An Application in our project that has no
// label of ours is never written: that is a notOurs error. One that is in
// w.apps and needs no change is not read again.
func (m *Manager) ensureApp(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, desired api.Application, w *clusterWork) (live api.Application, ok bool, err error) {
	live, _, ok, err = m.writeApp(ctx, c, inst, cl, desired, w, w.apps)
	return live, ok, err
}

// writeApp is ensureApp. wrote also reports that it created or upserted the
// Application in this call: live is then the object as it was before the
// write, and its status is about the old spec. apps is w.apps, or nil to read the
// Application in any case.
func (m *Manager) writeApp(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, desired api.Application, w *clusterWork, apps map[string]api.Application) (live api.Application, wrote, ok bool, err error) {
	project := onboard.ProjectName(cl.Name)
	live, found := apps[desired.Metadata.Name]
	if !found || differs(desired, live) {
		live, err = c.GetApplication(ctx, desired.Metadata.Name, inst.Namespace, project)
	}
	if err == nil {
		err = checkApp(live)
	}
	var ran bool
	switch {
	case errors.Is(err, argocd.ErrNotFound):
		// Not found in our project. An app of this name may still exist in
		// another project: create without upsert so ArgoCD refuses to
		// overwrite it.
		err = m.targetCall(ctx, c, w, func() (err error) {
			ran, err = m.d.Store.IfClusterReady(ctx, cl.Name, func() error {
				_, err := c.CreateApplication(ctx, desired)
				return err
			})
			return err
		})
		if err != nil || !ran {
			return live, false, false, err
		}
		live = desired
		live.Status = api.ApplicationStatus{}
		wrote = true
	case err != nil:
		return live, false, false, err
	case differs(desired, live):
		err = m.targetCall(ctx, c, w, func() (err error) {
			ran, err = m.d.Store.IfClusterReady(ctx, cl.Name, func() error {
				_, err := c.UpsertApplication(ctx, desired)
				return err
			})
			return err
		})
		if err != nil || !ran {
			return live, false, false, err
		}
		wrote = true
	}
	return live, wrote, true, nil
}

// uninstall deletes the Application of a disabled instance, but only while an
// uninstall Operation runs: an Application is never deleted otherwise. One
// without our label is never deleted.
func (m *Manager) uninstall(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, i store.Instance, op *store.Operation, apps map[string]api.Application, appName, project string) error {
	if op == nil || op.Kind != approval.KindUninstall {
		return m.d.Store.SetInstanceStatus(ctx, cl.Name, i.Instance, store.InstanceStatus{State: store.StateDisabled, Warnings: []string{}})
	}
	app, found := apps[appName]
	var err error
	if !found || !beingDeleted(app) {
		app, err = c.GetApplication(ctx, appName, inst.Namespace, project)
	}
	if errors.Is(err, argocd.ErrNotFound) {
		if err := m.d.Store.SetInstanceStatus(ctx, cl.Name, i.Instance, store.InstanceStatus{State: store.StateDisabled, ObservedGeneration: i.Generation, Warnings: []string{}}); err != nil {
			return err
		}
		return m.d.Store.FinishOperation(ctx, op.ID, store.OpSucceeded, "uninstalled")
	}
	if err != nil {
		return err
	}
	if err := checkApp(app); err != nil {
		return err
	}
	if beingDeleted(app) {
		// ArgoCD took the delete and its finalizer still runs. A second
		// delete would add nothing, and the breaker would count it again.
		return m.progress(ctx, op, "waiting for ArgoCD to finish deleting "+appName, "")
	}
	ad, err := m.d.Store.GetAddon(ctx, i.Addon)
	if err != nil {
		return err
	}
	err = m.deleteApp(ctx, c, inst.Name, source{cluster: cl.Name}, appName, inst.Namespace, project, ad.UninstallPolicy != "orphan")
	if errors.Is(err, ErrBreakerTripped) {
		return m.progress(ctx, op, breakerMessage(inst.Name), "")
	}
	if err != nil && !errors.Is(err, argocd.ErrNotFound) {
		return err
	}
	return m.progress(ctx, op, "deleting the Application", "")
}

// progress sets a running operation's message, or fails it after the timeout.
// Call it when the pass worked on the operation, and not when ArgoCD as a whole
// failed: the timeout counts only the time between such calls, at most 2 intervals
// for each one. So the first call never fails the operation, and neither does an
// outage, a time without a token or a time without a leader.
func (m *Manager) progress(ctx context.Context, op *store.Operation, msg, cause string) error {
	return m.count(ctx, op, msg, cause, false)
}

// count is progress. With reset the time starts again at 0.
func (m *Manager) count(ctx context.Context, op *store.Operation, msg, cause string, reset bool) error {
	if op == nil {
		return nil
	}
	if cause != "" {
		msg += ": " + cause
	}
	active, err := m.d.Store.ProgressOperation(ctx, op.ID, msg, m.d.Now(), 2*m.d.Config.Interval, reset)
	if err != nil || active <= m.d.Config.OperationTimeout {
		return err
	}
	if op.Kind == approval.KindOffboard && clusterops.OffboardMode(op.Params) == clusterops.ModeUninstall {
		msg += "; if the cluster does not exist any more, " + clusterops.GoneRemedy(op.Cluster)
	}
	return m.d.Store.FinishOperation(ctx, op.ID, store.OpFailed, fmt.Sprintf("timed out after %s: %s", m.d.Config.OperationTimeout, msg))
}

// errorConditions are the Application condition types that mean something is
// wrong. Warnings such as SharedResourceWarning are left out.
var errorConditions = map[string]bool{
	"ComparisonError":  true,
	"InvalidSpecError": true,
	"SyncError":        true,
	"UnknownError":     true,
}

// argoMessage tells why an Application is not done: the health message or the
// failed operation message, then its error conditions as "<Type>: <Message>".
func argoMessage(st api.ApplicationStatus) string {
	var parts []string
	if st.Health.Message != "" {
		parts = append(parts, st.Health.Message)
	} else if st.OperationState != nil && st.OperationState.Phase != "Succeeded" && st.OperationState.Message != "" {
		parts = append(parts, st.OperationState.Message)
	}
	for _, c := range st.Conditions {
		if errorConditions[c.Type] {
			parts = append(parts, c.Type+": "+c.Message)
		}
	}
	return strings.Join(parts, "; ")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// differs compares the fields the driver sets: the spec, and our labels and
// annotations. Other metadata on the live object is left alone.
func differs(desired, live api.Application) bool {
	if !sameJSON(desired.Spec, live.Spec) {
		return true
	}
	for k, v := range desired.Metadata.Labels {
		if live.Metadata.Labels[k] != v {
			return true
		}
	}
	for k, v := range desired.Metadata.Annotations {
		if live.Metadata.Annotations[k] != v {
			return true
		}
	}
	return false
}

// sameJSON compares two values after a JSON round trip (so 2 == 2.0).
func sameJSON(a, b any) bool {
	var x, y any
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	_ = json.Unmarshal(ab, &x)
	_ = json.Unmarshal(bb, &y)
	return reflect.DeepEqual(x, y)
}
