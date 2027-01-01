// Package namespaces holds the delete of a managed namespace.
package namespaces

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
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

// Service runs namespace writes.
type Service struct {
	Store *store.Store
}

// clusterReady checks, inside the write's transaction, that the cluster is
// READY and holds a share lock on its row until the write commits, so a write
// cannot race the start of an offboard.
func clusterReady(tx *store.Tx, cluster string) error {
	state, err := tx.ClusterState(cluster)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fail(http.StatusNotFound, "cluster %s does not exist", cluster)
	case err != nil:
		return err
	case state != store.ClusterReady:
		return fail(http.StatusConflict, "cluster %s is %s, not READY", cluster, state)
	}
	return nil
}

// lockRow checks the cluster (see clusterReady), then locks the namespace
// row and checks it is still at rv. A changed row is ErrConflict.
func lockRow(tx *store.Tx, cluster, ns string, rv int64) (store.Namespace, error) {
	if err := clusterReady(tx, cluster); err != nil {
		return store.Namespace{}, err
	}
	locked, err := tx.GetNamespaceForUpdate(cluster, ns)
	if err != nil {
		return locked, err
	}
	if locked.RV != rv {
		return locked, store.ErrConflict
	}
	return locked, nil
}

// unmanage sets desired=false on the locked row and writes the audit row.
func unmanage(tx *store.Tx, actor string, locked store.Namespace) error {
	next := locked
	next.Desired = false
	after, err := tx.PutNamespace(next)
	if err != nil {
		return err
	}
	return tx.Audit(store.AuditEntry{Actor: actor, Action: "delete", ObjectKind: "namespace", ObjectKey: locked.Cluster + "/" + locked.Name, Before: locked, After: after})
}

// Delete stops managing a namespace: desired becomes false and the row
// stays. The namespace itself stays on the cluster.
func (s *Service) Delete(ctx context.Context, actor, cluster, ns string, ifMatch int64) error {
	return s.Store.InTx(ctx, func(tx *store.Tx) error {
		locked, err := lockRow(tx, cluster, ns, ifMatch)
		if err != nil {
			return err
		}
		if !locked.Desired {
			return nil // already unmanaged
		}
		return unmanage(tx, actor, locked)
	})
}
