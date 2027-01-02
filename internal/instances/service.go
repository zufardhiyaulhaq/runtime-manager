// Package instances holds the write rules for addon instances (spec §8) and
// turns accepted writes into Operations for the reconciler.
package instances

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/nschart"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/values"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/driver/argocdhelm"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Error is a refused write with its HTTP status.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

func fail(status int, format string, a ...any) error {
	return &Error{Status: status, Msg: fmt.Sprintf(format, a...)}
}

// PutRequest is the body of PUT and :preview.
type PutRequest struct {
	Addon     string         `json:"addon"`
	Version   string         `json:"version"`
	Namespace string         `json:"namespace"`
	Values    map[string]any `json:"values"`
}

// Preview is what :preview returns.
type Preview struct {
	Values          map[string]any     `json:"values"`
	Application     argocd.Application `json:"application"`
	RequiredSecrets []store.SecretRef  `json:"required_secrets"`
	Warnings        []string           `json:"warnings"`
	// ValuesError says why a write of these values is refused. Only a preview with
	// PreviewOptions.AllowInvalid has it.
	ValuesError string `json:"values_error,omitempty"`
}

// PreviewOptions changes how Preview treats a request.
type PreviewOptions struct {
	// AllowInvalid answers with the merged values and ValuesError when the values do not
	// match the schema. Every other write rule still refuses the request.
	AllowInvalid bool
}

// Service applies the write rules.
type Service struct {
	Store   *store.Store
	Drivers map[string]adapter.Driver
	// AppNamespace gives the namespace Applications live in for an ArgoCD instance.
	AppNamespace func(ctx context.Context, argocdInstance string) (string, error)
	// NamespaceChart is the chart of the <cluster>-namespaces Application.
	// The zero value means nschart.Default().
	NamespaceChart nschart.Chart
}

// namespaceChart returns the chart the namespaces Application uses.
func (s *Service) namespaceChart() nschart.Chart {
	if s.NamespaceChart.RepoURL == "" {
		return nschart.Default()
	}
	return s.NamespaceChart
}

// ProjectRepos returns the repos every AppProject must accept: the chart repos
// of the catalog and the namespace chart repo. The list is sorted and has each
// repo once, so the AppProject compares equal from one pass to the next.
func (s *Service) ProjectRepos(ctx context.Context) ([]string, error) {
	repos, err := s.Store.CatalogRepoURLs(ctx)
	if err != nil {
		return nil, err
	}
	repos = append(slices.Clone(repos), s.namespaceChart().RepoURL)
	slices.Sort(repos)
	return slices.Compact(repos), nil
}

// PutOptions changes how Put treats a write.
type PutOptions struct {
	// Check, when set, runs first in the transaction of the write. Its error refuses
	// the write, and Put returns it as it is.
	Check func(*store.Tx) error
}

// plan is a checked write.
type plan struct {
	cluster  store.Cluster
	addon    store.Addon
	version  store.AddonVersion
	existing *store.Instance
	next     store.Instance
	values   map[string]any
	app      argocd.Application
	// valuesError is why the schema refuses values. Only ruleOptions.allowInvalid lets
	// such a plan through.
	valuesError string
}

// ruleOptions skips one rule each. The zero value runs every write rule.
type ruleOptions struct {
	// adopting skips the rule that an IMPORTED row refuses writes.
	adopting bool
	// allowInvalid skips the rule that the values match the schema. It is for a preview
	// only: such a plan must never be written.
	allowInvalid bool
}

// kind is the Operation kind of the write: an update changes an enabled
// instance, anything else is an install.
func (pl *plan) kind() string {
	if pl.existing != nil && pl.existing.Desired {
		return store.KindUpdate
	}
	return store.KindInstall
}

// The managed namespaces are one Application, <cluster>-namespaces, from the
// built-in chart (Service.NamespaceChart). The instance name is reserved for it.
const (
	NamespacesInstance        = "namespaces"
	NamespacesAddon           = nschart.AddonName
	namespacesTargetNamespace = "default"
	// namespacesDriver is the driver that builds the namespaces Application.
	namespacesDriver = "argocd-helm"
)

