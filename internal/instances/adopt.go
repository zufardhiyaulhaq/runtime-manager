package instances

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// maxPreviousApplications is the most Applications an adopt may name as removed.
const maxPreviousApplications = 10

// AdoptRequest is the optional body of :adopt.
type AdoptRequest struct {
	// PreviousApplications are the Applications the operator removed (with
	// cascade=false) before the adopt, as the app part of the
	// argocd.argoproj.io/tracking-id annotation names them: "<name>" for an
	// Application in ArgoCD's own namespace, "<namespace>_<name>" for one in
	// another namespace. The live objects still carry that tracking-id, so
	// ArgoCD reports a SharedResourceWarning. An object tracked by one of
	// these does not stop the adopt; any other owner still does.
	PreviousApplications []string `json:"previous_applications"`
}

// check validates the list: each entry non-empty, at most
// maxPreviousApplications, no entry twice.
func (r AdoptRequest) check() error {
	if len(r.PreviousApplications) > maxPreviousApplications {
		return fail(http.StatusUnprocessableEntity, "previous_applications lists %d Applications; at most %d are allowed", len(r.PreviousApplications), maxPreviousApplications)
	}
	seen := map[string]bool{}
	for i, a := range r.PreviousApplications {
		if strings.TrimSpace(a) == "" {
			return fail(http.StatusUnprocessableEntity, "previous_applications[%d] must not be empty", i)
		}
		if seen[a] {
			return fail(http.StatusUnprocessableEntity, "previous_applications names %q more than once", a)
		}
		seen[a] = true
	}
	return nil
}

// Adopt starts the takeover of an IMPORTED instance. It runs the PUT rules
// on the imported spec (all but the IMPORTED refusal) and, in one
// transaction, moves the generation on by one and creates a RUNNING Operation
// of kind adopt. The reconciler then compares the live objects with the
// chart and turns auto-sync on only when they match.
//
// A gated adopt changes no row: the Operation is WAITING_APPROVAL, and the
// generation moves on only when the gate approves it (Apply).
//
// The previous Applications of ar are stored in the Operation's params
// ("previous_applications"), gated or not, for the reconciler to read.
func (s *Service) Adopt(ctx context.Context, p adapter.Principal, cluster, name string, ifMatch int64, ar AdoptRequest) (*store.Operation, error) {
	if err := ar.check(); err != nil {
		return nil, err
	}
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
	if gate := s.gateFor(false, approval.KindAdopt, pl.cluster, pl.addon); gate != "" {
		summary := fmt.Sprintf("adopt %s %s (instance %s) on cluster %s", pl.addon.Name, pl.version.Version, name, cluster)
		params := map[string]any{"request": req, "freeform_role": s.Authorizer.Allow(p, adapter.ActionFreeform)}
		if prev := ar.PreviousApplications; len(prev) > 0 {
			summary += ", after removing " + strings.Join(prev, ", ")
			params["previous_applications"] = prev
		}
		return s.requestGated(ctx, p, approval.KindAdopt, gate, cluster, name, pl.existing, params, "", summary)
	}
	var params json.RawMessage
	if len(ar.PreviousApplications) > 0 {
		if params, err = json.Marshal(map[string]any{"previous_applications": ar.PreviousApplications}); err != nil {
			return nil, err
		}
	}
	var op store.Operation
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		inst, err := s.commitPut(tx, p.Subject, approval.KindAdopt, pl, "")
		if err != nil {
			return err
		}
		op, err = tx.CreateOperation(store.Operation{Kind: approval.KindAdopt, Cluster: cluster, Instance: name, TargetGeneration: inst.Generation, Actor: p.Subject, Params: params})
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
	pl, err := s.writeRules(ctx, cluster, name, req, ruleOptions{adopting: true})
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
	inst, err := s.commitPut(tx, op.Actor, approval.KindAdopt, pl, op.ID)
	return inst.Generation, err
}
