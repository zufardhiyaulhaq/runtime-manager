// Package approval decides which changes need approval and from which gate.
package approval

import (
	"fmt"
	"slices"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// NoGate is the gate name that means "not gated". It always exists.
const NoGate = "none"

// The kinds of change that a rule can match. Each one is also the kind of the
// Operation that waits.
const (
	KindInstall         = "install"
	KindUpdate          = "update"
	KindUninstall       = "uninstall"
	KindAdopt           = "adopt"
	KindOffboard        = "offboard"
	KindUpdateEndpoint  = "update-endpoint"
	KindNamespaceDelete = "namespace-delete"
)

// Kinds lists every kind. A rule with another one does not load, and GateFor
// takes no other one.
var Kinds = []string{KindInstall, KindUpdate, KindUninstall, KindAdopt, KindOffboard, KindUpdateEndpoint, KindNamespaceDelete}

// Subject is the change a rule is matched against. Kind is one of Kinds. Addon
// is the zero value for cluster kinds.
type Subject struct {
	Kind    string
	Cluster store.Cluster
	Addon   store.Addon
}

// Policy holds the rules in order.
type Policy struct{ rules []config.ApprovalRule }

// NewPolicy checks that every rule names a known gate and only known kinds: a
// rule with a wrong kind never matches, so the change would run with no
// approval.
func NewPolicy(rules []config.ApprovalRule, gates map[string]adapter.ApprovalGate) (*Policy, error) {
	for i, r := range rules {
		for _, k := range r.Kinds {
			if !slices.Contains(Kinds, k) {
				return nil, fmt.Errorf("approval: rule %d: unknown kind %q; use one of %s", i, k, strings.Join(Kinds, ", "))
			}
		}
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
// no rule matched, or the matching rule names gate "none". A kind that is not in
// Kinds is a mistake in the code, and "" would let the change run: it panics.
func (p *Policy) GateFor(s Subject) string {
	if !slices.Contains(Kinds, s.Kind) {
		panic(fmt.Sprintf("approval: kind %q is not in Kinds", s.Kind))
	}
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
