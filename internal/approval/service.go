package approval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Errors of the service. The API maps them to 409, 401, 404 and 403.
var (
	ErrNotWaiting   = errors.New("the operation is not waiting for approval")
	ErrBadSignature = errors.New("the approval callback is not valid")
	ErrNotFound     = errors.New("operation not found")
	ErrForbidden    = errors.New("forbidden")
	// ErrBusy: a callback found no free decision slot in time. The gate may
	// send it again; the poller retries by itself.
	ErrBusy = errors.New("too many approval decisions are running; try again later")
)

// defaultMaxDecisions is the decision limit when MaxConcurrentDecisions is 0
// (a small pool lowers it).
const defaultMaxDecisions = 4

// defaultDecisionWait is how long a callback waits for a free decision slot.
const defaultDecisionWait = 5 * time.Second

// gateTimeout bounds one call to a gate.
const gateTimeout = 10 * time.Second

// requestGrace is how long the poller leaves a new Operation with no gate ref
// alone, so it does not ask the gate a second time while Requested is still
// waiting on the first answer.
const requestGrace = 2 * gateTimeout

// Applier writes an approved change. The service gives it a transaction that
// already holds the Operation row lock, and op is the locked row, so it is
// still WAITING_APPROVAL. The applier writes its rows and calls
// tx.StartWaitingOperation (or tx.FinishWaitingOperation for kinds that finish
// at once); when that returns false it returns ErrNotWaiting. A returned
// *Refused means the change failed its checks: the service rolls the
// transaction back and ends the Operation FAILED with the message. Any other
// error rolls back and leaves the Operation waiting, so the next poll tries
// again.
type Applier func(ctx context.Context, tx *store.Tx, op store.Operation) error

// Refused is an applier's answer for a change that failed its checks.
type Refused struct{ Msg string }

func (r *Refused) Error() string { return r.Msg }

// Service asks gates for approval and turns their decisions into Operation
// states. Every decision moves the Operation out of WAITING_APPROVAL with a
// conditional update, so only one decision wins.
type Service struct {
	Store        *store.Store
	Policy       *Policy
	Gates        map[string]adapter.ApprovalGate
	Appliers     map[string]Applier // by Operation kind
	Authz        adapter.Authorizer // for Cancel (D6)
	CallbackBase string
	Log          *slog.Logger
	Now          func() time.Time
	// MaxConcurrentDecisions bounds how many decisions (Poll and Callback)
	// apply at the same time. An applier holds a transaction and still reads
	// through the pool, so this must stay below the pool size. 0 means 4, or
	// half the pool when the pool has fewer than 8 connections.
	MaxConcurrentDecisions int
	// DecisionWait is how long a callback waits for a free slot before it
	// returns ErrBusy. 0 means 5 s. Poll waits until its context ends.
	DecisionWait time.Duration

	semOnce sync.Once
	sem     chan struct{}
}

func (s *Service) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Service) slots() chan struct{} {
	s.semOnce.Do(func() {
		n := s.MaxConcurrentDecisions
		if n <= 0 {
			n = defaultMaxDecisions
			if s.Store != nil {
				if half := int(s.Store.Pool().Config().MaxConns) / 2; half < n {
					n = max(1, half)
				}
			}
		}
		s.sem = make(chan struct{}, n)
	})
	return s.sem
}

// decideLimited runs decide inside a decision slot. A pending decision needs
// no slot. wait 0 waits until ctx ends; else after wait it returns ErrBusy.
func (s *Service) decideLimited(ctx context.Context, op store.Operation, d adapter.ApprovalDecision, wait time.Duration) error {
	if d.State == adapter.ApprovalPending {
		return nil
	}
	sem := s.slots()
	var timeout <-chan time.Time
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-timeout:
		return ErrBusy
	}
	defer func() { <-sem }()
	return s.decide(ctx, op, d)
}

// GateFor returns the gate for a change, or "" when it is not gated.
func (s *Service) GateFor(sub Subject) string {
	if s.Policy == nil {
		return ""
	}
	return s.Policy.GateFor(sub)
}

// Requested asks the gate of a new waiting Operation for approval and stores
// the gate's ref. Call it after the Operation is committed. Errors are only
// logged: the poller asks again while the ref is empty.
func (s *Service) Requested(ctx context.Context, op store.Operation, summary string) {
	gate, ok := s.Gates[op.Gate]
	if !ok {
		s.log().Error("approval: the operation names an unknown gate", "operation", op.ID, "gate", op.Gate)
		return
	}
	s.request(ctx, gate, op, summary)
}

