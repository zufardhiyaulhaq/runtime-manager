// Package approvaltest is a shared test suite for ApprovalGate adapters.
package approvaltest

import (
	"context"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Controller lets the suite move a ticket in the gate's approval system.
type Controller interface {
	Decide(ref string, d adapter.ApprovalDecision)
}

// Run checks a gate. newGate returns the gate and a Controller for its
// approval system. A nil Controller means the gate decides by itself (the
// none gate): the suite then checks only that Request and Status work and
// stop on a cancelled context.
func Run(t *testing.T, newGate func(t *testing.T) (adapter.ApprovalGate, Controller)) {
	t.Helper()
	req := adapter.ApprovalRequest{OperationID: "op1", Kind: "install", Cluster: "c1", Instance: "i1", Actor: "alice", ApprovalRef: "ref-1", Summary: "install x on c1", CallbackURL: "https://rm.example.com/cb"}

	t.Run("request then decide", func(t *testing.T) {
		g, c := newGate(t)
		ctx := context.Background()
		ref, err := g.Request(ctx, req)
		if err != nil || ref == "" {
			t.Fatalf("Request = %q, %v", ref, err)
		}
		if c == nil {
			if _, err := g.Status(ctx, ref); err != nil {
				t.Fatalf("Status: %v", err)
			}
			return
		}
		expect(t, g, ref, adapter.ApprovalPending, "")
		c.Decide(ref, adapter.ApprovalDecision{State: adapter.ApprovalApproved, Message: "ok"})
		expect(t, g, ref, adapter.ApprovalApproved, "ok")

		ref2, err := g.Request(ctx, req)
		if err != nil || ref2 == "" || ref2 == ref {
			t.Fatalf("second Request = %q, %v (first %q)", ref2, err, ref)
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
