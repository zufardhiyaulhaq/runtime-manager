package reconcile

import (
	"context"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// namespacesErrPrefix starts every last_error this step writes. A later
// step sets or clears last_error only when it is empty or starts with this
// prefix, so another error on the cluster (an endpoint change, a credential
// refresh) is never overwritten or cleared.
const namespacesErrPrefix = "namespaces: "

// namespaces keeps the <cluster>-namespaces Application in step with the
// cluster's namespace rows. With no row it does nothing. apps is as in ensureApp. The Application is
// never deleted here: a namespace that leaves the service stays on the
// cluster (the chart marks every Namespace Prune=false,Delete=false), and the
// Application itself goes only at offboarding.
func (m *Manager) namespaces(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, rows []store.Namespace, apps map[string]api.Application) error {
	if len(rows) == 0 {
		return nil
	}
	ok, err := m.ensureNamespaces(ctx, c, inst, cl, rows, apps)
	if err != nil {
		if workerWide(err) {
			return err
		}
		old := cl.LastError
		if !strings.HasPrefix(old, namespacesErrPrefix) {
			old = "" // not the error of this step
		}
		last := m.steadyError("namespaces/"+cl.Name, old, err, namespacesErrPrefix+err.Error())
		if serr := m.d.Store.SetClusterErrorIfOwned(ctx, cl.Name, namespacesErrPrefix, last); serr != nil {
			return serr
		}
		return err
	}
	if !ok {
		return nil
	}
	return m.d.Store.SetClusterErrorIfOwned(ctx, cl.Name, namespacesErrPrefix, "")
}

func (m *Manager) ensureNamespaces(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, rows []store.Namespace, apps map[string]api.Application) (bool, error) {
	desired, err := m.d.Instances.NamespacesApp(ctx, cl, rows, inst.Namespace)
	if err != nil {
		return false, err
	}
	_, ok, err := m.ensureApp(ctx, c, inst, cl, desired, apps)
	return ok, err
}