func (s *Service) request(ctx context.Context, gate adapter.ApprovalGate, op store.Operation, summary string) {
	gctx, cancel := context.WithTimeout(ctx, gateTimeout)
	ref, err := gate.Request(gctx, adapter.ApprovalRequest{
		OperationID: op.ID, Kind: op.Kind, Cluster: op.Cluster, Instance: op.Instance, Actor: op.Actor,
		ApprovalRef: op.ApprovalRef, Summary: summary, CallbackURL: s.callbackURL(op.ID),
	})
	cancel()
	if err != nil {
		s.log().Warn("approval: the gate did not take the request; the poller will ask again",
			"operation", op.ID, "gate", op.Gate, "error", err)
		return
	}
	if ref == "" {
		s.log().Warn("approval: the gate returned an empty ref; the poller will ask again", "operation", op.ID, "gate", op.Gate)
		return
	}
	ok, err := s.Store.SetOperationGateRef(ctx, op.ID, ref)
	if err != nil {
		s.log().Error("approval: could not store the gate ref", "operation", op.ID, "gate", op.Gate, "error", err)
		return
	}
	if !ok {
		// Another path stored a ref first, or the operation is no longer
		// waiting. The first ref stays; this one is not used.
		s.log().Warn("approval: the operation already has a gate ref or is not waiting; this ref is not used",
			"operation", op.ID, "gate", op.Gate, "unused_ref", ref)
	}
}

func (s *Service) callbackURL(id string) string {
	if s.CallbackBase == "" {
		return ""
	}
	return strings.TrimSuffix(s.CallbackBase, "/") + "/v1/operations/" + id + ":approval-callback"
}

// defaultSummary is the summary the poller sends when it asks again. cl is the
// cluster of op: the offboard of an adopted one is a release.
func defaultSummary(op store.Operation, cl store.Cluster) string {
	if op.Kind == KindOffboard && cl.Origin == store.OriginAdopted {
		return "release of cluster " + op.Cluster + "; its ArgoCD cluster record and login stay"
	}
	if op.Instance == "" {
		return op.Kind + " on cluster " + op.Cluster
	}
	return op.Kind + " " + op.Instance + " on cluster " + op.Cluster
}

// Poll checks every waiting Operation once: it asks the gate when there is no
// ref yet, else it reads the decision and applies it. One Operation's error
// never stops the others. Poll returns an error only when listing fails.
func (s *Service) Poll(ctx context.Context) error {
	ops, err := s.Store.WaitingOperations(ctx)
	if err != nil {
		return fmt.Errorf("approval: list waiting operations: %w", err)
	}
	for _, op := range ops {
		if ctx.Err() != nil {
			return nil
		}
		gate, ok := s.Gates[op.Gate]
		if !ok {
			s.log().Error("approval: the operation names an unknown gate", "operation", op.ID, "gate", op.Gate)
			continue
		}
		if op.GateRef == "" {
			// A new Operation: Requested may still be waiting on the gate.
			if s.now().Sub(op.CreatedAt) < requestGrace {
				continue
			}
			cl, err := s.Store.GetCluster(ctx, op.Cluster)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				s.log().Error("approval: could not read the cluster of the operation", "operation", op.ID, "error", err)
				continue
			}
			s.request(ctx, gate, op, defaultSummary(op, cl))
			continue
		}
		d, err := s.status(ctx, gate, op.GateRef)
		if err != nil {
			s.log().Warn("approval: could not read the decision from the gate", "operation", op.ID, "gate", op.Gate, "error", err)
			continue
		}
		s.logDecideErr(op, s.decideLimited(ctx, op, d, 0))
	}
	return nil
}

func (s *Service) status(ctx context.Context, gate adapter.ApprovalGate, ref string) (adapter.ApprovalDecision, error) {
	ctx, cancel := context.WithTimeout(ctx, gateTimeout)
	defer cancel()
	return gate.Status(ctx, ref)
}

func (s *Service) logDecideErr(op store.Operation, err error) {
	switch {
	case err == nil:
	case errors.Is(err, ErrNotWaiting):
		// Another path (callback, cancel, supersede) won. This is normal.
		s.log().Debug("approval: the operation was already decided", "operation", op.ID)
	case errors.Is(err, context.Canceled):
		// The poller is stopping; the next leader polls again.
	default:
		s.log().Error("approval: could not apply the decision", "operation", op.ID, "gate", op.Gate, "error", err)
	}
}

// Callback takes a signed decision from a gate. The order is: the Operation
// must exist (ErrNotFound), its gate must verify the callback and the ref must
// be the Operation's gate_ref (ErrBadSignature), then the decision is applied
// (ErrNotWaiting when another decision won). A pending callback does nothing.
func (s *Service) Callback(ctx context.Context, id string, h http.Header, body []byte) error {
	op, err := s.Store.GetOperation(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		s.log().Error("approval: could not read the operation of a callback", "operation", id, "error", err)
		return err
	}
	v, ok := s.Gates[op.Gate].(adapter.CallbackVerifier)
	if !ok {
		return fmt.Errorf("%w: gate %q does not take callbacks", ErrBadSignature, op.Gate)
	}
	ref, d, err := v.VerifyCallback(h, body, s.now())
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBadSignature, err)
	}
	if op.GateRef == "" || ref != op.GateRef {
		return fmt.Errorf("%w: the ref is not the operation's gate ref", ErrBadSignature)
	}
	wait := s.DecisionWait
	if wait <= 0 {
		wait = defaultDecisionWait
	}
	err = s.decideLimited(ctx, op, d, wait)
	switch {
	case err == nil, errors.Is(err, ErrNotWaiting):
	case errors.Is(err, ErrBusy):
		s.log().Warn("approval: no free decision slot for a callback; the gate may send it again", "operation", op.ID, "gate", op.Gate)
	default:
		s.log().Error("approval: could not apply the callback decision", "operation", op.ID, "kind", op.Kind, "gate", op.Gate, "error", err)
	}
	return err
}

