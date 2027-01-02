package clusterops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// EndpointRequest is PATCH /v1/clusters/{c}/argocd-endpoint. Each field named
// in ArgoCDEndpoint replaces the current one; an empty object changes nothing
// and still runs the whole flow. Material and Access.Kubeconfig are for this
// request only.
type EndpointRequest struct {
	ArgoCDEndpoint json.RawMessage `json:"argocd_endpoint"`
	Material       json.RawMessage `json:"material"`
	Access         struct {
		Kubeconfig string `json:"kubeconfig"`
	} `json:"access"`
}

// mergeEndpoint replaces the fields that patch names. An unknown field is 400.
func mergeEndpoint(cur adapter.Endpoint, patch json.RawMessage) (adapter.Endpoint, error) {
	if isNull(patch) {
		return cur, nil
	}
	raw, _ := json.Marshal(cur)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	var p map[string]json.RawMessage
	if err := json.Unmarshal(patch, &p); err != nil {
		return cur, fail(http.StatusBadRequest, "argocd_endpoint must be an object")
	}
	for k, v := range p {
		m[k] = v
	}
	merged, _ := json.Marshal(m)
	var out adapter.Endpoint
	dec := json.NewDecoder(bytes.NewReader(merged))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return cur, fail(http.StatusBadRequest, "argocd_endpoint: %v", err)
	}
	return out, nil
}

// checkURLs refuses, with 422, to move cl to an endpoint with a URL that is not
// valid, also when that URL is the stored one: the same call can replace it. A
// call that changes nothing goes on, so a cluster from before this check can
// still clean up its records.
func checkURLs(cl store.Cluster, next adapter.Endpoint) error {
	cl.Endpoint.Server = clusterlogin.TrimServer(cl.Endpoint.Server)
	if next == cl.Endpoint {
		return nil
	}
	if err := validate.Endpoint(next.Server, next.ProxyURL); err != nil {
		return fail(http.StatusUnprocessableEntity, "argocd_endpoint.%v", err)
	}
	return nil
}

// checkServer refuses, with 409, to move cl to server when another live cluster
// uses it. A change that keeps the server takes nothing: it also works for
// clusters that shared a server before this check existed.
func checkServer(tx *store.Tx, cl store.Cluster, server string) error {
	if server == clusterlogin.TrimServer(cl.Endpoint.Server) {
		return nil
	}
	err := tx.CheckServer(cl.Name, cl.ArgoCDInstance, server)
	var used *store.ServerUsedError
	if errors.As(err, &used) {
		return fail(http.StatusConflict, "%v", used)
	}
	return err
}

