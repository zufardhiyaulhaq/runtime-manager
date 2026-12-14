package clusterops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// gateFor returns the gate a change of kind on cl waits for, or "" when it
// does not wait.
func (s *Service) gateFor(kind string, cl store.Cluster) string {
	if s.Approval == nil {
		return ""
	}
	return s.Approval.GateFor(approval.Subject{Kind: kind, Cluster: cl})
}

// requestGated stores a cluster change that waits for approval. One
// transaction ends an older waiting Operation of the same kind, locks the
// cluster row and checks it is still cl and READY, creates the waiting
// Operation and writes the "<kind>-requested" audit row ("release-requested"
// for the offboard of an adopted cluster). The cluster row does not change.
// params are the Operation params; request is what the audit row shows.
func (s *Service) requestGated(ctx context.Context, p adapter.Principal, kind, gate string, cl store.Cluster, params, request any) (store.Operation, error) {
	var op store.Operation
	raw, err := json.Marshal(params)
	if err != nil {
		return op, err
	}
	action := kind
	if kind == approval.KindOffboard {
		action = Removal(cl)
	}
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		// The Operation rows first, then the cluster row: the same lock
		// order as an approval, so the two cannot deadlock.
		if err := tx.SupersedeWaitingClusterOperations(cl.Name, kind, ""); err != nil {
			return err
		}
		cur, err := tx.GetClusterForUpdate(cl.Name)
		if err != nil {
			return err
		}
		if cur.RV != cl.RV {
			return store.ErrConflict
		}
		if cur.State != store.ClusterReady {
			return fail(http.StatusConflict, "cluster %s is %s; this needs a READY cluster", cl.Name, cur.State)
		}
		if op, err = tx.CreateOperation(store.Operation{Kind: kind, Cluster: cl.Name, State: store.OpWaitingApproval,
			Gate: gate, Params: raw, Actor: p.Subject}); err != nil {
			return err
		}
		// The audit row holds the cluster as the API shows it: no auth
		// config, no material.
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: action + "-requested", ObjectKind: "cluster", ObjectKey: cl.Name,
			Before: cur, After: map[string]any{"operation": op.ID, "gate": gate, "request": request}})
	})
	return op, err
}

// requested asks the gate of a committed waiting Operation and returns the
// Operation as stored then, with the gate ref when the gate gave one.
func (s *Service) requested(ctx context.Context, op store.Operation, summary string) store.Operation {
	s.Approval.Requested(ctx, op, summary)
	if fresh, err := s.Store.GetOperation(ctx, op.ID); err == nil {
		return fresh
	}
	return op
}

// approvedCluster locks the cluster row of an approved Operation and checks
// that it is still READY and still the row the request saw (rv). A failed
// check is a refusal: the Operation ends FAILED.
func (s *Service) approvedCluster(tx *store.Tx, op store.Operation, rv int64) (store.Cluster, error) {
	cur, err := tx.GetClusterForUpdate(op.Cluster)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return cur, &approval.Refused{Msg: "cluster " + op.Cluster + " does not exist"}
	case err != nil:
		return cur, err
	case cur.State != store.ClusterReady:
		return cur, &approval.Refused{Msg: fmt.Sprintf("cluster %s is %s; this needs a READY cluster", op.Cluster, cur.State)}
	case cur.RV != rv:
		return cur, &approval.Refused{Msg: "the cluster changed while this Operation waited"}
	}
	return cur, nil
}

// endpointRequest is the params of an endpoint change that waits for
// approval. RV is the cluster row the request was checked against.
type endpointRequest struct {
	Request endpointChange `json:"request"`
	RV      int64          `json:"rv"`
}

// endpointChange is the change itself. Endpoints hold refs and public CA
// data only, so they may be stored.
type endpointChange struct {
	From adapter.Endpoint `json:"from"`
	To   adapter.Endpoint `json:"to"`
}

