package approval_test

import (
	"context"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

type gate string

func (g gate) Name() string { return string(g) }
func (gate) Request(context.Context, adapter.ApprovalRequest) (string, error) {
	return "", nil
}
func (gate) Status(context.Context, string) (adapter.ApprovalDecision, error) {
	return adapter.ApprovalDecision{}, nil
}

func gates(names ...string) map[string]adapter.ApprovalGate {
	m := map[string]adapter.ApprovalGate{}
	for _, n := range names {
		m[n] = gate(n)
	}
	return m
}

func cluster(labels map[string]string) store.Cluster {
	return store.Cluster{Name: "c1", Labels: labels}
}

// inEnv is the labels of a cluster with this environment.
func inEnv(v string) map[string]string { return map[string]string{"env": v} }

func TestPolicyFirstMatchWins(t *testing.T) {
	p, err := approval.NewPolicy([]config.ApprovalRule{
		{Kinds: []string{"install"}, ClusterSelector: map[string]string{"env": "prod"}, Gate: "a"},
		{Kinds: []string{"install", "update"}, Gate: "b"},
		{Kinds: []string{"offboard"}, Gate: "none"},
		{Kinds: []string{"offboard"}, Gate: "a"},
	}, gates("a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		s    approval.Subject
		want string
	}{
		{"both match", approval.Subject{Kind: "install", Cluster: cluster(inEnv("prod"))}, "a"},
		{"second only", approval.Subject{Kind: "install", Cluster: cluster(inEnv("stg"))}, "b"},
		{"no match", approval.Subject{Kind: "uninstall", Cluster: cluster(inEnv("prod"))}, ""},
		{"none gate is not gated and stops the search", approval.Subject{Kind: "offboard", Cluster: cluster(inEnv("prod"))}, ""},
	} {
		if got := p.GateFor(c.s); got != c.want {
			t.Errorf("%s: GateFor = %q, want %q", c.name, got, c.want)
		}
	}
	// Empty lists match all.
	all, _ := approval.NewPolicy([]config.ApprovalRule{{Gate: "a"}}, gates("a"))
	if got := all.GateFor(approval.Subject{Kind: "adopt", Cluster: cluster(inEnv("x"))}); got != "a" {
		t.Errorf("empty rule = %q, want a", got)
	}
}

func TestPolicyAddonAndCategory(t *testing.T) {
	p, _ := approval.NewPolicy([]config.ApprovalRule{
		{Addons: []string{"cert-manager"}, Gate: "a"},
		{Categories: []string{"security"}, Gate: "b"},
	}, gates("a", "b"))
	if got := p.GateFor(approval.Subject{Kind: "install", Addon: store.Addon{Name: "cert-manager", Category: "networking"}}); got != "a" {
		t.Errorf("by addon = %q", got)
	}
	if got := p.GateFor(approval.Subject{Kind: "install", Addon: store.Addon{Name: "falco", Category: "security"}}); got != "b" {
		t.Errorf("by category = %q", got)
	}
	// A cluster kind has no addon, so an addon rule does not match it.
	if got := p.GateFor(approval.Subject{Kind: "offboard"}); got != "" {
		t.Errorf("cluster kind = %q, want empty", got)
	}
}

func TestPolicySelectorAllLabels(t *testing.T) {
	p, _ := approval.NewPolicy([]config.ApprovalRule{
		{ClusterSelector: map[string]string{"tier": "critical", "zone": "a"}, Gate: "a"},
	}, gates("a"))
	for _, c := range []struct {
		labels map[string]string
		want   string
	}{
		{map[string]string{"tier": "critical", "zone": "a", "extra": "1"}, "a"},
		{map[string]string{"tier": "critical"}, ""},
		{map[string]string{"tier": "critical", "zone": "b"}, ""},
		{nil, ""},
	} {
		if got := p.GateFor(approval.Subject{Kind: "install", Cluster: cluster(c.labels)}); got != c.want {
			t.Errorf("labels %v: %q, want %q", c.labels, got, c.want)
		}
	}
}

func TestPolicyUnknownGateFailsStart(t *testing.T) {
	_, err := approval.NewPolicy([]config.ApprovalRule{{Gate: "missing-gate"}}, gates("a"))
	if err == nil || !strings.Contains(err.Error(), "missing-gate") {
		t.Fatalf("err = %v, want the gate name", err)
	}
	if _, err := approval.NewPolicy([]config.ApprovalRule{{Gate: "none"}}, nil); err != nil {
		t.Errorf("gate none must always be known: %v", err)
	}
}

// A wrong kind would match nothing, so the change would run with no approval.
func TestPolicyUnknownKindFailsStart(t *testing.T) {
	for _, kind := range []string{"upgrade", "Install", "install ", ""} {
		_, err := approval.NewPolicy([]config.ApprovalRule{{Gate: "a"}, {Kinds: []string{"install", kind}, Gate: "a"}}, gates("a"))
		want := `approval: rule 1: unknown kind "` + kind + `"; use one of install, update, uninstall, adopt, offboard, update-endpoint, namespace-delete`
		if err == nil || err.Error() != want {
			t.Errorf("err = %v\nwant %s", err, want)
		}
	}
	// A rule that exempts a change is checked too.
	if _, err := approval.NewPolicy([]config.ApprovalRule{{Kinds: []string{"delete"}, Gate: "none"}}, nil); err == nil {
		t.Error("gate none with an unknown kind starts")
	}
	if _, err := approval.NewPolicy([]config.ApprovalRule{{Kinds: approval.Kinds, Gate: "a"}}, gates("a")); err != nil {
		t.Errorf("all known kinds: %v", err)
	}
}

// Code that asks for a gate with a kind that no rule can name must not get
// "not gated".
func TestPolicyGateForUnlistedKindPanics(t *testing.T) {
	p, _ := approval.NewPolicy([]config.ApprovalRule{{Kinds: []string{"install"}, Gate: "a"}}, gates("a"))
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	p.GateFor(approval.Subject{Kind: "new-kind"})
}