// MoveEndpoint changes the server URL, CA, TLS server name or proxy of the
// cluster's ArgoCD record, as an Operation of kind update-endpoint. The whole
// call runs under the cluster lock.
//
// ArgoCD checks the server before it saves, so a create that fails changes
// nothing and the cluster row keeps its endpoint. An answer that got lost is
// checked with a list (see clusterlogin.Push). After a create that worked,
// the row always moves to the new endpoint, even if an old record could not be
// deleted: ArgoCD has a working record there. The same PATCH again finishes the
// cleanup.
//
// Only records that runtime-manager made are replaced or deleted. One of
// someone else with the cluster's name is 409 when it is at the new server. At
// any other server it stays, the change succeeds, and last_error names it.
//
// A server that another live cluster uses is 409, and no Operation is made.
func (s *Service) MoveEndpoint(ctx context.Context, actor, cluster string, ifMatch int64, req EndpointRequest) (store.Cluster, store.Operation, error) {
	var op store.Operation
	cl, unlock, err := s.target(ctx, cluster, ifMatch)
	if err != nil {
		return cl, op, err
	}
	defer unlock()
	ctx, cancel := s.detach(ctx)
	defer cancel()
	next, err := mergeEndpoint(cl.Endpoint, req.ArgoCDEndpoint)
	if err != nil {
		return cl, op, err
	}
	// ArgoCD stores the server without a trailing '/': store the same.
	next.Server = clusterlogin.TrimServer(next.Server)
	if next.Server == "" {
		return cl, op, fail(http.StatusUnprocessableEntity, "argocd_endpoint.server is required")
	}
	if next.CAData != "" && next.CARef != "" {
		return cl, op, fail(http.StatusUnprocessableEntity, "argocd_endpoint: set ca_data or ca_ref, not both")
	}
	if err := checkURLs(cl, next); err != nil {
		return cl, op, err
	}
	// Before the Operation: a missing token must not end it FAILED.
	ac, err := s.argoCD(ctx, cl)
	if err != nil {
		return cl, op, err
	}
	in, err := DecodeInput(req.Material, req.Access.Kubeconfig)
	if err != nil {
		return cl, op, err
	}
	// Endpoints hold refs and public CA data only, so they may go in params.
	params, _ := json.Marshal(map[string]adapter.Endpoint{"from": cl.Endpoint, "to": next})
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		// The RUNNING Operation takes the server until the row has it.
		err := checkServer(tx, cl, next.Server)
		if err != nil {
			return err
		}
		if op, err = tx.CreateOperation(store.Operation{Kind: store.KindUpdateEndpoint, Cluster: cl.Name, Actor: actor, Params: params}); err != nil {
			return err
		}
		return tx.Audit(store.AuditEntry{Actor: actor, Action: "update-endpoint", ObjectKind: "cluster", ObjectKey: cl.Name, After: json.RawMessage(params)})
	})
	if err != nil {
		return cl, op, err
	}
	return s.runEndpoint(ctx, actor, ac, cl, next, in, op)
}

// failOp ends op FAILED with msg and returns the *Error for it. The work before it
// may have used up the deadline of ctx, and an Operation left RUNNING never ends,
// so the write has its own.
func (s *Service) failOp(ctx context.Context, op store.Operation, status int, msg string) error {
	fctx, cancel := s.finishCtx(ctx)
	defer cancel()
	if err := s.Store.FinishOperation(fctx, op.ID, store.OpFailed, msg); err != nil {
		return err
	}
	return &Error{Status: status, Msg: msg, OperationID: op.ID}
}