// writeRules runs the catalog, version, schema and cluster rules in order, without the
// ones that opts skips, and builds the result. It writes nothing.
func (s *Service) writeRules(ctx context.Context, clusterName, name string, req PutRequest, opts ruleOptions) (*plan, error) {
	if name == NamespacesInstance {
		return nil, fail(http.StatusUnprocessableEntity, "instance name %s is reserved", name)
	}
	cl, err := s.Store.GetCluster(ctx, clusterName)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fail(http.StatusNotFound, "cluster %s does not exist", clusterName)
	}
	if err != nil {
		return nil, err
	}
	if cl.State != store.ClusterReady {
		return nil, fail(http.StatusConflict, "cluster %s is %s, not READY", clusterName, cl.State)
	}
	if !validate.DNSLabel(name) {
		return nil, fail(http.StatusUnprocessableEntity, "instance name %q must be a DNS label", name)
	}
	ad, err := s.Store.GetAddon(ctx, req.Addon)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fail(http.StatusUnprocessableEntity, "addon %q does not exist", req.Addon)
	}
	if err != nil {
		return nil, err
	}
	var ver store.AddonVersion
	if req.Version == "" {
		ver, err = s.Store.GetDefaultVersion(ctx, ad.Name)
		if errors.Is(err, store.ErrNotFound) {
			return nil, fail(http.StatusUnprocessableEntity, "addon %s has no default version; give a version", ad.Name)
		}
	} else {
		ver, err = s.Store.GetAddonVersion(ctx, ad.Name, req.Version)
		if errors.Is(err, store.ErrNotFound) {
			return nil, fail(http.StatusUnprocessableEntity, "addon %s has no version %s", ad.Name, req.Version)
		}
	}
	if err != nil {
		return nil, err
	}
	if ver.Status != "available" && ver.Status != "default" {
		return nil, fail(http.StatusUnprocessableEntity, "version %s of %s is %s; it takes no new installs", ver.Version, ad.Name, ver.Status)
	}
	if err := k8sFits(ver, cl.K8sVersion); err != nil {
		return nil, err
	}
	all, err := s.Store.ClusterInstances(ctx, cl.Name)
	if err != nil {
		return nil, err
	}
	var existing *store.Instance
	enabled := map[string]bool{}
	for i := range all {
		if all[i].Instance == name {
			existing = &all[i]
			continue
		}
		if all[i].Desired {
			enabled[all[i].Addon] = true
		}
	}
	for _, dep := range ad.DependsOn {
		if !enabled[dep] {
			return nil, fail(http.StatusUnprocessableEntity, "addon %s depends on %q, which has no enabled instance on cluster %s", ad.Name, dep, cl.Name)
		}
	}
	ns := req.Namespace
	if ns == "" {
		ns = ad.TargetNamespace
		if existing != nil {
			ns = existing.Namespace
		}
	}
	if !validate.DNSLabel(ns) {
		return nil, fail(http.StatusUnprocessableEntity, "namespace %q must be a DNS label", ns)
	}
	if existing != nil && existing.ManagementMode == "IMPORTED" && !opts.adopting {
		return nil, fail(http.StatusConflict, "instance %s is IMPORTED; adopt first", name)
	}
	// The Application of a disabled instance stays until its uninstall
	// succeeds (observed == generation). Until then a new addon or namespace
	// would rewrite that Application and prune the old release.
	if existing != nil && (existing.Desired || existing.ObservedGeneration != existing.Generation) &&
		(existing.Addon != ad.Name || existing.Namespace != ns) {
		return nil, fail(http.StatusConflict, "instance %s runs addon %s in namespace %s; changing the addon or namespace would move the release: uninstall first",
			name, existing.Addon, existing.Namespace)
	}
	sch, err := values.CompileSchema(ver.ValuesSchema)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, "version %s has a bad values_schema: %v", ver.Version, err)
	}
	freeform := len(sch.Outside(req.Values)) > 0
	overlays, err := s.Store.AllOverlays(ctx, ad.Name)
	if err != nil {
		return nil, err
	}
	var layers []values.Overlay
	for _, o := range overlays {
		ok, err := values.Matches(o.Selector, cl.Labels)
		if err != nil {
			return nil, fail(http.StatusUnprocessableEntity, "overlay %s: %v", o.Name, err)
		}
		if ok {
			layers = append(layers, values.Overlay{Name: o.Name, Priority: o.Priority, Values: o.Values})
		}
	}
	final, err := values.Build(values.BuildInput{
		Defaults: ver.DefaultValues, Overlays: layers, Instance: req.Values, Schema: sch,
		Vars: values.Vars{Cluster: values.ClusterVars{Name: cl.Name, Labels: cl.Labels}, Instance: name, Namespace: ns},
	})
	var valuesError string
	if err != nil {
		refused := fail(http.StatusUnprocessableEntity, "values: %v", err)
		var se *values.SchemaError
		if !opts.allowInvalid || !errors.As(err, &se) {
			return nil, refused
		}
		valuesError = refused.Error()
	}
	drv, ok := s.Drivers[ad.Type]
	if !ok {
		return nil, fail(http.StatusUnprocessableEntity, "addon type %q has no driver", ad.Type)
	}
	gen := int64(1)
	// An instance keeps its Helm release name for good (an adopted one has
	// the name another tool gave it).
	var release string
	if existing != nil {
		gen = existing.Generation + 1
		release = existing.ReleaseName
	}
	appNS := "argocd"
	if s.AppNamespace != nil {
		if appNS, err = s.AppNamespace(ctx, cl.ArgoCDInstance); err != nil {
			return nil, err
		}
	}
	if _, err := argocdhelm.ApplicationName(cl.Name, name); err != nil {
		return nil, fail(http.StatusUnprocessableEntity, "%v", err)
	}
	app, err := drv.Application(DriverInput(cl, name, ns, appNS, release, ver, final, gen))
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, "%v", err)
	}
	vals := req.Values
	if vals == nil {
		vals = map[string]any{}
	}
	return &plan{
		cluster: cl, addon: ad, version: ver, existing: existing, values: final, app: app, valuesError: valuesError,
		next: store.Instance{Cluster: cl.Name, Instance: name, Addon: ad.Name, Namespace: ns, Version: ver.Version,
			Values: vals, Freeform: freeform, Desired: true, Generation: gen, ReleaseName: release},
	}, nil
}

