// Package roles maps groups to the admin, operator and viewer roles.
package roles

import "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"

// Authorizer allows actions by role: viewer reads, operator also writes
// instances, admin does everything.
type Authorizer struct {
	admin, operator, viewer map[string]bool
}

// New builds an Authorizer from the groups of each role.
func New(admin, operator, viewer []string) *Authorizer {
	set := func(gs []string) map[string]bool {
		m := map[string]bool{}
		for _, g := range gs {
			m[g] = true
		}
		return m
	}
	return &Authorizer{admin: set(admin), operator: set(operator), viewer: set(viewer)}
}

func (a *Authorizer) Allow(p adapter.Principal, act adapter.Action) bool {
	level := 0
	for _, g := range p.Groups {
		switch {
		case a.admin[g]:
			level = max(level, 3)
		case a.operator[g]:
			level = max(level, 2)
		case a.viewer[g]:
			level = max(level, 1)
		}
	}
	switch act {
	case adapter.ActionRead:
		return level >= 1
	case adapter.ActionWriteInstance:
		return level >= 2
	case adapter.ActionAdmin, adapter.ActionFreeform:
		return level >= 3
	}
	return false
}