// runEndpoint moves the cluster cl to endpoint next: the login, the ArgoCD
// record and the cluster row, and it ends the running Operation op. The
// caller holds the cluster lock. actor is who asked for the change, and ac is
// the ArgoCD of cl. An error that ended op is an *Error with OperationID.
func (s *Service) runEndpoint(ctx context.Context, actor string, ac *argocd.Client, cl store.Cluster, next adapter.Endpoint, in clusterlogin.Input, op store.Operation) (store.Cluster, store.Operation, error) {
	// The work below finishes its records even if the caller went away
	// (ctx is detached).
	failOp := func(status int, msg string) error { return s.failOp(ctx, op, status, msg) }

	res, err := s.Login.Login(ctx, cl, next, in)
	if err != nil {
		var le *clusterlogin.Error
		if errors.As(err, &le) {
			return cl, op, failOp(le.Status, le.Msg)
		}
		return cl, op, failOp(http.StatusBadGateway, err.Error())
	}
	if err := clusterlogin.CheckURLNow(ctx, s.Store, ac); err != nil {
		// Nothing changed in ArgoCD yet, so the caller can send it again.
		status := http.StatusInternalServerError
		var le *clusterlogin.Error
		if errors.As(err, &le) {
			status = le.Status
		}
		return cl, op, failOp(status, err.Error())
	}
	left, err := clusterlogin.Push(ctx, ac, cl, next.Server, res.Config, clusterlogin.MineOf(ctx, s.Store, cl))
	switch {
	case errors.Is(err, clusterlogin.ErrServerTaken), errors.Is(err, clusterlogin.ErrNameTaken):
		return cl, op, failOp(http.StatusConflict, err.Error())
	case err == nil, errors.Is(err, clusterlogin.ErrCleanup):
	case errors.Is(err, clusterlogin.ErrSave):
		return cl, op, failOp(http.StatusInternalServerError, err.Error())
	default:
		// The create failed. ArgoCD can still have the record, or save it later, and
		// the new server can stay in record_servers. The reconciler shows each of
		// these in last_error.
		return cl, op, failOp(http.StatusBadGateway, fmt.Sprintf("ArgoCD cluster record: %v", err))
	}

	// The new record is live. The row moves to it in every case.
	state, msg, status := store.OpSucceeded, "endpoint changed", http.StatusOK
	lastError := left.LastError(cl.Name, err)
	if err != nil {
		state, msg, status = store.OpFailed, lastError, http.StatusBadGateway
	}
	done, cancelDone := s.finishCtx(ctx)
	defer cancelDone()
	var out store.Cluster
	err = s.Store.InTx(done, func(tx *store.Tx) error {
		// No RV re-check: the cluster lock is held, and ArgoCD already
		// changed, so a 412 here would hide what happened. But when the lock was
		// lost, the row can be one of another call, and it stays as it is.
		cur, err := tx.GetClusterForUpdate(cl.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if !cur.SameLife(cl) {
			moved := cl
			moved.Endpoint = next
			return onboard.Lost(cur, moved, onboard.Made{Record: true})
		}
		if out, err = tx.SetClusterLogin(cl.Name, next, cl.AuthConfig, res.RefsHash); err != nil {
			return err
		}
		if lastError != "" {
			if out, err = tx.SetClusterError(cl.Name, lastError); err != nil {
				return err
			}
		}
		if err := tx.FinishOperation(op.ID, state, msg); err != nil {
			return err
		}
		// The audit row holds the cluster as the API shows it: no auth
		// config, no material.
		return tx.Audit(store.AuditEntry{Actor: actor, Action: "update-endpoint-applied", ObjectKind: "cluster", ObjectKey: cl.Name, Before: cl, After: out})
	})
	if err != nil {
		// ArgoCD has the new record but the row could not follow. Tell the
		// caller, and end the Operation in its own write, with its own time: the
		// wait for the row may have used up that of done.
		msg := "new endpoint is live in ArgoCD, but the cluster row was not updated: " + err.Error()
		fctx, cancel := s.finishCtx(ctx)
		defer cancel()
		if ferr := s.Store.FinishOperation(fctx, op.ID, store.OpFailed, msg); ferr != nil && s.Log != nil {
			s.Log.Error("could not finish operation after a failed row save", "operation", op.ID, "cluster", cl.Name, "err", ferr)
		}
		return cl, op, &Error{Status: http.StatusBadGateway, Msg: msg, OperationID: op.ID}
	}
	op, err = s.Store.GetOperation(done, op.ID)
	if err != nil {
		return out, op, err
	}
	if state == store.OpFailed {
		return out, op, &Error{Status: status, Msg: msg, OperationID: op.ID}
	}
	return out, op, nil
}

// EndEndpoint ends an endpoint change that is still RUNNING in no call: the server
// stopped or lost its database while the change ran. MoveEndpoint holds the cluster
// lock until it ends its Operation, so with the lock held here that call is gone, and
// its login material too. When another operation holds the lock, EndEndpoint returns an
// error that wraps store.ErrBusy and changes nothing.
func (s *Service) EndEndpoint(ctx context.Context, op store.Operation) error {
	release, err := s.Store.LockCluster(ctx, op.Cluster)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := s.detach(ctx)
	defer cancel()
	cur, err := s.Store.GetOperation(ctx, op.ID)
	if err != nil {
		return err
	}
	if cur.State != store.OpRunning {
		return nil // it ended while this pass waited for the lock
	}
	return s.Store.FinishOperation(ctx, op.ID, store.OpFailed,
		"this change did not finish, because runtime-manager stopped or lost its database while it ran; "+
			"it did not change the cluster in runtime-manager, but ArgoCD can have the new record: send the change again")
}
