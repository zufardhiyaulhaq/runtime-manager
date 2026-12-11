package none_test

import (
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/approvaltest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/none"
)

func TestNoneGate(t *testing.T) {
	approvaltest.Run(t, func(t *testing.T) (adapter.ApprovalGate, approvaltest.Controller) {
		return none.New(), nil
	})
}
