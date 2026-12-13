package clusterops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Offboard modes.
const (
	ModeOrphan    = "orphan"
	ModeUninstall = "uninstall"
)

// OffboardParams are the params of an offboard Operation that started at
// once. A gated offboard stores {"request": {"mode": m}, "rv": rv} instead;
// OffboardMode reads both.
type OffboardParams struct {
	Mode string `json:"mode"`
}

// offboardRequest is the params of an offboard that waits for approval. RV is
// the cluster row the request was checked against.
type offboardRequest struct {
	Request OffboardParams `json:"request"`
	RV      int64          `json:"rv"`
}

// OffboardMode returns the mode of an offboard Operation, from its params.
func OffboardMode(params json.RawMessage) string {
	var p struct {
		OffboardParams
		Request OffboardParams `json:"request"`
	}
	_ = json.Unmarshal(params, &p)
	if p.Mode != "" {
		return p.Mode
	}
	return p.Request.Mode
}

// Removal names what DELETE does to cl, for messages and audit actions:
// "offboard", or "release" for an adopted cluster, whose ArgoCD record and
// login stay. The Operation kind is offboard for both.
func Removal(cl store.Cluster) string {
	if cl.Origin == store.OriginAdopted {
		return "release"
	}
	return "offboard"
}

// Offboard starts the removal of a cluster from ArgoCD, as an Operation of
// kind offboard that the reconciler runs (decision D7). mode is orphan (the
// default: every object stays on the cluster) or uninstall (each instance
// goes with its own uninstall_policy, dependents first).
//
// A READY cluster becomes OFFBOARDING, and its instances are disabled, in the
// same transaction that creates the Operation. An OFFBOARDING cluster returns
// its running offboard, or starts a new one when the last one failed. The
// call holds the cluster lock, so it never overlaps a rotation or an
// endpoint change.
//
// An adopted cluster is released: the same, but its ArgoCD record and login
// stay. An ONBOARDING one can be released too, without approval: it is the way
// out of an adopt that cannot be finished.
//
// When an approval rule matches a READY cluster, nothing changes: the
// Operation is WAITING_APPROVAL and ApplyOffboard starts it once approved.
func (s *Service) Offboard(ctx context.Context, p adapter.Principal, cluster string, ifMatch int64, mode string) (store.Operation, error) {
	var op store.Operation
	if mode == "" {
		mode = ModeOrphan
	}
	if mode != ModeOrphan && mode != ModeUninstall {
		return op, fail(http.StatusBadRequest, "mode must be %s or %s", ModeOrphan, ModeUninstall)
	}
	cl, unlock, err := s.lock(ctx, cluster, ifMatch)
	if err != nil {
		return op, err
	}
	release := sync.OnceFunc(unlock)
	defer release()
	adopted := cl.Origin == store.OriginAdopted
	switch {
	case cl.State == store.ClusterReady, cl.State == store.ClusterOffboarding, adopted && cl.State == store.ClusterOnboarding:
	case adopted:
		return op, fail(http.StatusConflict, "cluster %s is %s; a release needs a READY or ONBOARDING cluster", cluster, cl.State)
	default:
		return op, fail(http.StatusConflict, "cluster %s is %s; offboarding needs a READY cluster", cluster, cl.State)
	}
	if gate := s.gateFor(approval.KindOffboard, cl); gate != "" && cl.State == store.ClusterReady {
		// As in MoveEndpoint: once the lock is held, the caller going away
		// does not stop the request or the gate call.
		dctx, cancel := s.detach(ctx)
		defer cancel()
		params := offboardRequest{Request: OffboardParams{Mode: mode}, RV: cl.RV}
		summary := fmt.Sprintf("%s cluster %s (mode %s)", Removal(cl), cluster, mode)
		if adopted {
			summary += "; its ArgoCD cluster record and login stay"
		}
		op, err := s.requestGated(dctx, p, approval.KindOffboard, gate, cl, params, params.Request)
		if err != nil {
			return op, err
		}
		release() // the gate call below needs no lock
		return s.requested(dctx, op, summary), nil
	}
	params, _ := json.Marshal(OffboardParams{Mode: mode})
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		cur, err := tx.GetClusterForUpdate(cluster)
		if err != nil {
			return err
		}
		if cur.RV != cl.RV {
			return store.ErrConflict
		}
		if cur.State == store.ClusterOffboarding {
			running, err := tx.RunningClusterOperation(cluster, approval.KindOffboard)
			if err != nil {
				return err
			}
			if running != nil {
				if rm := OffboardMode(running.Params); rm != mode {
					what := "an offboard"
					if adopted {
						what = "a release"
					}
					return fail(http.StatusConflict, "%s with mode=%s is running (operation %s)", what, rm, running.ID)
				}
				op = *running
				return nil
			}
		}
		op, err = startOffboard(tx, p.Subject, cur, store.Operation{Kind: approval.KindOffboard, Cluster: cluster, Actor: p.Subject, Params: params})
		return err
	})
	return op, err
}

