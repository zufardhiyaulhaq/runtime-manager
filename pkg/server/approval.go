package server

import (
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/http"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/none"
)

// buildGates makes the gates by name: the built-in none gate and the gates in
// the config, then the gates from WithApprovalGate, which replace by name.
func buildGates(cfg config.Approval, added []adapter.ApprovalGate) (map[string]adapter.ApprovalGate, error) {
	builtin := []adapter.ApprovalGate{none.New()}
	for _, g := range cfg.Gates {
		builtin = append(builtin, http.New(http.Options{Name: g.Name, URL: g.URL, Secret: g.Secret, Token: g.Token}))
	}
	return byName("approval gate", builtin, added, adapter.ApprovalGate.Name)
}
