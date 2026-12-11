package server

import (
	"context"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/http"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/none"
)

type fakeGate string

func (g fakeGate) Name() string { return string(g) }
func (fakeGate) Request(context.Context, adapter.ApprovalRequest) (string, error) {
	return "fake", nil
}
func (fakeGate) Status(context.Context, string) (adapter.ApprovalDecision, error) {
	return adapter.ApprovalDecision{}, nil
}

func TestWithApprovalGateReplacesBuiltin(t *testing.T) {
	cfg := config.Approval{Gates: []config.ApprovalGate{{Name: "board", Type: "http", URL: "http://x", Secret: []byte("s")}}}

	var o options
	WithApprovalGate(fakeGate("board"))(&o)
	WithApprovalGate(fakeGate("none"))(&o)
	WithApprovalGate(fakeGate("extra"))(&o)
	got, err := buildGates(cfg, o.gates)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"board", "none", "extra"} {
		if _, ok := got[n].(fakeGate); !ok {
			t.Errorf("gate %q = %T, want the added gate", n, got[n])
		}
	}

	plain, err := buildGates(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain["board"].(*http.Gate); !ok {
		t.Errorf("configured gate = %T, want *http.Gate", plain["board"])
	}
	if _, ok := plain["none"].(*none.Gate); !ok {
		t.Errorf("none = %T", plain["none"])
	}

	var dup options
	WithApprovalGate(fakeGate("x"))(&dup)
	WithApprovalGate(fakeGate("x"))(&dup)
	if _, err := buildGates(cfg, dup.gates); err == nil {
		t.Error("two added gates with one name gave no error")
	}
}
