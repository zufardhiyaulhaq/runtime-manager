package reconcile

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// needsMaterialMsg is the last_error of a cluster whose login cannot be
// rebuilt without request input (decision D2).
const needsMaterialMsg = "a ref changed, but this login needs inline material: call PUT argocd-auth with material"

// errPrefix starts every last_error the refresh writes. The refresh clears
// only errors with this prefix, so an error set by another flow stays.
const errPrefix = "credential refresh: "

// refreshDue reports whether the refs of cl were not checked within
// credential_refresh.
func (m *Manager) refreshDue(cl store.Cluster) bool {
	return cl.RefsCheckedAt == nil || m.d.Now().Sub(*cl.RefsCheckedAt) >= m.d.Config.CredentialRefresh
}

// refresh re-reads the refs of a READY cluster and, when the bytes behind them
// changed (a renewed CA, for example), builds the login again and pushes it to
// ArgoCD. It runs at most once per credential_refresh.
//
// Every failure is saved on the cluster (last_error) with the old hash, so the
// next pass tries again, and is also returned so the pass can log it. Nothing
// here ever holds login material: only refs are read, never request input.
func (m *Manager) refresh(ctx context.Context, c *argocd.Client, cl store.Cluster) error {
	if !m.refreshDue(cl) {
		return nil
	}
	hash, err := m.d.Login.RefsHash(ctx, cl, cl.Endpoint)
	if err != nil {
		return m.refreshFailed(ctx, cl, err.Error(), err)
	}
	if hash == cl.RefsHash || cl.RefsHash == "" { // unchanged, or a row from before refresh existed
		return m.refreshOK(ctx, cl, hash)
	}

	// The refs changed. Another operation may hold the cluster: skip this
	// pass and try the next one, without touching the row.
	unlock, err := m.d.Store.LockCluster(ctx, cl.Name)
	if errors.Is(err, store.ErrBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()

	// The row may have changed while we waited: read it and decide again.
	cl, err = m.d.Store.GetCluster(ctx, cl.Name)
	if err != nil {
		return err
	}
	if cl.State != store.ClusterReady {
		return nil
	}
	if hash, err = m.d.Login.RefsHash(ctx, cl, cl.Endpoint); err != nil {
		return m.refreshFailed(ctx, cl, err.Error(), err)
	}
	if hash == cl.RefsHash || cl.RefsHash == "" {
		return m.refreshOK(ctx, cl, hash)
	}

	res, err := m.d.Login.Login(ctx, cl, cl.Endpoint, clusterlogin.Input{})
	if err != nil {
		var le *clusterlogin.Error
		if errors.As(err, &le) && le.Status == http.StatusUnprocessableEntity {
			msg := needsMaterialMsg + " (" + le.Msg + ")"
			return m.refreshFailed(ctx, cl, msg, errors.New(errPrefix+msg))
		}
		return m.refreshFailed(ctx, cl, err.Error(), err)
	}
	// Same server, so this is one upsert. An ErrCleanup error means ArgoCD
	// saved the login and no old record of another server exists to delete.
	_, err = clusterlogin.Push(ctx, c, api.Cluster{Name: cl.Name, Server: cl.Endpoint.Server, Config: res.Config})
	if err != nil && !errors.Is(err, clusterlogin.ErrCleanup) {
		return m.refreshFailed(ctx, cl, "ArgoCD cluster record: "+err.Error(), err)
	}
	err = m.d.Store.InTx(ctx, func(tx *store.Tx) error {
		cur, err := tx.GetClusterForUpdate(cl.Name)
		if err != nil {
			return err
		}
		if cur.RV != cl.RV {
			return store.ErrConflict
		}
		out, err := tx.SetClusterLogin(cl.Name, cl.Endpoint, cl.AuthConfig, res.RefsHash)
		if err != nil {
			return err
		}
		// The audit row holds the cluster as the API shows it: no auth
		// config, no material.
		return tx.Audit(store.AuditEntry{Actor: "system:refresh", Action: "refresh-login", ObjectKind: "cluster", ObjectKey: cl.Name, Before: cl, After: out})
	})
	if err != nil {
		return m.refreshFailed(ctx, cl, "save the new login: "+err.Error(), err)
	}
	return m.d.Store.SetClusterRefs(ctx, cl.Name, res.RefsHash, "")
}

// refreshOK records a check that found nothing to push. It clears last_error
// only when the refresh wrote it.
func (m *Manager) refreshOK(ctx context.Context, cl store.Cluster, hash string) error {
	lastErr := cl.LastError
	if strings.HasPrefix(lastErr, errPrefix) {
		lastErr = ""
	}
	return m.d.Store.SetClusterRefs(ctx, cl.Name, hash, lastErr)
}

// refreshFailed keeps the old hash, shows msg on the cluster and returns cause.
func (m *Manager) refreshFailed(ctx context.Context, cl store.Cluster, msg string, cause error) error {
	if err := m.d.Store.SetClusterRefs(ctx, cl.Name, cl.RefsHash, errPrefix+msg); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}
