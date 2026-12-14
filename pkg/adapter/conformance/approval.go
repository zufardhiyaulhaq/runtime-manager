package conformance

import (
	"context"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// GateController lets the suite move a ticket in the gate's approval system.
type GateController interface {
	Decide(ref string, d adapter.ApprovalDecision)
}

// ApprovalGate checks an adapter.ApprovalGate. newGate returns the gate and a
// GateController for its approval system. A nil GateController means the gate decides by itself (the
// none gate): the suite then checks only that Request and Status work and
// stop on a cancelled context. A Request that is repeated for the same
// operation must give the same ref.
func ApprovalGate(t *testing.T, newGate func(t *testing.T) (adapter.ApprovalGate, GateController)) {
	t.Helper()
	req := adapter.ApprovalRequest{OperationID: "op1", Kind: "install", Cluster: "c1", Instance: "i1", Actor: "alice", ApprovalRef: "ref-1", Summary: "install x on c1", CallbackURL: "https://rm.example.com/cb"}

	t.Run("request then decide", func(t *testing.T) {
		g, c := newGate(t)
		ctx := context.Background()
		ref, err := g.Request(ctx, req)
		if err != nil || ref == "" {
			t.Fatalf("Request = %q, %v", ref, err)
		}
		same := func() {
			t.Helper()
			if again, err := g.Request(ctx, req); err != nil || again != ref {
				t.Errorf("Request again for the same operation = %q, %v, want %q", again, err, ref)
			}
		}
		same()
		if c == nil {
			if _, err := g.Status(ctx, ref); err != nil {
				t.Fatalf("Status: %v", err)
			}
			return
		}
		expect(t, g, ref, adapter.ApprovalPending, "")
		c.Decide(ref, adapter.ApprovalDecision{State: adapter.ApprovalApproved, Message: "ok"})
		expect(t, g, ref, adapter.ApprovalApproved, "ok")
		same() // a late repeat opens no new ticket

		other := req
		other.OperationID = "op2"
		ref2, err := g.Request(ctx, other)
		if err != nil || ref2 == "" || ref2 == ref {
			t.Fatalf("Request for another operation = %q, %v (first %q)", ref2, err, ref)
		}
		expect(t, g, ref2, adapter.ApprovalPending, "")
		c.Decide(ref2, adapter.ApprovalDecision{State: adapter.ApprovalRejected, Message: "no"})
		expect(t, g, ref2, adapter.ApprovalRejected, "no")
	})

	t.Run("cancelled context", func(t *testing.T) {
		g, _ := newGate(t)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		cancel()
		if _, err := g.Request(ctx, req); err == nil {
			t.Error("Request with a cancelled context returned no error")
		}
		if _, err := g.Status(ctx, "ref"); err == nil {
			t.Error("Status with a cancelled context returned no error")
		}
	})
}

func expect(t *testing.T, g adapter.ApprovalGate, ref string, state adapter.ApprovalState, msg string) {
	t.Helper()
	d, err := g.Status(context.Background(), ref)
	if err != nil {
		t.Fatalf("Status(%q): %v", ref, err)
	}
	if d.State != state || d.Message != msg {
		t.Fatalf("Status(%q) = %+v, want %s %q", ref, d, state, msg)
	}
}