// DriverInput converts store rows into what a Driver needs. release is the
// row's release_name; empty means the instance name.
func DriverInput(cl store.Cluster, instance, ns, appNS, release string, v store.AddonVersion, vals map[string]any, gen int64) adapter.DriverInput {
	return adapter.DriverInput{
		Cluster: cl.Info(), Instance: instance, Namespace: ns, AppNamespace: appNS, ReleaseName: release, Values: vals, Generation: gen,
		Version: adapter.AddonVersion{
			Addon: v.Addon, Version: v.Version,
			Artifact: adapter.Artifact{RepoURL: v.Artifact.RepoURL, Chart: v.Artifact.Chart, TargetRevision: v.Artifact.TargetRevision},
			ArgoCD:   adapter.ArgoCDOptions{SyncOptions: v.ArgoCD.SyncOptions, IgnoreDifferences: v.ArgoCD.IgnoreDifferences, SyncWave: v.ArgoCD.SyncWave},
		},
	}
}

// k8sFits checks the version's Kubernetes range against the cluster.
func k8sFits(v store.AddonVersion, clusterVersion string) error {
	if v.K8sMin == "" && v.K8sMax == "" {
		return nil
	}
	cv, ok := minor(clusterVersion)
	if !ok {
		return fail(http.StatusUnprocessableEntity, "version %s needs Kubernetes %s..%s and the cluster's Kubernetes version is not known yet", v.Version, v.K8sMin, v.K8sMax)
	}
	if lo, ok := minor(v.K8sMin); ok && cv < lo {
		return fail(http.StatusUnprocessableEntity, "version %s needs Kubernetes >= %s; the cluster runs %s", v.Version, v.K8sMin, clusterVersion)
	}
	if hi, ok := minor(v.K8sMax); ok && cv > hi {
		return fail(http.StatusUnprocessableEntity, "version %s needs Kubernetes <= %s; the cluster runs %s", v.Version, v.K8sMax, clusterVersion)
	}
	return nil
}

