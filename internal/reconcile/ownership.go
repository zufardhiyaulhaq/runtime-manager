package reconcile

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// projectErrPrefix starts the last_error of a cluster whose AppProject is not
// ours. The rule is the one of namespacesErrPrefix.
const projectErrPrefix = "project: "

// ourLabel is the label as a message shows it.
const ourLabel = onboard.LabelManagedBy + "=" + onboard.ManagedBy

// notOurs is the refusal to change an ArgoCD object that has no
// runtime-manager label. Its text says what to do about it.
type notOurs string

func (e notOurs) Error() string { return string(e) }

func isNotOurs(err error) bool {
	var e notOurs
	return errors.As(err, &e)
}

// checkApp refuses a live Application that runtime-manager did not make.
// Every upsert and every delete of an instance's Application passes it first.
func checkApp(live api.Application) error {
	if onboard.ManagedByUs(live.Metadata) {
		return nil
	}
	return foreignApp(live.Metadata.Name)
}

func foreignApp(name string) error {
	return notOurs(fmt.Sprintf("Application %s exists and has no label %s: runtime-manager did not make it; delete or rename it, or add the label if it is runtime-manager's", name, ourLabel))
}

// refusal is the Operation message and cause for an error about one object.
func refusal(err error) (msg, cause string) {
	if isNotOurs(err) || errors.Is(err, errNoAnswer) {
		return err.Error(), ""
	}
	if errors.Is(err, argocd.ErrServer) {
		return "ArgoCD failed on this Application", err.Error()
	}
	return "ArgoCD refused the change", err.Error()
}

// foreignProject handles a READY cluster whose AppProject has no label of
// ours: nothing in ArgoCD is changed. It shows the reason on the cluster and
// on every running Operation of its instances, so these time out and do not
// wait in silence. It returns the reason.
func (m *Manager) foreignProject(ctx context.Context, cl store.Cluster) error {
	reason := notOurs(fmt.Sprintf("%sArgoCD project %s has no label %s: it is not runtime-manager's, so nothing on this cluster is changed; add the label if it is, or rename the project",
		projectErrPrefix, onboard.ProjectName(cl.Name), ourLabel))
	// The namespaces step does not run now, so it cannot clear its own
	// error, and that would hide this one.
	for _, e := range []struct{ prefix, msg string }{{namespacesErrPrefix, ""}, {projectErrPrefix, reason.Error()}} {
		if err := m.d.Store.SetClusterErrorIfOwned(ctx, cl.Name, e.prefix, e.msg); err != nil {
			return err
		}
	}
	list, err := m.d.Store.ClusterInstances(ctx, cl.Name)
	if err != nil {
		return err
	}
	for _, i := range list {
		op, err := m.d.Store.RunningOperation(ctx, cl.Name, i.Instance)
		if err != nil {
			return err
		}
		if op == nil || op.TargetGeneration != i.Generation {
			continue
		}
		if err := m.progress(ctx, op, reason.Error(), ""); err != nil {
			return err
		}
	}
	return reason
}

// clearProjectError removes the last_error that foreignProject set, if any: the
// project is ours again, or the cluster is being offboarded.
func (m *Manager) clearProjectError(ctx context.Context, cl store.Cluster) error {
	return m.clearError(ctx, cl, projectErrPrefix)
}

// clearError removes the last_error of cl when it starts with prefix.
func (m *Manager) clearError(ctx context.Context, cl store.Cluster, prefix string) error {
	if !strings.HasPrefix(cl.LastError, prefix) {
		return nil
	}
	return m.d.Store.SetClusterErrorIfOwned(ctx, cl.Name, prefix, "")
}

// showForeignApp keeps the last_error of an IMPORTED row in step with err, the
// result of the check of its Application. Any other text stays as it is.
func (m *Manager) showForeignApp(ctx context.Context, cl store.Cluster, i store.Instance, err error) error {
	reason := foreignApp(cl.Name + "-" + i.Instance).Error()
	last := i.LastError
	switch {
	case isNotOurs(err):
		last = reason
	case err == nil && last == reason:
		last = ""
	}
	if last == i.LastError {
		return nil
	}
	return m.d.Store.SetInstanceStatus(ctx, cl.Name, i.Instance, store.InstanceStatus{State: i.State, Health: i.Health, LastError: last, Warnings: i.Warnings})
}
