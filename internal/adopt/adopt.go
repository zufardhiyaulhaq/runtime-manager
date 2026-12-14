package adopt

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Request is POST /v1/clusters/{c}:adopt. An empty env or provider, and a
// label that is not named, are not given: they come from the record's labels.
type Request struct {
	ArgoCDInstance string            `json:"argocd_instance"`
	Env            string            `json:"env"`
	Provider       string            `json:"provider"`
	Labels         map[string]string `json:"labels"`
}

// Plan is what an adopt would do: the answer of a dry run.
type Plan struct {
	Record        Candidate         `json:"record"`
	Env           string            `json:"env"`
	Provider      string            `json:"provider"`
	Labels        map[string]string `json:"labels"`
	Project       string            `json:"project"`
	ProjectExists bool              `json:"project_exists"`
	// AppsInProject are the Applications that are in the project already.
	AppsInProject []string `json:"apps_in_project"`
}

// Adopt makes runtime-manager manage the cluster of the ArgoCD record name
// (M7 design, section 4). It never writes the record and never reads its
// login: the only thing it makes in ArgoCD is the cluster's AppProject. It
// installs no addon.
//
// created is true when this call made the cluster READY. A READY adopted
// cluster that matches req is returned as it is, without a call to ArgoCD,
// also on a dry run. Any other dry run makes the same checks as the real call,
// returns a Plan and writes nothing. A call that failed after the row was
// written leaves the cluster ONBOARDING, and the same call finishes it.
func (s *Service) Adopt(ctx context.Context, p adapter.Principal, name string, req Request, dryRun bool) (cl store.Cluster, plan *Plan, created bool, err error) {
	if !validate.DNSLabel(name) {
		return cl, nil, false, fail(http.StatusUnprocessableEntity, "cluster name %q must be a DNS label (a-z, 0-9, -; at most 63)", name)
	}
	if req.ArgoCDInstance == "" {
		return cl, nil, false, fail(http.StatusUnprocessableEntity, "argocd_instance is required")
	}
	// The same lock as onboarding: no two calls work on one name.
	unlock, err := s.Store.LockCluster(ctx, name)
	if errors.Is(err, store.ErrBusy) {
		return cl, nil, false, fail(http.StatusConflict, "%v", err)
	}
	if err != nil {
		return cl, nil, false, err
	}
	defer unlock()

	cur, err := s.Store.GetCluster(ctx, name)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return cl, nil, false, err
	}
	if live := err == nil && cur.State != store.ClusterOffboarded; live {
		if err := refuseLive(cur, req); err != nil {
			return cl, nil, false, err
		}
		if cur.State == store.ClusterReady {
			return cur, nil, false, nil
		}
	}

	inst, err := s.Store.GetArgoCDInstance(ctx, req.ArgoCDInstance)
	if errors.Is(err, store.ErrNotFound) {
		return cl, nil, false, fail(http.StatusUnprocessableEntity, "ArgoCD instance %q does not exist", req.ArgoCDInstance)
	}
	if err != nil {
		return cl, nil, false, err
	}
	if inst.Status != "active" {
		return cl, nil, false, fail(http.StatusConflict, "ArgoCD instance %s is %s and takes no new clusters", inst.Name, inst.Status)
	}
	// Before the record is read: write checks that the url is still the one
	// of resolved, so the record is from that ArgoCD too.
	resolved, err := s.Registry.Get(ctx, inst.Name)
	if err != nil {
		return cl, nil, false, fail(http.StatusUnprocessableEntity, "%v", err)
	}
	rec, err := s.Find(ctx, inst.Name, name)
	var ae *Error
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound && halfAdopted(cur, inst.Name) {
		return cl, nil, false, fail(ae.Status, "%s; its adopt is not finished: release the cluster with DELETE /v1/clusters/%s, or register it in ArgoCD again and send this call again", ae.Msg, name)
	}
	if err != nil {
		return cl, nil, false, err
	}
	if !rec.Adoptable {
		return cl, nil, false, cannotAdopt(name, rec.Reason)
	}
	want, err := row(rec, inst.Name, req)
	if err != nil {
		return cl, nil, false, err
	}
	ac := s.NewArgoCD(resolved)
	exists, err := checkProject(ctx, ac, name)
	if err != nil {
		return cl, nil, false, err
	}
	if dryRun {
		plan, err := newPlan(ctx, ac, rec, want, exists)
		return cl, plan, false, err
	}
	cl, err = s.write(ctx, p, ac, cur, want, rec.ServerVersion)
	return cl, nil, err == nil, err
}

