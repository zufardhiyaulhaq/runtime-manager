package onboard

import (
	"context"
	"errors"
	"sort"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/values"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// AutoInstall is the result of one install_selector install.
type AutoInstall struct {
	Addon       string `json:"addon"`
	OperationID string `json:"operation_id,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Result is the outcome of Onboard: the cluster and the installs that its
// labels caused. AutoInstalls is never nil.
type Result struct {
	store.Cluster
	AutoInstalls []AutoInstall `json:"auto_installs"`
}

// Onboard runs the steps. created is true when this call made the cluster
// READY. Only that call installs the addons whose install_selector matches
// the cluster labels (spec §9 step 5). The installs run after the commit
// that set READY: Put takes a share lock on the cluster row, which a still
// open transaction of this call would hold for update.
func (s *Service) Onboard(ctx context.Context, p adapter.Principal, req Request) (Result, bool, error) {
	c, created, err := s.onboard(ctx, p, req)
	res := Result{Cluster: c, AutoInstalls: []AutoInstall{}}
	if err != nil || !created || s.Instances == nil {
		return res, created, err
	}
	// The cluster is READY: the installs run on even if the caller went
	// away, so the result is not cut short halfway.
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DetachTimeout)
	defer cancel()
	res.AutoInstalls = s.autoInstall(ictx, p, c)
	return res, created, nil
}

// autoInstall never fails: a problem goes into the result of its addon.
func (s *Service) autoInstall(ctx context.Context, p adapter.Principal, cl store.Cluster) []AutoInstall {
	out := []AutoInstall{}
	addons, err := s.Store.AllAddons(ctx)
	if err != nil {
		return append(out, AutoInstall{Error: "list addons: " + err.Error()})
	}
	existing, err := s.Store.ClusterInstances(ctx, cl.Name)
	if err != nil {
		return append(out, AutoInstall{Error: "list instances: " + err.Error()})
	}
	have := map[string]bool{}
	for _, i := range existing {
		have[i.Instance] = true
	}
	var match []store.Addon
	for _, a := range addons {
		if a.InstallSelector == "" || a.Name == instances.NamespacesInstance || have[a.Name] {
			continue
		}
		ok, err := values.Matches(a.InstallSelector, cl.Labels)
		if err != nil {
			out = append(out, AutoInstall{Addon: a.Name, Error: err.Error()})
			continue
		}
		if !ok {
			continue
		}
		if _, err := s.Store.GetDefaultVersion(ctx, a.Name); errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			out = append(out, AutoInstall{Addon: a.Name, Error: err.Error()})
			continue
		}
		match = append(match, a)
	}
	order, cyclic := installOrder(match)
	for _, name := range cyclic {
		out = append(out, AutoInstall{Addon: name, Error: "depends_on has a cycle among the addons to install"})
	}
	for _, name := range order {
		_, op, _, err := s.Instances.Put(ctx, p, cl.Name, name, instances.PutRequest{Addon: name}, nil, instances.PutOptions{NoGate: true})
		switch {
		case err != nil:
			out = append(out, AutoInstall{Addon: name, Error: err.Error()})
		case op == nil:
			out = append(out, AutoInstall{Addon: name, Error: "no operation was created"})
		default:
			out = append(out, AutoInstall{Addon: name, OperationID: op.ID})
		}
	}
	return out
}

// installOrder sorts addons so that each one follows the addons it depends
// on, ties by name. Dependencies outside the list are ignored here: Put
// refuses an addon whose dependency has no instance. Addons on a dependency
// cycle are returned apart, by name, and left out of the order. Addons that
// only depend on a cycle stay in the order and fail in Put.
func installOrder(addons []store.Addon) (order, cyclic []string) {
	deps := map[string][]string{}
	for _, a := range addons {
		deps[a.Name] = nil
	}
	for _, a := range addons {
		for _, d := range a.DependsOn {
			if _, in := deps[d]; in {
				deps[a.Name] = append(deps[a.Name], d)
			}
		}
	}
	// reaches reports whether from can get to target through deps.
	reaches := func(from, target string) bool {
		seen := map[string]bool{}
		stack := append([]string(nil), deps[from]...)
		for len(stack) > 0 {
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if n == target {
				return true
			}
			if !seen[n] {
				seen[n] = true
				stack = append(stack, deps[n]...)
			}
		}
		return false
	}
	names := make([]string, 0, len(deps))
	for n := range deps {
		names = append(names, n)
	}
	sort.Strings(names)
	inCycle := map[string]bool{}
	for _, n := range names {
		if reaches(n, n) {
			inCycle[n] = true
			cyclic = append(cyclic, n)
		}
	}
	done := map[string]bool{}
	for len(order)+len(cyclic) < len(names) {
		progress := false
		for _, n := range names {
			if done[n] || inCycle[n] {
				continue
			}
			ready := true
			for _, d := range deps[n] {
				if !done[d] && !inCycle[d] {
					ready = false
				}
			}
			if ready {
				done[n] = true
				order = append(order, n)
				progress = true
				break // restart so ties stay in name order
			}
		}
		if !progress {
			break
		}
	}
	return order, cyclic
}
