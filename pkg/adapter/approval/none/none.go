// Package none is the built-in gate that approves everything. The policy
// treats gate "none" as "not gated", so it is never asked in practice.
package none

import (
	"context"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Gate approves every request.
type Gate struct{}

// New returns the none gate.
func New() *Gate { return &Gate{} }

// Name is "none".
func (*Gate) Name() string { return "none" }

// Request returns the ref "none".
func (*Gate) Request(ctx context.Context, _ adapter.ApprovalRequest) (string, error) {
	return "none", ctx.Err()
}

// Status is always approved.
func (*Gate) Status(ctx context.Context, _ string) (adapter.ApprovalDecision, error) {
	return adapter.ApprovalDecision{State: adapter.ApprovalApproved}, ctx.Err()
}
