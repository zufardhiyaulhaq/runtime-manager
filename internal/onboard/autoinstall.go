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

// autoInstallLimit is how long after READY an install is tried again after an error
// that says nothing about the addon. After that it counts as failed.
const autoInstallLimit = time.Hour

// Texts of installs without a result. The error itself goes to the log: it is one of
// the database, and not for the user.
const (
	triedAgain = "this install is not done yet: runtime-manager tries it again in some minutes, or send the same onboard call again"
	gaveUp     = "runtime-manager could not do this install and does not try it any more: its log has the reason. Install the addon by hand"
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
// not tried again.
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

// autoInstall tries the automatic installs of cl that are not done, and stores which
// ones failed. It does nothing when cl does not wait for them. It never fails: a
// problem goes into the result of its addon. An addon with an error that says nothing
// about it, such as one of the database, is not stored, and cl waits for the next run,
// up to autoInstallLimit. It returns the row of the cluster after it.
//
// The caller holds the cluster lock, so 2 runs do not work at the same time. A run that
// lost the lock adds nothing to a cluster that does not wait any more, or that got the
// name later: each write checks AutoInstallSince of cl.
func (s *Service) autoInstall(ctx context.Context, p adapter.Principal, cl store.Cluster) (store.Cluster, []AutoInstall) {
	if s.Instances == nil || cl.State != store.ClusterReady || cl.AutoInstallSince == nil {
		return cl, []AutoInstall{}
	}
	run := &installRun{Service: s, p: p, cl: cl, since: *cl.AutoInstallSince, out: []AutoInstall{}}
	ictx, cancel := context.WithTimeout(ctx, DetachTimeout)
	defer cancel()
	err := run.try(ictx)
	if err == nil {
		err = run.store(ctx)
	}
	switch {
	case errors.Is(err, errInstallsEnded):
		s.log().Info("automatic installs ended", "cluster", cl.Name, "reason", err)
	case err != nil || run.again != nil:
		s.log().Warn("automatic installs not finished, trying again later", "cluster", cl.Name, "err", errors.Join(err, run.again))
	}
	return run.cl, run.out
}

// installRun is one run of the automatic installs of a cluster.
type installRun struct {
	*Service
	p     adapter.Principal
	cl    store.Cluster
	since time.Time // AutoInstallSince of cl
	late  bool      // since is more than autoInstallLimit ago
	// out are the results for the caller, and failed the ones that are final.
	out    []AutoInstall
	failed []store.AutoInstallError
	// waiting are the addons that the next run tries again, and again is the first
	// error of them.
	waiting []string
	again   error
}

// fail notes an install that is not tried again.
func (r *installRun) fail(addon, text string) {
	if t := []rune(text); len(t) > maxAutoInstallError {
		text = string(t[:maxAutoInstallError]) + "..."
	}
	r.out = append(r.out, AutoInstall{Addon: addon, Error: text})
	r.failed = append(r.failed, store.AutoInstallError{Addon: addon, Error: text})
}

// retry notes an install with an error that says nothing about the addon.
func (r *installRun) retry(addon, doing string, err error) {
	if r.late {
		r.log().Error("automatic install given up", "cluster", r.cl.Name, "addon", addon, "err", err)
		r.fail(addon, gaveUp)
		return
	}
	r.out = append(r.out, AutoInstall{Addon: addon, Error: triedAgain})
	r.waiting = append(r.waiting, addon)
	if r.again == nil {
		r.again = fmt.Errorf("%s: %w", doing, err)
	}
}

// store writes what the run found. Each install that failed is in the row of the
// cluster, the audit log and the log.
func (r *installRun) store(ctx context.Context) error {
	done := r.again == nil
	if !done && len(r.failed) == 0 {
		return nil
	}
	// The reconciler can hold the row: it works on the first of these installs.
	ctx, cancel := context.WithTimeout(ctx, clusterlogin.RowTimeout)
	defer cancel()
	var cl store.Cluster
	var added []store.AutoInstallError
	err := r.Store.InTx(ctx, func(tx *store.Tx) (err error) {
		cl, added, err = tx.StoreAutoInstalls(r.cl.Name, r.since, r.failed, done)
		if errors.Is(err, store.ErrNotFound) {
			return errInstallsEnded
		}
		if err != nil {
			return err
		}
		for _, f := range added {
			if err := tx.Audit(store.AuditEntry{Actor: r.p.Subject, Action: "auto-install-failed", ObjectKind: "cluster", ObjectKey: cl.Name, After: f}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	r.cl = cl
	for _, f := range added {
		r.log().Warn("automatic install failed", "cluster", cl.Name, "addon", f.Addon, "err", f.Error)
	}
	return nil
}

// try installs what is missing. After an error the run stores nothing: it is
// errInstallsEnded, or nobody knows what is missing.
func (r *installRun) try(ctx context.Context) error {
	unknown := func(doing string, err error) error {
		r.out = append(r.out, AutoInstall{Error: triedAgain})
		return fmt.Errorf("%s: %w", doing, err)
	}
	failed, late, err := r.Store.AutoInstallsSoFar(ctx, r.cl.Name, r.since, autoInstallLimit)
	if err != nil {
		return unknown("read the cluster", err)
	}
	r.late = late
	addons, err := r.Store.AllAddons(ctx)
	if err != nil {
		return unknown("list addons", err)
	}
	existing, err := r.Store.ClusterInstances(ctx, r.cl.Name)
	if err != nil {
		return unknown("list instances", err)
	}
	var match []store.Addon
	for _, a := range addons {
		if a.InstallSelector == "" || a.Name == instances.NamespacesInstance || slices.Contains(failed, a.Name) || installed(existing, a.Name) {
			continue
		}
		ok, err := values.Matches(a.InstallSelector, r.cl.Labels)
		if err != nil {
			r.fail(a.Name, err.Error())
			continue
		}
		if !ok {
			continue
		}
		if _, err := r.Store.GetDefaultVersion(ctx, a.Name); errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			r.retry(a.Name, "read the default version of "+a.Name, err)
			continue
		}
		match = append(match, a)
	}
	order, cyclic := installOrder(match)
	for _, name := range cyclic {
		r.fail(name, "depends_on has a cycle among the addons to install")
	}
	needs := map[string][]string{}
	for _, a := range match {
		needs[a.Name] = a.DependsOn
	}
	for _, name := range order {
		// The install rules refuse an addon whose dependency has no instance. That is
		// not the last word while the dependency waits too.
		if i := slices.IndexFunc(needs[name], func(d string) bool { return slices.Contains(r.waiting, d) }); i >= 0 {
			r.retry(name, "install "+name, fmt.Errorf("it waits for %s", needs[name][i]))
			continue
		}
		if err := r.install(ctx, name); err != nil {
			return err
		}
	}
	return nil
}

// install installs one addon and notes the result. The error is errInstallsEnded.
func (r *installRun) install(ctx context.Context, name string) error {
	check := func(tx *store.Tx) error {
		ok, err := tx.WaitsForAutoInstalls(r.cl.Name, r.since)
		if err == nil && !ok {
			err = errInstallsEnded
		}
		return err
	}
	_, op, _, err := r.Instances.Put(ctx, r.p, r.cl.Name, name, instances.PutRequest{Addon: name}, nil, instances.PutOptions{NoGate: true, Check: check})
	if err != nil {
		// Somebody else can have made an instance since the list in try.
		if now, lerr := r.Store.ClusterInstances(ctx, r.cl.Name); lerr == nil {
			i := slices.IndexFunc(now, func(i store.Instance) bool { return i.Instance == name })
			if i >= 0 && now[i].Addon != name && !errors.Is(err, errInstallsEnded) {
				r.fail(name, fmt.Sprintf("the cluster has an instance with the name %s already, of addon %s: install this addon under another name", name, now[i].Addon))
				return nil
			}
			if installed(now, name) {
				return nil
			}
		}
	}
	var refused *instances.Error
	switch {
	case errors.Is(err, errInstallsEnded):
		r.out = append(r.out, AutoInstall{Addon: name, Error: endedText})
		return err
	case errors.As(err, &refused):
		r.fail(name, refused.Msg)
	case store.IsDataError(err):
		r.log().Error("the database refuses the data of an automatic install", "cluster", r.cl.Name, "addon", name, "err", err)
		r.fail(name, badData)
	case err != nil:
		r.retry(name, "install "+name, err)
	case op == nil:
		r.fail(name, "no operation was created")
	default:
		r.out = append(r.out, AutoInstall{Addon: name, OperationID: op.ID})
	}
	return nil
}

// installed reports whether the cluster has an instance of the addon, or one with its
// name. A disabled one counts too: it can be from before an offboard with mode=orphan,
// which leaves the objects of the addon on the cluster.
func installed(list []store.Instance, addon string) bool {
	return slices.ContainsFunc(list, func(i store.Instance) bool { return i.Instance == addon || i.Addon == addon })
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