// minor turns "v1.30.2" or "1.30" into 1*1000+30.
func minor(s string) (int, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	parts := strings.SplitN(s, ".", 3)
	if len(parts) < 2 {
		return 0, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	mn, err2 := strconv.Atoi(strings.TrimRight(parts[1], "+"))
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return maj*1000 + mn, true
}

// Fits reports whether a version's range allows the cluster version (for warnings).
func Fits(v store.AddonVersion, clusterVersion string) bool {
	return k8sFits(v, clusterVersion) == nil
}

func sameSpec(cur store.Instance, next store.Instance) bool {
	norm := func(m map[string]any) any {
		b, _ := json.Marshal(m)
		var v any
		_ = json.Unmarshal(b, &v)
		return v
	}
	return cur.Desired && cur.Addon == next.Addon && cur.Namespace == next.Namespace && cur.Version == next.Version &&
		reflect.DeepEqual(norm(cur.Values), norm(next.Values))
}

// clusterReady checks, inside the write's transaction, that the cluster is
// still READY, and holds a share lock on its row until the write commits. An
// offboard start (which locks the row for update) therefore either sees this
// write or runs first and makes it fail here.
func clusterReady(tx *store.Tx, cluster string) error {
	state, err := tx.ClusterState(cluster)
	if errors.Is(err, store.ErrNotFound) {
		return fail(http.StatusNotFound, "cluster %s does not exist", cluster)
	}
	if err != nil {
		return err
	}
	if state != store.ClusterReady {
		return fail(http.StatusConflict, "cluster %s is %s, not READY", cluster, state)
	}
	return nil
}

// Put creates or changes an instance. op is nil when nothing changed.
func (s *Service) Put(ctx context.Context, actor, cluster, name string, req PutRequest, ifMatch *int64, opts PutOptions) (inst store.Instance, op *store.Operation, created bool, err error) {
	pl, err := s.writeRules(ctx, cluster, name, req, ruleOptions{})
	if err != nil {
		return inst, nil, false, err
	}
	if pl.existing != nil {
		if ifMatch == nil {
			return inst, nil, false, fail(http.StatusPreconditionRequired, "instance %s exists; send If-Match with its ETag", name)
		}
		if *ifMatch != pl.existing.RV {
			return inst, nil, false, store.ErrConflict
		}
		if sameSpec(*pl.existing, pl.next) {
			return *pl.existing, nil, false, nil
		}
	} else if ifMatch != nil {
		return inst, nil, false, store.ErrConflict
	}
	kind := pl.kind()
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		if opts.Check != nil {
			if err := opts.Check(tx); err != nil {
				return err
			}
		}
		var err error
		if inst, err = s.commitPut(tx, actor, kind, pl); err != nil {
			return err
		}
		o, err := tx.CreateOperation(store.Operation{Kind: kind, Cluster: cluster, Instance: name, TargetGeneration: inst.Generation, Actor: actor})
		if err != nil {
			return err
		}
		op = &o
		return nil
	})
	return inst, op, pl.existing == nil, err
}