// cancelAction is the role a cancel needs: the role of the original write.
func cancelAction(kind string) adapter.Action {
	switch kind {
	case KindInstall, KindUpdate, KindUninstall, KindAdopt, KindNamespaceDelete:
		return adapter.ActionWriteInstance
	}
	return adapter.ActionAdmin
}

// Cancel ends a waiting Operation CANCELLED. Order: the Operation must exist
// (ErrNotFound), the principal needs the role of the original write
// (ErrForbidden), and it must still be waiting (ErrNotWaiting).
func (s *Service) Cancel(ctx context.Context, p adapter.Principal, id string) (store.Operation, error) {
	var out store.Operation
	err := s.Store.InTx(ctx, func(tx *store.Tx) error {
		op, err := tx.GetOperationForUpdate(id)
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if s.Authz == nil || !s.Authz.Allow(p, cancelAction(op.Kind)) {
			return ErrForbidden
		}
		msg := "cancelled by " + p.Subject
		ok, err := tx.FinishWaitingOperation(op.ID, store.OpCancelled, msg)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: only a waiting Operation can be cancelled; to undo a running change, PUT the older version", ErrNotWaiting)
		}
		if out, err = tx.GetOperationForUpdate(op.ID); err != nil {
			return err
		}
		return tx.Audit(decisionAudit(p.Subject, "cancel", out, ""))
	})
	if err != nil {
		return store.Operation{}, err
	}
	return out, nil
}

// decide applies a gate decision to a waiting Operation.
func (s *Service) decide(ctx context.Context, op store.Operation, d adapter.ApprovalDecision) error {
	actor := "gate:" + op.Gate
	switch d.State {
	case adapter.ApprovalPending:
		return nil
	case adapter.ApprovalRejected:
		msg := "rejected by " + op.Gate
		if d.Message != "" {
			msg += ": " + d.Message
		}
		return s.finish(ctx, op.ID, store.OpFailed, msg, actor, "reject", d.Message)
	case adapter.ApprovalApproved:
	default:
		return fmt.Errorf("approval: unknown decision state %q", d.State)
	}

	apply, ok := s.Appliers[op.Kind]
	if !ok {
		s.log().Error("approval: no applier for the operation kind", "operation", op.ID, "kind", op.Kind)
		return s.finish(ctx, op.ID, store.OpFailed, "no applier for kind "+op.Kind, actor, "approve", d.Message)
	}
	err := s.Store.InTx(ctx, func(tx *store.Tx) error {
		cur, err := tx.GetOperationForUpdate(op.ID)
		if err != nil {
			return err
		}
		if cur.State != store.OpWaitingApproval {
			return ErrNotWaiting
		}
		if err := apply(ctx, tx, cur); err != nil {
			return err
		}
		after, err := tx.GetOperationForUpdate(op.ID)
		if err != nil {
			return err
		}
		if after.State == store.OpWaitingApproval {
			return fmt.Errorf("the applier for kind %s left the operation waiting", op.Kind)
		}
		return tx.Audit(decisionAudit(actor, "approve", after, d.Message))
	})
	var refused *Refused
	switch {
	case err == nil:
		return nil
	case errors.As(err, &refused):
		return s.finish(ctx, op.ID, store.OpFailed, refused.Msg, actor, "approve", d.Message)
	case errors.Is(err, ErrNotWaiting):
		return ErrNotWaiting
	default:
		return fmt.Errorf("apply approved %s: %w", op.Kind, err)
	}
}

// finish ends a waiting Operation and writes the decision audit row in the
// same transaction. ErrNotWaiting when another decision won.
func (s *Service) finish(ctx context.Context, id, state, msg, actor, action, gateMsg string) error {
	return s.Store.InTx(ctx, func(tx *store.Tx) error {
		ok, err := tx.FinishWaitingOperation(id, state, msg)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotWaiting
		}
		op, err := tx.GetOperationForUpdate(id)
		if err != nil {
			return err
		}
		return tx.Audit(decisionAudit(actor, action, op, gateMsg))
	})
}

func decisionAudit(actor, action string, op store.Operation, gateMsg string) store.AuditEntry {
	after := map[string]string{"state": op.State, "message": op.Message}
	if gateMsg != "" {
		after["gate_message"] = gateMsg
	}
	return store.AuditEntry{
		Actor: actor, Action: action, ObjectKind: "operation", ObjectKey: op.ID,
		Before: map[string]string{"state": store.OpWaitingApproval},
		After:  after,
	}
}
