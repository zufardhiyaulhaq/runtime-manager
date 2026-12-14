package onboard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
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

// AutoInstallActor does the installs that no onboard call finished.
const AutoInstallActor = "system:auto-install"

// autoInstallGrace is how long after READY the leader leaves the installs to the
// onboard call.
const autoInstallGrace = DetachTimeout + time.Minute

// Texts of installs without a result. The error itself goes to the log: it is one of
// the database, and not for the user.
const (
	triedAgain = "this install is not done yet: runtime-manager tries it again in some minutes, or send the same onboard call again"
	badData    = "the database refuses the data of this install: the log of runtime-manager has the reason"
	endedText  = "not installed: the cluster was removed, or another call finished its automatic installs"
)

// maxAutoInstallError is the most characters of an error that the cluster row keeps.
const maxAutoInstallError = 1000

// errInstallsEnded: nothing waits for the installs of this run any more.
var errInstallsEnded = errors.New("the cluster was removed, or another run finished its automatic installs")

// Onboard runs the steps. created is true when this call made the cluster READY. That
// call installs the addons whose install_selector matches the cluster labels (spec §9
// step 5). When it could not finish them, the next call for the READY cluster does, or
// the leader (see FinishAutoInstalls).
func (s *Service) Onboard(ctx context.Context, p adapter.Principal, req Request) (Result, bool, error) {
	res := Result{AutoInstalls: []AutoInstall{}}
	c, created, err := s.onboard(ctx, p, req, func(c store.Cluster) store.Cluster {
		// The cluster is READY: the installs run on even if the caller went away, so
		// the result is not cut short halfway.
		c, res.AutoInstalls = s.autoInstall(context.WithoutCancel(ctx), p, c)
		return c
	})
	res.Cluster = c
	return res, created, err
}

// FinishAutoInstalls tries the automatic installs of every cluster whose onboard call
// ended before it did. The leader calls it again and again. An install that failed is
// not tried again: the cluster does not wait any more.
func (s *Service) FinishAutoInstalls(ctx context.Context) error {
	names, err := s.Store.ClustersWaitingForAutoInstalls(ctx, autoInstallGrace)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := s.finishAutoInstalls(ctx, name); err != nil && ctx.Err() == nil {
			s.log().Warn("automatic installs not finished, trying again later", "cluster", name, "err", err)
		}
	}
	return ctx.Err()
}

