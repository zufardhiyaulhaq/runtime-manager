// Package namespaces holds the namespace writes that can wait for approval.
package namespaces

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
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
	// Approval decides which deletes wait for approval. nil: none waits.
	Approval *approval.Service
}

// deleteParams is the params of a namespace delete that waits for approval.
// RV is the namespace row the request was checked against.
type deleteParams struct {
	Request struct {
		Namespace string `json:"namespace"`
	} `json:"request"`
	RV int64 `json:"rv"`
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
// Delete and ApplyDelete both use it.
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
// stays. The namespace itself stays on the cluster. It returns no Operation
// when the write is done. When an approval rule matches, the row does not
// change and the returned Operation is WAITING_APPROVAL.
func (s *Service) Delete(ctx context.Context, p adapter.Principal, cluster, ns string, ifMatch int64) (*store.Operation, error) {
	cur, err := s.Store.GetNamespace(ctx, cluster, ns)
	if err != nil {
		return nil, err
	}
	if cur.RV != ifMatch {
		return nil, store.ErrConflict
	}
	gate, err := s.gateFor(ctx, cur)
	if err != nil {
		return nil, err
	}
	if gate != "" {
		return s.requestDelete(ctx, p, gate, cur)
	}
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		locked, err := lockRow(tx, cluster, ns, cur.RV)
		if err != nil {
			return err
		}
		if !locked.Desired {
			return nil // already unmanaged
		}
		return unmanage(tx, p.Subject, locked)
	})
	return nil, err
}

// gateFor returns the gate a delete of cur waits for, or "". A namespace
// that is already unmanaged has nothing to approve.
func (s *Service) gateFor(ctx context.Context, cur store.Namespace) (string, error) {
	if s.Approval == nil || !cur.Desired {
		return "", nil
	}
	cl, err := s.Store.GetCluster(ctx, cur.Cluster)
	if errors.Is(err, store.ErrNotFound) {
		return "", fail(http.StatusNotFound, "cluster %s does not exist", cur.Cluster)
	}
	if err != nil {
		return "", err
	}
	return s.Approval.GateFor(approval.Subject{Kind: approval.KindNamespaceDelete, Cluster: cl}), nil
}

// requestDelete stores a delete that waits for approval. One transaction
// ends an older waiting delete of the same namespace, locks the row and
// checks it is still cur, creates the waiting Operation and writes the
// "namespace-delete-requested" audit row. The row does not change. After the
// commit it asks the gate.
func (s *Service) requestDelete(ctx context.Context, p adapter.Principal, gate string, cur store.Namespace) (*store.Operation, error) {
	var prm deleteParams
	prm.Request.Namespace, prm.RV = cur.Name, cur.RV
	raw, err := json.Marshal(prm)
	if err != nil {
		return nil, err
	}
	var op store.Operation
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		// The Operation rows first, then the cluster and namespace rows: the
		// same lock order as an approval, so the two cannot deadlock.
		if err := tx.SupersedeWaitingClusterOperations(cur.Cluster, approval.KindNamespaceDelete, cur.Name); err != nil {
			return err
		}
		locked, err := lockRow(tx, cur.Cluster, cur.Name, cur.RV)
		if err != nil {
			return err
		}
		if op, err = tx.CreateOperation(store.Operation{Kind: approval.KindNamespaceDelete, Cluster: cur.Cluster, State: store.OpWaitingApproval,
			Gate: gate, Params: raw, Actor: p.Subject}); err != nil {
			return err
		}
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "namespace-delete-requested", ObjectKind: "namespace", ObjectKey: cur.Cluster + "/" + cur.Name,
			Before: locked, After: map[string]any{"operation": op.ID, "gate": gate, "request": prm.Request}})
	})
	if err != nil {
		return nil, err
	}
	s.Approval.Requested(ctx, op, fmt.Sprintf("stop managing namespace %s on cluster %s", cur.Name, cur.Cluster))
	if fresh, err := s.Store.GetOperation(ctx, op.ID); err == nil {
		op = fresh // with the gate ref, when the gate gave one
	}
	return &op, nil
}

// ApplyDelete writes an approved namespace delete. It is the approval
// Applier for kind namespace-delete: tx already holds the Operation row lock.
// The cluster must still be READY and the row unchanged since the request
// (params.rv). It sets desired=false, writes the audit row and ends the
// Operation SUCCEEDED.
func (s *Service) ApplyDelete(ctx context.Context, tx *store.Tx, op store.Operation) error {
	var prm deleteParams
	if err := json.Unmarshal(op.Params, &prm); err != nil {
		return &approval.Refused{Msg: "the Operation params cannot be read: " + err.Error()}
	}
	locked, err := lockRow(tx, op.Cluster, prm.Request.Namespace, prm.RV)
	var ne *Error
	switch {
	case errors.As(err, &ne):
		return &approval.Refused{Msg: ne.Msg}
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrConflict):
		return &approval.Refused{Msg: "the namespace changed while this Operation waited"}
	case err != nil:
		return err
	}
	if err := unmanage(tx, op.Actor, locked); err != nil {
		return err
	}
	ok, err := tx.FinishWaitingOperation(op.ID, store.OpSucceeded, "namespace removed from management")
	if err != nil {
		return err
	}
	if !ok {
		return approval.ErrNotWaiting
	}
	return nil
}