func cannotAdopt(name, reason string) error {
	return fail(http.StatusConflict, "the record %s cannot be adopted: %s", name, reason)
}

// refuseLive returns a 409 that says why a live cluster cannot be adopted by
// req, or nil: it is READY and matches req, its adopt is half done, or its
// onboarding made no record, so the adopt takes the row over.
func refuseLive(cur store.Cluster, req Request) error {
	switch {
	case cur.MadeNoRecord():
		return nil
	case cur.State == store.ClusterOffboarding:
		return fail(http.StatusConflict, "cluster %s (%s) is OFFBOARDING; adopt it when it is OFFBOARDED", cur.Name, cur.Origin)
	case cur.Origin == store.OriginOnboarded && cur.State == store.ClusterOnboarding:
		return fail(http.StatusConflict, "onboarding of cluster %s on ArgoCD instance %s is not finished, and runtime-manager may have made an ArgoCD record for it: send the onboard call (POST /v1/clusters) again, or remove the onboarding with DELETE /v1/clusters/%s", cur.Name, cur.ArgoCDInstance, cur.Name)
	case cur.Origin == store.OriginOnboarded:
		return fail(http.StatusConflict, "cluster %s is onboarded: runtime-manager made its ArgoCD record, so there is nothing to adopt", cur.Name)
	case cur.ArgoCDInstance != req.ArgoCDInstance && cur.State == store.ClusterOnboarding:
		return fail(http.StatusConflict, "the adopt of cluster %s from ArgoCD instance %s is not finished: send it again with that instance, or release the cluster with DELETE /v1/clusters/%s", cur.Name, cur.ArgoCDInstance, cur.Name)
	case cur.ArgoCDInstance != req.ArgoCDInstance:
		return fail(http.StatusConflict, "cluster %s is adopted from ArgoCD instance %s", cur.Name, cur.ArgoCDInstance)
	case cur.State == store.ClusterOnboarding:
		return nil
	}
	// Only field names go in the message, never a value.
	var other []string
	if req.Env != "" && req.Env != cur.Env {
		other = append(other, "env")
	}
	if req.Provider != "" && req.Provider != cur.Provider {
		other = append(other, "provider")
	}
	for k, v := range req.Labels {
		if have, ok := cur.Labels[k]; !ok || have != v {
			other = append(other, "labels")
			break
		}
	}
	if len(other) > 0 {
		return fail(http.StatusConflict, "cluster %s is adopted already with another %s; adopt does not change an adopted cluster", cur.Name, strings.Join(other, ", "))
	}
	return nil
}

// row is the cluster row an adopt writes. It takes the name, server and
// labels of the record, and never its login.
func row(rec Record, instance string, req Request) (store.Cluster, error) {
	if err := validate.Labels(req.Labels); err != nil {
		return store.Cluster{}, fail(http.StatusUnprocessableEntity, "labels: %v", err)
	}
	labels := map[string]string{}
	maps.Copy(labels, rec.Cluster.Labels)
	maps.Copy(labels, req.Labels)
	if validate.Labels(labels) != nil {
		// The request's labels are valid, so it is one of the record's.
		// Their text belongs to the owner and is not shown.
		return store.Cluster{}, fail(http.StatusUnprocessableEntity, "a label of the ArgoCD record is not a valid Kubernetes label")
	}
	env, provider := req.Env, req.Provider
	if env == "" {
		env = rec.Cluster.Labels["env"]
	}
	if env == "" {
		return store.Cluster{}, fail(http.StatusUnprocessableEntity, "env is required: the ArgoCD record has no label env")
	}
	if provider == "" {
		provider = rec.Cluster.Labels["provider"]
	}
	return store.Cluster{
		Name: rec.Cluster.Name, Env: env, Provider: provider, Labels: labels, ArgoCDInstance: instance,
		Endpoint:     adapter.Endpoint{Server: clusterlogin.TrimServer(rec.Cluster.Server)},
		AuthStrategy: clusterlogin.StrategyExternal, InventorySource: onboard.Builtin,
		Origin: store.OriginAdopted, State: store.ClusterOnboarding,
	}, nil
}

// checkProject is onboard.CheckProject with an error of this package.
func checkProject(ctx context.Context, ac *argocd.Client, cluster string) (bool, error) {
	exists, err := onboard.CheckProject(ctx, ac, cluster)
	return exists, ownErr(err)
}

