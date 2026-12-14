package approval_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// funcGate is a gate whose calls the test writes. It keeps the order of the
// calls: the operation id of a Request, the ref of a Status.
type funcGate struct {
	request func(ctx context.Context, r adapter.ApprovalRequest) (string, error)
	status  func(ctx context.Context, ref string) (adapter.ApprovalDecision, error)

	mu    sync.Mutex
	calls []string
}

func (g *funcGate) Name() string { return "slow" }

func (g *funcGate) Request(ctx context.Context, r adapter.ApprovalRequest) (string, error) {
	g.called(r.OperationID)
	return g.request(ctx, r)
}

func (g *funcGate) Status(ctx context.Context, ref string) (adapter.ApprovalDecision, error) {
	g.called(ref)
	return g.status(ctx, ref)
}

func (g *funcGate) called(what string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, what)
}

// round runs one Poll and returns the calls that the gate got in it.
func (g *funcGate) round(t *testing.T, svc *approval.Service) []string {
	t.Helper()
	if err := svc.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	return g.take()
}

func (g *funcGate) take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.calls
	g.calls = nil
	return out
}

// hang waits for the end of the call, as a gate does that never answers.
func hang(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

var pending = adapter.ApprovalDecision{State: adapter.ApprovalPending}

// The gate makes the ticket and the client goes away before the answer. The ref
// is stored all the same, so the poller does not ask a second time.
func TestRequestedKeepsRefWhenCallerLeaves(t *testing.T) {
	e := newEnv(t)
	ctx, leave := context.WithCancel(context.Background())
	g := &funcGate{request: func(gctx context.Context, _ adapter.ApprovalRequest) (string, error) {
		leave()
		return "ticket-1", gctx.Err()
	}}
	e.svc.Gates["slow"] = g
	op := e.seed("install", "slow", "", store.OpWaitingApproval)

	e.svc.Requested(ctx, op, "install i1")

	if got := e.get(op.ID); got.GateRef != "ticket-1" {
		t.Errorf("gate_ref = %q, want ticket-1", got.GateRef)
	}
}

// The gate answers at the very end of its time. The save of the ref has its
// own time, so the ref is not lost.
func TestRequestedSavesLateRef(t *testing.T) {
	e := newEnv(t)
	e.svc.GateTimeout = 20 * time.Millisecond
	g := &funcGate{request: func(ctx context.Context, _ adapter.ApprovalRequest) (string, error) {
		<-ctx.Done()
		return "ticket-1", nil
	}}
	e.svc.Gates["slow"] = g
	op := e.seed("install", "slow", "", store.OpWaitingApproval)

	e.svc.Requested(context.Background(), op, "install i1")

	if got := e.get(op.ID); got.GateRef != "ticket-1" {
		t.Errorf("gate_ref = %q, want ticket-1", got.GateRef)
	}
}

// A caller that waits for ever on a gate that hangs: the gate timeout ends it,
// also when the caller has gone.
func TestRequestedEndsAtGateTimeout(t *testing.T) {
	e := newEnv(t)
	e.svc.GateTimeout = 20 * time.Millisecond
	e.svc.Gates["slow"] = &funcGate{request: func(ctx context.Context, _ adapter.ApprovalRequest) (string, error) {
		return "", hang(ctx)
	}}
	op := e.seed("install", "slow", "", store.OpWaitingApproval)
	done := make(chan struct{})
	go func() { defer close(done); e.svc.Requested(context.Background(), op, "install i1") }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Requested still waits on the gate")
	}
}

// The leader stops while the gate answers the poller. The ref is stored.
func TestPollKeepsRefAtStop(t *testing.T) {
	e := newEnv(t)
	ctx, stop := context.WithCancel(context.Background())
	e.svc.Gates["slow"] = &funcGate{request: func(context.Context, adapter.ApprovalRequest) (string, error) {
		stop()
		return "ticket-1", nil
	}}
	op := e.seed("install", "slow", "", store.OpWaitingApproval)
	e.backdate(op.ID)
	if err := e.svc.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.get(op.ID); got.GateRef != "ticket-1" {
		t.Errorf("gate_ref = %q, want ticket-1", got.GateRef)
	}
}