// lockRow checks that the cluster is still READY (and holds a share lock on
// it), then locks the instance row and checks that it is still want, the row
// the write was checked against (nil: there was no row). It returns the
// locked row, zero when there is none. A changed row is ErrConflict.
func lockRow(tx *store.Tx, cluster, name string, want *store.Instance) (store.Instance, error) {
	if err := clusterReady(tx, cluster); err != nil {
		return store.Instance{}, err
	}
	cur, err := tx.GetInstanceForUpdate(cluster, name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		if want != nil {
			return store.Instance{}, store.ErrConflict
		}
		return store.Instance{}, nil
	case err != nil:
		return store.Instance{}, err
	case want == nil || cur.RV != want.RV:
		return store.Instance{}, store.ErrConflict
	}
	return cur, nil
}

// commitPut writes a checked install or update inside tx: it locks the row,
// ends the running Operation of the instance and writes the row and its audit
// entry. Put and Adopt both use it.
func (s *Service) commitPut(tx *store.Tx, actor, kind string, pl *plan) (store.Instance, error) {
	cluster, name := pl.next.Cluster, pl.next.Instance
	cur, err := lockRow(tx, cluster, name, pl.existing)
	if err != nil {
		return store.Instance{}, err
	}
	if err := tx.SupersedeRunning(cluster, name); err != nil {
		return store.Instance{}, err
	}
	next := pl.next
	if pl.existing != nil {
		next.RV = cur.RV
	}
	inst, err := tx.PutInstance(next)
	if err != nil {
		return store.Instance{}, err
	}
	var before any
	if pl.existing != nil {
		before = pl.existing
	}
	return inst, tx.Audit(store.AuditEntry{Actor: actor, Action: kind, ObjectKind: "instance", ObjectKey: cluster + "/" + name, Before: before, After: inst})
}

// Preview runs the rules for req and writes nothing.
func (s *Service) Preview(ctx context.Context, cluster, name string, req PutRequest, opts PreviewOptions) (Preview, error) {
	pl, err := s.writeRules(ctx, cluster, name, req, ruleOptions{allowInvalid: opts.AllowInvalid})
	if err != nil {
		return Preview{}, err
	}
	secrets := pl.version.RequiresSecrets
	if secrets == nil {
		secrets = []store.SecretRef{}
	}
	return Preview{Values: pl.values, Application: pl.app, RequiredSecrets: secrets, Warnings: []string{}, ValuesError: pl.valuesError}, nil
}

