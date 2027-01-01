package clusterops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Offboard modes.
const (
	ModeOrphan    = "orphan"
	ModeUninstall = "uninstall"
)

// OffboardParams are the params of an offboard Operation.
type OffboardParams struct {
	Mode string `json:"mode"`
}

// OffboardMode returns the mode of an offboard Operation, from its params.
func OffboardMode(params json.RawMessage) string {
	var p OffboardParams
	_ = json.Unmarshal(params, &p)
	return p.Mode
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
// stay.
//
// An ONBOARDING cluster can be removed too: it is the way out of
// an onboarding or an adopt that cannot be finished. When the onboarding made no
// ArgoCD record, the call ends the offboard itself (see removeOnboarding).
func (s *Service) Offboard(ctx context.Context, actor, cluster string, ifMatch int64, mode string) (store.Operation, error) {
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
	defer unlock()
	adopted := cl.Origin == store.OriginAdopted
	switch {
	case cl.State == store.ClusterReady, cl.State == store.ClusterOffboarding, cl.State == store.ClusterOnboarding:
	case adopted:
		return op, fail(http.StatusConflict, "cluster %s is %s; a release needs a READY or ONBOARDING cluster", cluster, cl.State)
	default:
		return op, fail(http.StatusConflict, "cluster %s is %s; an offboard needs a READY or ONBOARDING cluster", cluster, cl.State)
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
			running, err := tx.RunningClusterOperation(cluster, store.KindOffboard)
			if err != nil {
				return err
			}
			if running != nil {
				if rm := OffboardMode(running.Params); rm != mode {
					what := "an offboard"
					if adopted {
						what = "a release"
					}
					return fail(http.StatusConflict, "%s with mode=%s is running (operation %s)%s", what, rm, running.ID, s.orphanLater(cluster, rm))
				}
				op = *running
				return nil
			}
		}
		op, err = startOffboard(tx, actor, cur, store.Operation{Kind: store.KindOffboard, Cluster: cluster, Actor: actor, Params: params})
		if err == nil && cur.MadeNoRecord() {
			op, err = s.removeOnboarding(tx, cur, op)
		}
		return err
	})
	return op, err
}

// removeOnboarding ends, in tx, the offboard op that just started for cur: an
// onboarding that made no ArgoCD record. It asks ArgoCD nothing, so it also works
// when the ArgoCD instance is down, has no token or has a wrong url. cur is the
// locked row from before the start.
//
// The caller holds the cluster lock, so no onboard call runs, except one that lost the
// lock. Before such a call sends its create, it saves the server in the row that it
// wrote. That save refuses every other row: this one after the DELETE, and also a new
// one with the name. When the save was first, cur has the server and this function is
// not called.
func (s *Service) removeOnboarding(tx *store.Tx, cur store.Cluster, op store.Operation) (store.Operation, error) {
	msg := "the onboarding was removed"
	if !cur.RecordsForgotten { // FinishOffboard says what is known then
		msg += "; runtime-manager had made no ArgoCD record"
	}
	if left := s.leftovers(cur); left != "" {
		msg += fmt.Sprintf("; its login may have left %s on the cluster: delete them there when no other login uses them", left)
	}
	if err := FinishOffboard(tx, op.Actor, cur.Name, msg); err != nil {
		return op, err
	}
	return tx.GetOperationForUpdate(op.ID)
}

// leftovers names what the auth strategy of cl may have made on the cluster, or ""
// when it makes nothing there.
func (s *Service) leftovers(cl store.Cluster) string {
	strategy := s.Login.Strategies[cl.AuthStrategy]
	if l, ok := strategy.(adapter.Leftovers); ok {
		return l.Leftovers(cl.AuthConfig)
	}
	if _, ok := strategy.(adapter.Cleaner); ok {
		return "objects of the auth strategy " + cl.AuthStrategy
	}
	return ""
}

// FinishOffboard writes the end of an offboard inside tx: the instances are
// DISABLED, the cluster is OFFBOARDED, its orphan rows are gone, and its running
// offboard SUCCEEDED with msg. When a change of the url made runtime-manager forget the
// records of an unfinished onboarding, it adds that to msg. It does nothing when the
// cluster is not OFFBOARDING.
func FinishOffboard(tx *store.Tx, actor, cluster, msg string) error {
	cur, err := tx.GetClusterForUpdate(cluster)
	if err != nil {
		return err
	}
	if cur.State != store.ClusterOffboarding {
		return nil
	}
	if cur.Unfinished && cur.RecordsForgotten {
		msg += fmt.Sprintf("; runtime-manager forgot the ArgoCD records of this onboarding when the url of ArgoCD instance %s changed: look for a record %s and a project %s in the old and in the new ArgoCD", cur.ArgoCDInstance, cluster, onboard.ProjectName(cluster))
	}
	if err := tx.FinishClusterInstances(cluster); err != nil {
		return err
	}
	out, err := tx.SetClusterState(cluster, store.ClusterOffboarded)
	if err != nil {
		return err
	}
	// An OFFBOARDED cluster is never scanned again, so its orphan rows go now.
	if err := tx.DeleteClusterOrphans(cluster); err != nil {
		return err
	}
	// Every running offboard of the cluster: a DELETE may have started a new one
	// after the one that the caller works on timed out.
	if err := tx.FinishClusterOperations(cluster, store.KindOffboard, store.OpSucceeded, msg); err != nil {
		return err
	}
	// The audit row holds the cluster as the API shows it: no auth config, no
	// access config, no login material.
	return tx.Audit(store.AuditEntry{Actor: actor, Action: Removal(cur), ObjectKind: "cluster", ObjectKey: cluster, Before: cur, After: out})
}

// GoneRemedy is the step that removes a cluster that does not exist any more: its
// uninstall cannot end.
func GoneRemedy(cluster string) string {
	return fmt.Sprintf("send DELETE /v1/clusters/%s?mode=orphan", cluster)
}

// orphanLater says when mode=orphan is possible while an offboard with mode running
// runs. Nothing cancels that one.
func (s *Service) orphanLater(cluster, running string) string {
	if running != ModeUninstall {
		return ""
	}
	after := "reconcile.operation_timeout"
	if s.OperationTimeout > 0 {
		after += fmt.Sprintf(" (%s)", shortDuration(s.OperationTimeout))
	}
	return fmt.Sprintf(": wait until it ends. If the cluster does not exist any more, it ends FAILED when ArgoCD works and begins no new delete for %s. Then %s", after, GoneRemedy(cluster))
}

// shortDuration is d as the config file has it: 15m, and not 15m0s.
func shortDuration(d time.Duration) string {
	out := d.String()
	for _, zero := range []string{"m0s", "h0m"} {
		if strings.HasSuffix(out, zero) {
			out = out[:len(out)-2]
		}
	}
	return out
}

// startOffboard writes the start of an offboard inside tx: the cluster (READY, or
// ONBOARDING) becomes OFFBOARDING, its instances are disabled, and op is created. cur
// is the locked cluster row.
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
	// Nothing else would end them: the reconciler does it only on a READY cluster.
	if err := tx.FinishClusterOperations(cur.Name, store.KindUpdateEndpoint, store.OpFailed, msg); err != nil {
		return op, err
	}
	if op, err = tx.CreateOperation(op); err != nil {
		return op, err
	}
	// The audit row holds the cluster as the API shows it: no auth
	// config, no access config.
	return op, tx.Audit(store.AuditEntry{Actor: actor, Action: Removal(cur) + "-start", ObjectKind: "cluster", ObjectKey: cur.Name, Before: cur, After: out})
}
