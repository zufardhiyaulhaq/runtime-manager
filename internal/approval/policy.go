// Package approval decides which changes need approval and from which gate.
package approval

import (
	"fmt"
	"slices"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// NoGate is the gate name that means "not gated". It always exists.
const NoGate = "none"

// Subject is the change a rule is matched against. Addon is the zero value for
// cluster kinds.
type Subject struct {
	Kind    string
	Cluster store.Cluster
	Addon   store.Addon
}

// Policy holds the rules in order.
type Policy struct{ rules []config.ApprovalRule }

// NewPolicy checks that every rule names a known gate.
func NewPolicy(rules []config.ApprovalRule, gates map[string]adapter.ApprovalGate) (*Policy, error) {
	for i, r := range rules {
		if r.Gate == NoGate {
			continue
		}
		if _, ok := gates[r.Gate]; !ok {
			return nil, fmt.Errorf("approval: rule %d names gate %q, which is not defined", i, r.Gate)
		}
	}
	return &Policy{rules: slices.Clone(rules)}, nil
}

// GateFor returns the gate of the first matching rule. "" means not gated:
// no rule matched, or the matching rule names gate "none".
func (p *Policy) GateFor(s Subject) string {
	for _, r := range p.rules {
		if !matches(r, s) {
			continue
		}
		if r.Gate == NoGate {
			return ""
		}
		return r.Gate
	}
	return ""
}

func matches(r config.ApprovalRule, s Subject) bool {
	if len(r.Kinds) > 0 && !slices.Contains(r.Kinds, s.Kind) {
		return false
	}
	if len(r.Env) > 0 && !slices.Contains(r.Env, s.Cluster.Env) {
		return false
	}
	for k, v := range r.ClusterSelector {
		if got, ok := s.Cluster.Labels[k]; !ok || got != v {
			return false
		}
	}
	if len(r.Addons) > 0 && !slices.Contains(r.Addons, s.Addon.Name) {
		return false
	}
	if len(r.Categories) > 0 && !slices.Contains(r.Categories, s.Addon.Category) {
		return false
	}
	return true
}