// Delete disables an instance and starts its uninstall.
func (s *Service) Delete(ctx context.Context, actor, cluster, name string, ifMatch int64) (*store.Operation, error) {
	cur, err := s.Store.GetInstance(ctx, cluster, name)
	if err != nil {
		return nil, err
	}
	if cur.ManagementMode == "IMPORTED" {
		return nil, fail(http.StatusConflict, "instance %s is IMPORTED; adopt first", name)
	}
	if cur.RV != ifMatch {
		return nil, store.ErrConflict
	}
	if !cur.Desired {
		// The uninstall was accepted already.
		if op, err := s.Store.RunningOperation(ctx, cluster, name); err != nil || op != nil {
			return op, err
		}
		if cur.ObservedGeneration == cur.Generation {
			return nil, fail(http.StatusConflict, "instance %s is already uninstalled", name)
		}
		// The last uninstall ended without removing the Application: retry it.
		return s.retryUninstall(ctx, actor, cur)
	}
	if err := s.dependents(ctx, cur); err != nil {
		return nil, err
	}
	var o store.Operation
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		inst, err := s.commitDelete(tx, actor, cur)
		if err != nil {
			return err
		}
		o, err = tx.CreateOperation(store.Operation{Kind: store.KindUninstall, Cluster: cluster, Instance: name, TargetGeneration: inst.Generation, Actor: actor})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// dependents refuses to remove the last enabled instance of an addon that
// other enabled instances depend on.
func (s *Service) dependents(ctx context.Context, cur store.Instance) error {
	all, err := s.Store.ClusterInstances(ctx, cur.Cluster)
	if err != nil {
		return err
	}
	for _, i := range all {
		if i.Instance != cur.Instance && i.Desired && i.Addon == cur.Addon {
			return nil // another instance still gives the addon
		}
	}
	var dependents []string
	for _, i := range all {
		if i.Instance == cur.Instance || !i.Desired {
			continue
		}
		ad, err := s.Store.GetAddon(ctx, i.Addon)
		if err != nil {
			return err
		}
		for _, d := range ad.DependsOn {
			if d == cur.Addon {
				dependents = append(dependents, i.Instance)
			}
		}
	}
	if len(dependents) > 0 {
		return fail(http.StatusConflict, "instances %s depend on addon %s; uninstall them first", strings.Join(dependents, ", "), cur.Addon)
	}
	return nil
}

// commitDelete disables the instance inside tx: it locks the row and checks
// it is still want, ends the running Operation of the instance, and writes
// desired=false at the next generation with its audit entry.
func (s *Service) commitDelete(tx *store.Tx, actor string, want store.Instance) (store.Instance, error) {
	locked, err := lockRow(tx, want.Cluster, want.Instance, &want)
	if err != nil {
		return store.Instance{}, err
	}
	if err := tx.SupersedeRunning(want.Cluster, want.Instance); err != nil {
		return store.Instance{}, err
	}
	next := locked
	next.Desired = false
	next.Generation++
	after, err := tx.PutInstance(next)
	if err != nil {
		return store.Instance{}, err
	}
	return after, tx.Audit(store.AuditEntry{Actor: actor, Action: "uninstall", ObjectKind: "instance", ObjectKey: want.Cluster + "/" + want.Instance, Before: want, After: after})
}

// Desired builds the Application an existing instance row should have. It
// applies no write rules: the row was accepted when it was written. Overlay
// or catalog changes since then show up here.
func (s *Service) Desired(ctx context.Context, cl store.Cluster, i store.Instance, appNS string) (argocd.Application, store.Addon, store.AddonVersion, error) {
	ad, err := s.Store.GetAddon(ctx, i.Addon)
	if err != nil {
		return argocd.Application{}, ad, store.AddonVersion{}, err
	}
	ver, err := s.Store.GetAddonVersion(ctx, i.Addon, i.Version)
	if err != nil {
		return argocd.Application{}, ad, ver, fmt.Errorf("version %s of %s: %w", i.Version, i.Addon, err)
	}
	sch, err := values.CompileSchema(ver.ValuesSchema)
	if err != nil {
		return argocd.Application{}, ad, ver, err
	}
	overlays, err := s.Store.AllOverlays(ctx, ad.Name)
	if err != nil {
		return argocd.Application{}, ad, ver, err
	}
	var layers []values.Overlay
	for _, o := range overlays {
		if ok, err := values.Matches(o.Selector, cl.Labels); err == nil && ok {
			layers = append(layers, values.Overlay{Name: o.Name, Priority: o.Priority, Values: o.Values})
		}
	}
	final, err := values.Build(values.BuildInput{
		Defaults: ver.DefaultValues, Overlays: layers, Instance: i.Values, Schema: sch,
		Vars: values.Vars{Cluster: values.ClusterVars{Name: cl.Name, Labels: cl.Labels}, Instance: i.Instance, Namespace: i.Namespace},
	})
	if err != nil {
		return argocd.Application{}, ad, ver, err
	}
	drv, ok := s.Drivers[ad.Type]
	if !ok {
		return argocd.Application{}, ad, ver, fmt.Errorf("addon type %q has no driver", ad.Type)
	}
	app, err := drv.Application(DriverInput(cl, i.Instance, i.Namespace, appNS, i.ReleaseName, ver, final, i.Generation))
	if err != nil {
		return app, ad, ver, err
	}
	// The label is how the reconciler knows its own Applications, so it must
	// not depend on the driver.
	labels := map[string]string{}
	maps.Copy(labels, app.Metadata.Labels)
	labels[argocdhelm.LabelManagedBy] = "runtime-manager"
	app.Metadata.Labels = labels
	return app, ad, ver, nil
}

// retryUninstall starts a new uninstall Operation for the current generation
// of a disabled instance whose last uninstall failed.
func (s *Service) retryUninstall(ctx context.Context, actor string, cur store.Instance) (*store.Operation, error) {
	var op store.Operation
	err := s.Store.InTx(ctx, func(tx *store.Tx) error {
		if err := clusterReady(tx, cur.Cluster); err != nil {
			return err
		}
		locked, err := tx.GetInstanceForUpdate(cur.Cluster, cur.Instance)
		if err != nil {
			return err
		}
		if locked.RV != cur.RV {
			return store.ErrConflict
		}
		if err := tx.SupersedeRunning(cur.Cluster, cur.Instance); err != nil {
			return err
		}
		if op, err = tx.CreateOperation(store.Operation{Kind: store.KindUninstall, Cluster: cur.Cluster, Instance: cur.Instance, TargetGeneration: locked.Generation, Actor: actor}); err != nil {
			return err
		}
		return tx.Audit(store.AuditEntry{Actor: actor, Action: "uninstall", ObjectKind: "instance", ObjectKey: cur.Cluster + "/" + cur.Instance, Before: cur, After: locked})
	})
	if err != nil {
		return nil, err
	}
	return &op, nil
}

// NamespacesApp builds the <cluster>-namespaces Application from the cluster's
// namespace rows: the built-in chart (Service.NamespaceChart), with the desired
// rows as chart values, sorted by name. It reads nothing from the catalog. It
// sets the namespace list after the driver ran: labels and annotations are the
// user's text and must not pass through the template renderer.
func (s *Service) NamespacesApp(ctx context.Context, cl store.Cluster, rows []store.Namespace, appNS string) (argocd.Application, error) {
	chart := s.namespaceChart()
	ver := store.AddonVersion{
		Addon: NamespacesAddon, Version: chart.TargetRevision,
		Artifact: store.Artifact{RepoURL: chart.RepoURL, Chart: chart.Chart, TargetRevision: chart.TargetRevision},
	}
	list := []any{}
	for _, n := range rows { // rows come sorted by name
		if !n.Desired {
			continue
		}
		list = append(list, map[string]any{"name": n.Name, "labels": stringMap(n.Labels), "annotations": stringMap(n.Annotations)})
	}
	drv, ok := s.Drivers[namespacesDriver]
	if !ok {
		return argocd.Application{}, fmt.Errorf("the namespaces Application needs the %s driver, and it is not loaded", namespacesDriver)
	}
	app, err := drv.Application(DriverInput(cl, NamespacesInstance, namespacesTargetNamespace, appNS, "", ver, map[string]any{}, 1))
	if err != nil {
		return argocd.Application{}, err
	}
	// As in Desired: the label is how the reconciler knows its own
	// Applications, so it must not depend on the driver.
	labels := map[string]string{}
	maps.Copy(labels, app.Metadata.Labels)
	labels[argocdhelm.LabelManagedBy] = "runtime-manager"
	app.Metadata.Labels = labels
	if app.Spec.Source.Helm == nil {
		return argocd.Application{}, fmt.Errorf("chart %s: the driver set no Helm values", chart.Chart)
	}
	vals := map[string]any{}
	for k, v := range app.Spec.Source.Helm.ValuesObject {
		vals[k] = v
	}
	vals["namespaces"] = list
	app.Spec.Source.Helm.ValuesObject = vals
	// Namespace safety must not depend on the chart or the driver: this
	// Application never prunes, so a namespace removed from the service
	// stays on the cluster.
	if sp := app.Spec.SyncPolicy; sp != nil && sp.Automated != nil {
		auto := *sp.Automated
		auto.Prune = false
		policy := *sp
		policy.Automated = &auto
		app.Spec.SyncPolicy = &policy
	}
	return app, nil
}

func stringMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
