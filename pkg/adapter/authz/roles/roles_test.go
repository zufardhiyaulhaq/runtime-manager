package roles

import (
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

func TestRolesMatrix(t *testing.T) {
	r := New([]string{"admins"}, []string{"ops"}, []string{"view"})
	cases := []struct {
		group string
		allow map[adapter.Action]bool
	}{
		{"view", map[adapter.Action]bool{adapter.ActionRead: true}},
		{"ops", map[adapter.Action]bool{adapter.ActionRead: true, adapter.ActionWriteInstance: true}},
		{"admins", map[adapter.Action]bool{adapter.ActionRead: true, adapter.ActionWriteInstance: true, adapter.ActionAdmin: true, adapter.ActionFreeform: true}},
		{"nobody", map[adapter.Action]bool{}},
	}
	for _, c := range cases {
		p := adapter.Principal{Subject: "u", Groups: []string{c.group}}
		for _, a := range []adapter.Action{adapter.ActionRead, adapter.ActionWriteInstance, adapter.ActionAdmin, adapter.ActionFreeform} {
			if got := r.Allow(p, a); got != c.allow[a] {
				t.Errorf("%s %s = %v, want %v", c.group, a, got, c.allow[a])
			}
		}
	}
}
