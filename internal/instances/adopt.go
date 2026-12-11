package instances

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Adopt starts the takeover of an IMPORTED instance. It runs the PUT rules
// on the imported spec (all but the IMPORTED refusal) and, in one
// transaction, moves the generation on by one and creates a RUNNING Operation
// of kind adopt. The reconciler then compares the live objects with the
// chart and turns auto-sync on only when they match.
//
// A gated adopt changes no row: the Operation is WAITING_APPROVAL, and the
// generation moves on only when the gate approves it (Apply).
func (s *Service) Adopt(ctx context.Context, p adapter.Principal, cluster, name string, ifMatch int64) (*store.Operation, error) {
	cur, err := s.Store.GetInstance(ctx, cluster, name)
	if err != nil {
		return nil, err
	}
	if cur.ManagementMode != "IMPORTED" {
		return nil, fail(http.StatusConflict, "instance is not imported")
	}
	if cur.RV != ifMatch {
		return nil, store.ErrConflict
	}
	req := adoptRequest(cur)
	pl, err := s.adoptRules(ctx, req, cur.Cluster, cur.Instance)
	if err != nil {
		return nil, err
	}
	if err := s.authorize(p, pl); err != nil {
		return nil, err
	}
	// The rules read the row again; it must still be the one If-Match named.
	if pl.existing.RV != ifMatch {
		return nil, store.ErrConflict
	}
	if gate := s.gateFor(false, "adopt", pl.cluster, pl.addon); gate != "" {
		summary := fmt.Sprintf("adopt %s %s (instance %s) on cluster %s", pl.addon.Name, pl.version.Version, name, cluster)
		params := map[string]any{"request": req, "freeform_role": s.Authorizer.Allow(p, adapter.ActionFreeform)}
		return s.requestGated(ctx, p, "adopt", gate, cluster, name, pl.existing, params, "", summary)
	}
	var op store.Operation
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		inst, err := s.commitPut(tx, p.Subject, "adopt", pl, "")
		if err != nil {
			return err
		}
		op, err = tx.CreateOperation(store.Operation{Kind: "adopt", Cluster: cluster, Instance: name, TargetGeneration: inst.Generation, Actor: p.Subject})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &op, nil
}

// adoptRequest is the spec an adopt checks: the imported row as it is.
func adoptRequest(i store.Instance) PutRequest {
	return PutRequest{Addon: i.Addon, Version: i.Version, Namespace: i.Namespace, Values: i.Values}
}

// adoptRules runs the write rules for an adopt of req. The row must exist
// and be IMPORTED.
func (s *Service) adoptRules(ctx context.Context, req PutRequest, cluster, name string) (*plan, error) {
	pl, err := s.writeRules(ctx, cluster, name, req, true)
	if err != nil {
		return nil, err
	}
	if pl.existing == nil || pl.existing.ManagementMode != "IMPORTED" {
		return nil, fail(http.StatusConflict, "instance is not imported")
	}
	return pl, nil
}

// applyAdopt runs the adopt rules again on today's catalog, the free-form
// rule with the role the request stored, and moves the generation on. The
// row must still be the IMPORTED row the request saw. It returns the new
// generation.
func (s *Service) applyAdopt(ctx context.Context, tx *store.Tx, op store.Operation, raw json.RawMessage, freeformRole bool, want *store.Instance) (int64, error) {
	if want == nil || want.ManagementMode != "IMPORTED" {
		return 0, &approval.Refused{Msg: changedWhileWaiting}
	}
	var req PutRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return 0, &approval.Refused{Msg: "the Operation request cannot be read: " + err.Error()}
	}
	pl, err := s.adoptRules(ctx, req, op.Cluster, op.Instance)
	if err != nil {
		return 0, err
	}
	if err := freeformRule(pl, freeformRole); err != nil {
		return 0, err
	}
	// The rules read the row outside tx. It is locked now, so it must be the
	// same row.
	if pl.existing.RV != want.RV {
		return 0, &approval.Refused{Msg: changedWhileWaiting}
	}
	inst, err := s.commitPut(tx, op.Actor, "adopt", pl, op.ID)
	return inst.Generation, err
}