// ApplyEndpoint starts an approved endpoint change. It is the approval
// Applier for kind update-endpoint: tx already holds the Operation row lock.
// The cluster must still be READY and unchanged since the request
// (params.rv), it may not be adopted, no other endpoint change of it may be
// RUNNING, the new URLs must be valid, and no other live cluster may use the new
// server. The Operation becomes RUNNING, which takes the server; the reconciler
// then runs the change (RunEndpoint).
func (s *Service) ApplyEndpoint(ctx context.Context, tx *store.Tx, op store.Operation) error {
	var prm endpointRequest
	if err := json.Unmarshal(op.Params, &prm); err != nil {
		return &approval.Refused{Msg: "the Operation params cannot be read: " + err.Error()}
	}
	cur, err := s.approvedCluster(tx, op, prm.RV)
	if err != nil {
		return err
	}
	if err := clusterlogin.CheckOwner(cur); err != nil {
		return &approval.Refused{Msg: err.Error()}
	}
	// The cluster row lock is held, so two approvals cannot both pass here.
	running, err := tx.RunningClusterOperation(op.Cluster, approval.KindUpdateEndpoint)
	if err != nil {
		return err
	}
	if running != nil {
		return &approval.Refused{Msg: "another endpoint change of this cluster is running; send this one again when it ends"}
	}
	// The URLs too: the request may be from before that check.
	if err = checkURLs(cur, prm.Request.To); err == nil {
		err = checkServer(tx, cur, prm.Request.To.Server)
	}
	var refused *Error
	if errors.As(err, &refused) {
		return &approval.Refused{Msg: refused.Msg}
	}
	if err != nil {
		return err
	}
	ok, err := tx.StartWaitingOperation(op.ID, 0)
	if err != nil {
		return err
	}
	if !ok {
		return approval.ErrNotWaiting
	}
	return nil
}

// RunEndpoint runs an approved endpoint change: a RUNNING update-endpoint
// Operation. It takes the cluster lock; when another operation holds it,
// RunEndpoint returns an error that wraps store.ErrBusy, changes nothing, and
// the next pass tries again. Then it runs the same steps as MoveEndpoint from
// the login on, to params.request.to, with no login material, and ends the
// Operation. When the ArgoCD instance has no token, or its url changed meanwhile,
// it returns an error and the Operation stays RUNNING for the next pass. Any other
// error means the Operation could not be read or ended.
//
// A change that had no approval is RUNNING here only after a crash. It ends FAILED.
func (s *Service) RunEndpoint(ctx context.Context, op store.Operation) error {
	release, err := s.Store.LockCluster(ctx, op.Cluster)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := s.detach(ctx)
	defer cancel()
	failOp := func(msg string) error {
		fctx, cancel := s.finishCtx(ctx)
		defer cancel()
		return s.Store.FinishOperation(fctx, op.ID, store.OpFailed, msg)
	}
	cur, err := s.Store.GetOperation(ctx, op.ID)
	if err != nil {
		return err
	}
	if cur.State != store.OpRunning {
		return nil // it ended while this pass waited for the lock
	}
	var prm endpointRequest
	if err := json.Unmarshal(cur.Params, &prm); err != nil {
		return failOp("the Operation params cannot be read: " + err.Error())
	}
	if prm.Request.To.Server == "" {
		// A change with no approval has other params (see MoveEndpoint). Its call
		// holds the cluster lock until it ends it, so that call is gone. Its login
		// material is gone too, so nothing can finish it here.
		return failOp("this change did not finish, because runtime-manager stopped or lost its database while it ran; " +
			"it did not change the cluster in runtime-manager, but ArgoCD can have the new record: send the change again")
	}
	cl, err := s.Store.GetCluster(ctx, cur.Cluster)
	if err != nil {
		return err
	}
	if cl.State != store.ClusterReady {
		return failOp(fmt.Sprintf("cluster %s is %s; this needs a READY cluster", cl.Name, cl.State))
	}
	if err := clusterlogin.CheckOwner(cl); err != nil {
		return failOp(err.Error())
	}
	if cl.Endpoint != prm.Request.From {
		return failOp("the cluster endpoint changed after the approval; send the change again")
	}
	if err = checkURLs(cl, prm.Request.To); err == nil {
		err = s.Store.InTx(ctx, func(tx *store.Tx) error { return checkServer(tx, cl, prm.Request.To.Server) })
	}
	var oe *Error
	if errors.As(err, &oe) {
		return failOp(oe.Msg)
	}
	if err != nil {
		return err
	}
	ac, err := s.argoCD(ctx, cl)
	if err != nil {
		return err // no token now: the Operation stays RUNNING and waits for it
	}
	_, _, err = s.runEndpoint(ctx, cur.Actor, ac, cl, prm.Request.To, clusterlogin.Input{}, cur)
	if errors.As(err, &oe) && oe.OperationID != "" {
		return nil // the Operation holds the failure
	}
	return err
}