// ownErr turns an *onboard.Error or a *clusterlogin.Error into an error of this
// package.
func ownErr(err error) error {
	var oe *onboard.Error
	var le *clusterlogin.Error
	switch {
	case errors.As(err, &oe):
		return fail(oe.Status, "%s", oe.Msg)
	case errors.As(err, &le):
		return fail(le.Status, "%s", le.Msg)
	}
	return err
}

func newPlan(ctx context.Context, ac *argocd.Client, rec Record, want store.Cluster, exists bool) (*Plan, error) {
	plan := &Plan{Record: rec.Candidate, Env: want.Env, Provider: want.Provider, Labels: want.Labels,
		Project: onboard.ProjectName(want.Name), ProjectExists: exists, AppsInProject: []string{}}
	apps, err := ac.ListApplications(ctx, plan.Project)
	if err != nil {
		return nil, fail(http.StatusBadGateway, "ArgoCD applications of project %s: %v", plan.Project, err)
	}
	for _, a := range apps {
		if a.Spec.Project == plan.Project {
			plan.AppsInProject = append(plan.AppsInProject, a.Metadata.Name)
		}
	}
	sort.Strings(plan.AppsInProject)
	return plan, nil
}

// write stores the ONBOARDING row, makes the project and sets READY. cur is
// the row the checks ran on (zero when there was none).
func (s *Service) write(ctx context.Context, p adapter.Principal, ac *argocd.Client, cur, want store.Cluster, version string) (store.Cluster, error) {
	var out store.Cluster
	err := s.Store.InTx(ctx, func(tx *store.Tx) error {
		// First: after this the instance cannot change its namespace, so ac
		// stays right for the rest of the call.
		inst, err := clusterlogin.CheckURL(tx, ac)
		if err != nil {
			return ownErr(err)
		}
		if inst.Namespace != ac.Instance().Namespace {
			return fail(http.StatusConflict, "the namespace of ArgoCD instance %s changed during this call: send the call again", inst.Name)
		}
		// UpsertCluster replaces any row, so check that it is still the
		// row the checks ran on. The cluster lock makes a change rare. A
		// change of record_servers does not move rv, and it may say that an
		// ArgoCD record of this name is ours.
		now, err := tx.GetClusterForUpdate(want.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if now.RV != cur.RV || !slices.Equal(now.RecordServers, cur.RecordServers) {
			return fail(http.StatusConflict, "cluster %s changed during this call; retry", want.Name)
		}
		// Again, with the write: the cluster lock does not stop a call for
		// another name with the same server.
		err = tx.CheckServer(want.Name, want.ArgoCDInstance, want.Endpoint.Server)
		var used *store.ServerUsedError
		if errors.As(err, &used) {
			return cannotAdopt(want.Name, used.Error())
		}
		if err != nil {
			return err
		}
		if out, err = tx.UpsertCluster(want); err != nil {
			return err
		}
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "adopt-start", ObjectKind: "cluster", ObjectKey: want.Name, After: out})
	})
	if err != nil {
		return out, err
	}
	row := out
	// As in onboarding: the caller going away must not stop it halfway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), onboard.DetachTimeout)
	defer cancel()
	repos, err := s.Store.CatalogRepoURLs(ctx)
	if err != nil {
		return out, err
	}
	// Again, for a project made since the first check.
	if _, err := checkProject(ctx, ac, want.Name); err != nil {
		return out, err
	}
	if err := onboard.CheckRowNow(ctx, s.Store, row, onboard.Made{}); err != nil {
		return out, ownErr(err)
	}
	if _, err := ac.UpsertProject(ctx, onboard.Project(want.Name, repos)); err != nil {
		return out, fail(http.StatusBadGateway, "ArgoCD project upsert: %v", err)
	}
	if version != "" {
		if err := s.Store.SetK8sVersion(ctx, want.Name, version); err != nil {
			return out, err
		}
	}
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		// ErrNotFound: the cluster was released, and then its ArgoCD instance removed.
		if _, err := clusterlogin.CheckURL(tx, ac); err != nil && !errors.Is(err, store.ErrNotFound) {
			return ownErr(err)
		}
		now, err := tx.GetClusterForUpdate(want.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := onboard.CheckRow(now, row, onboard.Made{Project: true}); err != nil {
			return ownErr(err)
		}
		// An earlier life of the name may have left a login hash and an
		// error in the row: this clears both.
		if _, err := tx.SetClusterLogin(want.Name, now.Endpoint, nil, ""); err != nil {
			return err
		}
		if out, err = tx.SetClusterState(want.Name, store.ClusterReady); err != nil {
			return err
		}
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "adopt", ObjectKind: "cluster", ObjectKey: want.Name, After: out})
	})
	return out, err
}