// One gate hangs with 3 older Operations. The decision of the other gate is
// applied while the first call still hangs. The stop of the leader ends the
// call, and Poll returns only after it.
func TestHangingGateHoldsUpOnlyItself(t *testing.T) {
	e := newEnv(t)
	e.svc.GateTimeout = 10 * time.Minute
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := false // written by the gate, read after Poll returns
	g := &funcGate{status: func(ctx context.Context, _ string) (adapter.ApprovalDecision, error) {
		err := hang(ctx)
		time.Sleep(20 * time.Millisecond) // a Poll that does not wait returns in this time
		ended = true
		return adapter.ApprovalDecision{}, err
	}}
	e.svc.Gates["slow"] = g
	for _, ref := range []string{"a", "b", "c"} {
		e.seed("install", "slow", ref, store.OpWaitingApproval)
	}
	healthy := e.waiting("install")

	done := make(chan error, 1)
	go func() { done <- e.svc.Poll(ctx) }()
	for deadline := time.Now().Add(15 * time.Second); e.get(healthy.ID).State != store.OpRunning; {
		if time.Now().After(deadline) {
			t.Error("the decision of the healthy gate waits for the gate that hangs")
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Poll = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Poll did not end with its context")
	}
	if !ended {
		t.Error("Poll returned while a call to a gate still ran")
	}
	if calls := g.take(); len(calls) != 1 {
		t.Errorf("calls to the gate that hangs = %v, want one", calls)
	}
}

// The first call that times out ends the round of the gate. The next round
// starts after that Operation, so it does not block the ones behind it.
func TestTimeoutEndsTheRoundOfTheGate(t *testing.T) {
	e := newEnv(t)
	e.svc.GateTimeout = 50 * time.Millisecond
	g := &funcGate{status: func(ctx context.Context, ref string) (adapter.ApprovalDecision, error) {
		if ref == "bad" {
			return adapter.ApprovalDecision{}, hang(ctx)
		}
		return pending, nil
	}}
	e.svc.Gates["slow"] = g
	for _, ref := range []string{"a", "bad", "b", "c"} {
		e.seed("install", "slow", ref, store.OpWaitingApproval)
	}
	for i, want := range [][]string{{"a", "bad"}, {"b", "c", "a", "bad"}, {"b", "c", "a", "bad"}} {
		if got := g.round(t, e.svc); !slices.Equal(got, want) {
			t.Errorf("round %d: calls %v, want %v", i+1, got, want)
		}
	}
}

// A gate that hangs for all gets one call in each round, and all its
// Operations get their turn, also when the last one that timed out is gone.
func TestEveryOperationOfAHangingGateGetsATurn(t *testing.T) {
	e := newEnv(t)
	e.svc.GateTimeout = 20 * time.Millisecond
	g := &funcGate{
		status: func(ctx context.Context, _ string) (adapter.ApprovalDecision, error) {
			return adapter.ApprovalDecision{}, hang(ctx)
		},
		request: func(ctx context.Context, _ adapter.ApprovalRequest) (string, error) {
			// The client of a gate can hide the cause.
			_ = hang(ctx)
			return "", errors.New("no answer")
		},
	}
	e.svc.Gates["slow"] = g
	e.seed("install", "slow", "a", store.OpWaitingApproval)
	b := e.seed("install", "slow", "b", store.OpWaitingApproval)
	noRef := e.seed("install", "slow", "", store.OpWaitingApproval)
	e.backdate(noRef.ID) // so it is the oldest
	var got []string
	for i := range 5 {
		got = append(got, g.round(t, e.svc)...)
		if i == 2 { // b was the last one
			if ok, err := e.st.FinishWaitingOperation(context.Background(), b.ID, store.OpCancelled, ""); err != nil || !ok {
				t.Fatal(ok, err)
			}
		}
	}
	if want := []string{noRef.ID, "a", "b", noRef.ID, "a"}; !slices.Equal(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
}

// Another error is an answer about one Operation. The round goes on.
func TestErrorDoesNotEndTheRound(t *testing.T) {
	e := newEnv(t)
	g := &funcGate{status: func(context.Context, string) (adapter.ApprovalDecision, error) {
		return adapter.ApprovalDecision{}, errors.New("answered 500")
	}}
	e.svc.Gates["slow"] = g
	for _, ref := range []string{"a", "b", "c"} {
		e.seed("install", "slow", ref, store.OpWaitingApproval)
	}
	for range 2 {
		if got := g.round(t, e.svc); !slices.Equal(got, []string{"a", "b", "c"}) {
			t.Errorf("calls %v, want a b c", got)
		}
	}
	if n := strings.Count(e.logs.String(), "answered 500"); n != 6 {
		t.Errorf("%d log lines with the error, want 6", n)
	}
}

// A gate that is slow but answers does not time out. Its round still ends
// after a minute, because the next round of every gate waits for it.
func TestSlowGateRoundHasALimit(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	now := time.Now()
	e.svc.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	g := &funcGate{status: func(context.Context, string) (adapter.ApprovalDecision, error) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(25 * time.Second)
		return pending, nil
	}}
	e.svc.Gates["slow"] = g
	for _, ref := range []string{"a", "b", "c", "d"} {
		e.seed("install", "slow", ref, store.OpWaitingApproval)
	}
	for i, want := range [][]string{{"a", "b", "c"}, {"d", "a", "b"}} {
		if got := g.round(t, e.svc); !slices.Equal(got, want) {
			t.Errorf("round %d: calls %v, want %v", i+1, got, want)
		}
	}
}
