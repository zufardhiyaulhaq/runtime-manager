package reconcile

import (
	"context"
	"errors"
	"net/http"
	"slices"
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
const errPrefix = store.RefreshErrorPrefix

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
// An adopted cluster is skipped: its login is not ours.
func (m *Manager) refresh(ctx context.Context, c *argocd.Client, cl store.Cluster, slots pushSlots) error {
	if clusterlogin.CheckOwner(cl) != nil || !m.refreshDue(cl) {
		return nil
	}
	hash, err := m.d.Login.RefsHash(ctx, cl, cl.Endpoint)
	if err != nil {
		return m.refreshFailed(ctx, cl, err.Error(), err)
	}
	if hash == cl.RefsHash || cl.RefsHash == "" { // unchanged, or a row from before refresh existed
		return m.refreshOK(ctx, cl, hash)
	}

	release, err := slots.take(ctx)
	if err != nil {
		return err
	}
	defer release()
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
	if cl.State != store.ClusterReady || clusterlogin.CheckOwner(cl) != nil {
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
	// c is from the start of the pass. With another url the next pass has a new
	// client, so the row stays as it is.
	if err := clusterlogin.CheckURLNow(ctx, m.d.Store, c); err != nil {
		return err
	}
	// Same server, so this is one upsert. An ErrCleanup error means ArgoCD
	// saved the login, but old records of ours at another server could not be
	// listed or deleted. That, or a record of someone else with the same name,
	// is saved as last_error below.
	left, err := clusterlogin.Push(ctx, c, cl, cl.Endpoint.Server, res.Config, clusterlogin.MineOf(ctx, m.d.Store, cl))
	if err != nil && !errors.Is(err, clusterlogin.ErrCleanup) {
		return m.refreshFailed(ctx, cl, "ArgoCD cluster record: "+err.Error(), err)
	}
	lastError := left.LastError(cl.Name, err)
	var out store.Cluster
	err = m.d.Store.InTx(ctx, func(tx *store.Tx) error {
		cur, err := tx.GetClusterForUpdate(cl.Name)
		if err != nil {
			return err
		}
		if cur.RV != cl.RV {
			return store.ErrConflict
		}
		if out, err = tx.SetClusterLogin(cl.Name, cl.Endpoint, cl.AuthConfig, res.RefsHash); err != nil {
			return err
		}
		if lastError != "" {
			// Not a refresh error (no prefix of ours): a later good refresh
			// keeps it. A push ends it, and checkRecords when it is only about
			// a record of someone else.
			if out, err = tx.SetClusterError(cl.Name, lastError); err != nil {
				return err
			}
		}
		// The audit row holds the cluster as the API shows it: no auth
		// config, no material.
		return tx.Audit(store.AuditEntry{Actor: "system:refresh", Action: "refresh-login", ObjectKind: "cluster", ObjectKey: cl.Name, Before: cl, After: out})
	})
	if err != nil {
		return m.refreshFailed(ctx, cl, "save the new login: "+err.Error(), err)
	}
	if lastError != "" {
		m.d.Logger.Warn("reconciler: more than one ArgoCD record of the cluster", "cluster", cl.Name, "err", lastError)
	}
	// Mark the check; keep last_error as the transaction left it.
	_, err = m.d.Store.SetClusterRefsIf(ctx, cl.Name, out.RV, res.RefsHash, "", false)
	return err
}

// refreshOK records a check that found nothing to push. It clears last_error
// only when the refresh wrote it. The write is skipped if the row changed since
// cl was read.
func (m *Manager) refreshOK(ctx context.Context, cl store.Cluster, hash string) error {
	_, err := m.d.Store.SetClusterRefsIf(ctx, cl.Name, cl.RV, hash, "", strings.HasPrefix(cl.LastError, errPrefix))
	return err
}

// refreshFailed keeps the old hash, shows msg on the cluster and returns cause.
// The write is skipped if the row changed since cl was read. An error another
// flow set stays: the store writes msg only over an empty or refresh error.
func (m *Manager) refreshFailed(ctx context.Context, cl store.Cluster, msg string, cause error) error {
	if _, err := m.d.Store.SetClusterRefsIf(ctx, cl.Name, cl.RV, cl.RefsHash, errPrefix+msg, true); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// checkRecords keeps the last_error about a record of someone else with the
// name of cl in step with ArgoCD: such a record can come and go without a push.
// It runs at most once per credential_refresh for each cluster. The time of the
// last check is kept in leader memory, and only a check that could decide sets
// it: after a list that failed, or a row that changed, the next pass tries
// again. cl is the row as it was before list was first called. list gives every
// cluster record of the ArgoCD instance, and logs its own error.
//
// When the row changed since, a push or a move may have changed which records
// are ours after list read them, so nothing is written. The record at the
// cluster's own server is never "another" one, also when a database that an
// older build used does not say that it is ours.
func (m *Manager) checkRecords(ctx context.Context, list func() ([]api.Cluster, error), cl store.Cluster) error {
	if clusterlogin.CheckOwner(cl) != nil {
		return nil
	}
	at := m.d.Now()
	m.recordMu.Lock()
	last, seen := m.recordChecks[cl.Name]
	m.recordMu.Unlock()
	if seen && at.Sub(last) < m.d.Config.CredentialRefresh {
		return nil
	}
	recs, err := list()
	if err != nil {
		return nil
	}
	now, err := m.d.Store.GetCluster(ctx, cl.Name)
	if err != nil {
		return err
	}
	if now.State != store.ClusterReady || now.RV != cl.RV || !slices.Equal(now.RecordServers, cl.RecordServers) {
		return nil
	}
	ours := append(slices.Clone(now.RecordServers), clusterlogin.TrimServer(now.Endpoint.Server))
	msg := clusterlogin.ForeignMessage(cl.Name, clusterlogin.Foreign(recs, cl.Name, ours))
	// A rotation may have added its note after the same text.
	if msg == "" || !strings.HasPrefix(now.LastError, msg) {
		if err := m.d.Store.SetClusterErrorIfOwned(ctx, cl.Name, store.RecordErrorPrefix, msg); err != nil {
			return err
		}
	}
	m.recordMu.Lock()
	m.recordChecks[cl.Name] = at
	m.recordMu.Unlock()
	return nil
}
