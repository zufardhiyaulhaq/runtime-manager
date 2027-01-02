package instances

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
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
// The previous Applications of ar are stored in the Operation's params
// ("previous_applications"), for the reconciler to read.
func (s *Service) Adopt(ctx context.Context, actor, cluster, name string, ifMatch int64, ar AdoptRequest) (*store.Operation, error) {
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
	// The rules read the row again; it must still be the one If-Match named.
	if pl.existing.RV != ifMatch {
		return nil, store.ErrConflict
	}
	var params json.RawMessage
	if len(ar.PreviousApplications) > 0 {
		if params, err = json.Marshal(map[string]any{"previous_applications": ar.PreviousApplications}); err != nil {
			return nil, err
		}
	}
	var op store.Operation
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		inst, err := s.commitPut(tx, actor, store.KindAdopt, pl)
		if err != nil {
			return err
		}
		op, err = tx.CreateOperation(store.Operation{Kind: store.KindAdopt, Cluster: cluster, Instance: name, TargetGeneration: inst.Generation, Actor: actor, Params: params})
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