func (s *Service) finishAutoInstalls(ctx context.Context, name string) error {
	unlock, err := s.Store.LockCluster(ctx, name)
	if errors.Is(err, store.ErrBusy) {
		return nil // the next pass looks again
	}
	if err != nil {
		return err
	}
	defer unlock()
	cl, err := s.Store.GetCluster(ctx, name)
	if err != nil {
		return err
	}
	s.autoInstall(ctx, adapter.Principal{Subject: AutoInstallActor}, cl)
	return nil
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// autoInstall tries the automatic installs of cl and stores which ones failed. It
// does nothing when cl does not wait for them. It never fails: a problem goes into the
// result of its addon. After an error that says nothing about the addon, such as one of
// the database, it stores nothing, and cl waits for the next run. It returns the row
// of the cluster after it.
//
// The caller holds the cluster lock, so 2 runs do not work at the same time. A run that
// lost the lock adds nothing to a cluster that does not wait any more, or that got the
// name later: each write checks AutoInstallSince of cl.
func (s *Service) autoInstall(ctx context.Context, p adapter.Principal, cl store.Cluster) (store.Cluster, []AutoInstall) {
	out := []AutoInstall{}
	if s.Instances == nil || cl.State != store.ClusterReady || cl.AutoInstallSince == nil {
		return cl, out
	}
	ictx, cancel := context.WithTimeout(ctx, DetachTimeout)
	defer cancel()
	out, err := s.tryInstalls(ictx, p, cl)
	if err == nil {
		var done store.Cluster
		if done, err = s.storeInstalls(ctx, p, cl, out); err == nil {
			return done, out
		}
	}
	if errors.Is(err, errInstallsEnded) {
		s.log().Info("automatic installs ended", "cluster", cl.Name, "reason", err)
	} else {
		s.log().Warn("automatic installs not finished, trying again later", "cluster", cl.Name, "err", err)
	}
	return cl, out
}

// storeInstalls ends the wait of cl for its automatic installs. Each one that failed
// is in the row of the cluster, the audit log and the log.
func (s *Service) storeInstalls(ctx context.Context, p adapter.Principal, cl store.Cluster, tried []AutoInstall) (store.Cluster, error) {
	var failed []store.AutoInstallError
	for _, a := range tried {
		if a.Error != "" {
			failed = append(failed, store.AutoInstallError{Addon: a.Addon, Error: a.Error})
		}
	}
	// The reconciler can hold the row: it works on the first of these installs.
	ctx, cancel := context.WithTimeout(ctx, clusterlogin.RowTimeout)
	defer cancel()
	var out store.Cluster
	err := s.Store.InTx(ctx, func(tx *store.Tx) (err error) {
		out, err = tx.FinishAutoInstalls(cl.Name, *cl.AutoInstallSince, failed)
		if errors.Is(err, store.ErrNotFound) {
			return errInstallsEnded
		}
		if err != nil {
			return err
		}
		for _, f := range failed {
			if err := tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "auto-install-failed", ObjectKind: "cluster", ObjectKey: cl.Name, After: f}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return cl, err
	}
	for _, f := range failed {
		s.log().Warn("automatic install failed", "cluster", cl.Name, "addon", f.Addon, "err", f.Error)
	}
	return out, nil
}

// tryInstalls installs what is missing. An error means that the result is not the last
// word: errInstallsEnded, or the first error that says nothing about an addon.
func (s *Service) tryInstalls(ctx context.Context, p adapter.Principal, cl store.Cluster) ([]AutoInstall, error) {
	out := []AutoInstall{}
	var again error
	// retry notes an error that is not about the addon.
	retry := func(addon, doing string, err error) {
		out = append(out, AutoInstall{Addon: addon, Error: triedAgain})
		if again == nil {
			again = fmt.Errorf("%s: %w", doing, err)
		}
	}
	addons, err := s.Store.AllAddons(ctx)
	if err != nil {
		retry("", "list addons", err)
		return out, again
	}
	existing, err := s.Store.ClusterInstances(ctx, cl.Name)
	if err != nil {
		retry("", "list instances", err)
		return out, again
	}
	var match []store.Addon
	for _, a := range addons {
		if a.InstallSelector == "" || a.Name == instances.NamespacesInstance || installed(existing, a.Name) {
			continue
		}
		ok, err := values.Matches(a.InstallSelector, cl.Labels)
		if err != nil {
			out = append(out, AutoInstall{Addon: a.Name, Error: cut(err.Error())})
			continue
		}
		if !ok {
			continue
		}
		if _, err := s.Store.GetDefaultVersion(ctx, a.Name); errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			retry(a.Name, "read the default version of "+a.Name, err)
			continue
		}
		match = append(match, a)
	}
	order, cyclic := installOrder(match)
	for _, name := range cyclic {
		out = append(out, AutoInstall{Addon: name, Error: "depends_on has a cycle among the addons to install"})
	}
	check := func(tx *store.Tx) error {
		ok, err := tx.WaitsForAutoInstalls(cl.Name, *cl.AutoInstallSince)
		if err == nil && !ok {
			err = errInstallsEnded
		}
		return err
	}
	for _, name := range order {
		_, op, _, err := s.Instances.Put(ctx, p, cl.Name, name, instances.PutRequest{Addon: name}, nil, instances.PutOptions{NoGate: true, Check: check})
		if err != nil {
			// Somebody else can have installed it since the list above.
			if now, lerr := s.Store.ClusterInstances(ctx, cl.Name); lerr == nil && installed(now, name) {
				continue
			}
		}
		var refused *instances.Error
		switch {
		case errors.Is(err, errInstallsEnded):
			return append(out, AutoInstall{Addon: name, Error: endedText}), err
		case errors.As(err, &refused):
			out = append(out, AutoInstall{Addon: name, Error: cut(refused.Msg)})
		case store.IsDataError(err):
			s.log().Error("the database refuses the data of an automatic install", "cluster", cl.Name, "addon", name, "err", err)
			out = append(out, AutoInstall{Addon: name, Error: badData})
		case err != nil:
			retry(name, "install "+name, err)
		case op == nil:
			out = append(out, AutoInstall{Addon: name, Error: "no operation was created"})
		default:
			out = append(out, AutoInstall{Addon: name, OperationID: op.ID})
		}
	}
	return out, again
}

// installed reports whether the cluster has the addon, or an instance with its name.
// The second one can be there from before an offboard: it stays disabled.
func installed(list []store.Instance, addon string) bool {
	return slices.ContainsFunc(list, func(i store.Instance) bool {
		return i.Instance == addon || i.Addon == addon && i.Desired
	})
}

// cut shortens a text that the cluster row keeps.
func cut(s string) string {
	if r := []rune(s); len(r) > maxAutoInstallError {
		return string(r[:maxAutoInstallError]) + "..."
	}
	return s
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
