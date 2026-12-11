package none_test

import (
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/none"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

func TestNoneGate(t *testing.T) {
	conformance.ApprovalGate(t, func(t *testing.T) (adapter.ApprovalGate, conformance.GateController) {
		return none.New(), nil
	})
}
