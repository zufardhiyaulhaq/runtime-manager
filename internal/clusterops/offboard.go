package clusterops

import (
	"context"
	"encoding/json"
	"net/http"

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
	defer unlock()
	if cl.State != store.ClusterReady && cl.State != store.ClusterOffboarding {
		return op, fail(http.StatusConflict, "cluster %s is %s; offboarding needs a READY cluster", cluster, cl.State)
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
			running, err := tx.RunningClusterOperation(cluster, "offboard")
			if err != nil {
				return err
			}
			if running != nil {
				var rp OffboardParams
				_ = json.Unmarshal(running.Params, &rp)
				if rp.Mode != mode {
					return fail(http.StatusConflict, "an offboard with mode=%s is running (operation %s)", rp.Mode, running.ID)
				}
				op = *running
				return nil
			}
		}
		out := cur
		if cur.State == store.ClusterReady {
			if out, err = tx.SetClusterState(cluster, store.ClusterOffboarding); err != nil {
				return err
			}
		}
		// Also on a retry: it disables nothing new, but it ends instance
		// Operations that should not exist on an OFFBOARDING cluster.
		if _, err := tx.DisableClusterInstances(cluster); err != nil {
			return err
		}
		if op, err = tx.CreateOperation(store.Operation{Kind: "offboard", Cluster: cluster, Actor: p.Subject, Params: params}); err != nil {
			return err
		}
		// The audit row holds the cluster as the API shows it: no auth
		// config, no access config.
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "offboard-start", ObjectKind: "cluster", ObjectKey: cluster, Before: cur, After: out})
	})
	return op, err
}