// startOffboard writes the start of an offboard inside tx: the cluster (READY,
// or ONBOARDING when Offboard let it through) becomes OFFBOARDING, its
// instances are disabled, and op starts. op is a new Operation to create, or
// (with an ID) an approved one that waits. cur is the locked cluster row.
// Offboard and ApplyOffboard both use it.
func startOffboard(tx *store.Tx, actor string, cur store.Cluster, op store.Operation) (store.Operation, error) {
	out := cur
	var err error
	if cur.State != store.ClusterOffboarding {
		if out, err = tx.SetClusterState(cur.Name, store.ClusterOffboarding); err != nil {
			return op, err
		}
	}
	// Also on a retry: it disables nothing new, but it ends instance
	// Operations that should not exist on an OFFBOARDING cluster.
	msg := "the cluster is being offboarded"
	if cur.Origin == store.OriginAdopted {
		msg = "the cluster is being released"
	}
	if _, err := tx.DisableClusterInstances(cur.Name, msg); err != nil {
		return op, err
	}
	if err := endClusterChanges(tx, cur.Name, msg); err != nil {
		return op, err
	}
	if op.ID == "" {
		if op, err = tx.CreateOperation(op); err != nil {
			return op, err
		}
	} else {
		ok, err := tx.StartWaitingOperation(op.ID, 0)
		if err != nil {
			return op, err
		}
		if !ok {
			return op, approval.ErrNotWaiting
		}
	}
	// The audit row holds the cluster as the API shows it: no auth
	// config, no access config.
	return op, tx.Audit(store.AuditEntry{Actor: actor, Action: Removal(cur) + "-start", ObjectKind: "cluster", ObjectKey: cur.Name, Before: cur, After: out})
}

// endClusterChanges ends, with msg, the endpoint changes (running or waiting)
// and the waiting namespace deletes of a cluster that starts offboarding.
// Nothing else would end them: the reconciler runs them only on a READY
// cluster. Both offboard paths hold the cluster lock, so RunEndpoint is not in
// the middle of one.
func endClusterChanges(tx *store.Tx, cluster, msg string) error {
	if err := tx.FinishClusterOperations(cluster, approval.KindUpdateEndpoint, store.OpFailed, msg); err != nil {
		return err
	}
	if err := tx.FinishWaitingClusterOperations(cluster, approval.KindUpdateEndpoint, store.OpFailed, msg); err != nil {
		return err
	}
	return tx.FinishWaitingClusterOperations(cluster, approval.KindNamespaceDelete, store.OpFailed, msg)
}

// ApplyOffboard starts an approved offboard. It is the approval Applier for
// kind offboard: tx already holds the Operation row lock. The cluster must
// still be READY and unchanged since the request (params.rv). It takes the
// cluster lock for the rest of tx, as Offboard does; when another operation
// holds it, the Operation keeps waiting and the next poll tries again.
func (s *Service) ApplyOffboard(ctx context.Context, tx *store.Tx, op store.Operation) error {
	var prm offboardRequest
	if err := json.Unmarshal(op.Params, &prm); err != nil {
		return &approval.Refused{Msg: "the Operation params cannot be read: " + err.Error()}
	}
	ok, err := tx.TryLockCluster(op.Cluster)
	if err != nil {
		return err
	}
	if !ok {
		return store.ErrBusy
	}
	cur, err := s.approvedCluster(tx, op, prm.RV)
	if err != nil {
		return err
	}
	_, err = startOffboard(tx, op.Actor, cur, op)
	return err
}
