package reconcile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterops"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// offboard moves an OFFBOARDING cluster one step toward OFFBOARDED. op is its
// running offboard Operation. Without one the pass does not call it: the last
// offboard failed, and DELETE /v1/clusters/{c} starts a new one.
//
// Each step reads ArgoCD again, so a pass that stops anywhere continues from
// the first step that is not done:
//  1. delete the instance Applications (orphan: all at once, without cascade;
//     uninstall: dependents first, each with its addon's uninstall_policy,
//     and an IMPORTED one without cascade);
//     in uninstall mode an Application that ArgoCD is still deleting gets no
//     second delete, and in orphan mode it gets one without cascade: that ends a
//     cascade delete that hangs, because the cluster is gone for example. After
//     ArgoCD accepted one, op sends no other. After "not found" or another error,
//     the next pass sends it again when the Application is still there;
//  2. delete <cluster>-namespaces without cascade, in the same way;
//  3. delete the AppProject, then the cluster records that runtime-manager made,
//     by server; one of someone else with our name stays, and the last message
//     names it, and also each server where ArgoCD showed no record of ours;
//  4. remove what the auth strategy made on the cluster, if a kubeconfig exists;
//  5. in one transaction: instances DISABLED, cluster OFFBOARDED, its orphan
//     rows removed, Operation SUCCEEDED, audit row.
//
// An adopted cluster is released. Its ArgoCD record and login belong to
// someone else, so the records are not even read and step 4 is left out.
//
// For both origins, an Application without runtime-manager's label is never
// deleted. In our own AppProject it holds up the offboard, and the message
// names it. With the name of an instance it also holds back, in uninstall mode,
// the addons that the instance's addon depends on. An AppProject without the
// label is someone else's: it stays, with every Application in it that has no
// label.
//
// Timeouts follow progress: the Operation fails and the cluster stays
// OFFBOARDING. The time starts again with each Application that ArgoCD begins to
// delete, because an offboard with more cascade deletes than the breaker allows in
// one minute waits between them (see takeSlot). A failure of ArgoCD on the project,
// the list or a record is a clusterError: its time counts only when ArgoCD works
// for another cluster (see pass). A delete of a record that fails while the list of
// records works always counts (see clusterlogin.DeleteRecord).
func (m *Manager) offboard(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, op *store.Operation) error {
	if err := m.clearProjectError(ctx, cl); err != nil {
		return err
	}
	// Nothing looks for such a record any more: step 3 reports it.
	if err := m.clearError(ctx, cl, store.RecordErrorPrefix); err != nil {
		return err
	}
	uninstall := clusterops.OffboardMode(op.Params) == clusterops.ModeUninstall
	project := onboard.ProjectName(cl.Name)
	adopted := cl.Origin == store.OriginAdopted
	p, found, err := c.FindProject(ctx, project)
	if err != nil {
		return m.offboardStopped(ctx, op, "reading the AppProject", err)
	}
	foreign := found && !onboard.ManagedByUs(p.Metadata) // someone else's

	// Step 1.
	apps, err := c.ListApplications(ctx, project)
	if err != nil {
		return m.offboardStopped(ctx, op, "listing the Applications", err)
	}
	live := map[string]bool{}
	// deleting holds the Applications that ArgoCD is still deleting.
	deleting := map[string]bool{}
	var unlabelled []string // in a project of ours
	for _, a := range apps {
		if a.Spec.Project != project { // in case a proxy dropped the filter
			continue
		}
		switch {
		case onboard.ManagedByUs(a.Metadata):
			live[a.Metadata.Name] = true
			if beingDeleted(a) {
				deleting[a.Metadata.Name] = true
			}
		case !foreign:
			unlabelled = append(unlabelled, a.Metadata.Name)
		}
	}
	list, err := m.d.Store.ClusterInstances(ctx, cl.Name)
	if err != nil {
		return err
	}
	// present have an Application of ours. unlabelledInst have one without our
	// label: never deleted, but what they depend on stays as long as they do.
	var present, unlabelledInst []store.Instance
	owned := map[string]bool{}
	for _, i := range list {
		name := cl.Name + "-" + i.Instance
		owned[name] = true
		switch {
		case live[name]:
			present = append(present, i)
		case slices.Contains(unlabelled, name):
			unlabelledInst = append(unlabelledInst, i)
		}
	}
	nsApp := cl.Name + "-namespaces"
	// The Applications that are not ours to delete (spec §13). ArgoCD refuses
	// to delete a project that they still use.
	stray := slices.Clone(unlabelled)
	for name := range live {
		if !owned[name] && name != nsApp {
			stray = append(stray, name)
		}
	}
	sort.Strings(stray)
	strayMsg := fmt.Sprintf("waiting: Applications in %s that no instance owns: %s; delete them or move them to another project", project, strings.Join(stray, ", "))
	if len(unlabelledInst) > 0 || slices.Contains(unlabelled, nsApp) {
		// One with a name of ours may be ours, with its label removed.
		strayMsg += ", or add the label " + ourLabel + " to those that runtime-manager made"
	}
	if len(present) > 0 {
		sent, err := m.deleteApps(ctx, c, inst, cl, op, present, unlabelledInst, deleting, uninstall)
		if err != nil && workerWide(err) {
			return err
		}
		msg := fmt.Sprintf("deleting %d Applications", len(present))
		var wait []string
		for _, i := range present {
			if deleting[cl.Name+"-"+i.Instance] {
				wait = append(wait, cl.Name+"-"+i.Instance)
			}
		}
		switch {
		case sent.tripped:
			msg = breakerMessage(inst.Name)
		case sent.paced:
			msg = fmt.Sprintf("deleting %d Applications, at most %d each minute", len(present), m.d.Config.MaxCascadeDeletesPerMinute)
		case sent.all == 0 && len(wait) > 0:
			msg = waitForDelete(wait, uninstall)
		case sent.all == 0 && err == nil && len(unlabelledInst) > 0:
			msg = strayMsg
		case sent.all == 0 && err == nil:
			// uninstall mode, and each one waits for another: a cycle.
			msg = fmt.Sprintf("waiting: %d Applications each wait for a dependent to go; check depends_on for a cycle, or %s with mode=orphan", len(present), clusterops.Removal(cl))
		}
		cause := ""
		if err != nil {
			cause = err.Error()
		}
		if perr := m.count(ctx, op, msg, cause, sent.first); perr != nil {
			return perr
		}
		return err
	}
	if len(stray) > 0 {
		return m.progress(ctx, op, strayMsg, "")
	}

	// Step 2. The namespace objects carry Delete=false, so they stay either way.
	if deleting[nsApp] && (uninstall || m.deleteSent(cl.Name, op.ID, nsApp)) {
		return m.progress(ctx, op, waitForDelete([]string{nsApp}, uninstall), "")
	}
	if live[nsApp] {
		err := m.deleteApp(ctx, c, inst.Name, source{cl.Name, true}, nsApp, inst.Namespace, project, false)
		if err != nil && !errors.Is(err, argocd.ErrNotFound) {
			if workerWide(err) {
				return err
			}
			_ = m.progress(ctx, op, "deleting the namespaces Application", err.Error())
			return err
		}
		return m.count(ctx, op, "deleting the namespaces Application", "", err == nil && m.firstDelete(cl.Name, op.ID, nsApp))
	}

	// Step 3.
	if found && !foreign {
		if err := c.DeleteProject(ctx, project); err != nil && !errors.Is(err, argocd.ErrNotFound) {
			return m.offboardStopped(ctx, op, "deleting the AppProject", err)
		}
	}
	kept := ""
	if foreign {
		kept = "; the AppProject " + project + " was kept: it has no runtime-manager label"
	}
	var final string
	if adopted {
		final = "released; the ArgoCD cluster record and its login were left as they were" + kept
	} else {
		others, missing, err := m.deleteRecords(ctx, c, cl.Name, op.ID)
		if err != nil {
			return m.offboardStopped(ctx, op, "deleting the ArgoCD cluster record", err)
		}

		// Step 4.
		if len(others) > 0 {
			kept += fmt.Sprintf("; kept the ArgoCD record(s) named %s at %s: not made by runtime-manager", cl.Name, clusterlogin.ShownServers(others))
		}
		for _, server := range missing {
			kept += fmt.Sprintf("; found no ArgoCD record of %s at %s: check it, the ArgoCD token may not be allowed to read clusters", cl.Name, validate.ShownURL(server))
		}
		final = "offboarded" + kept
		if why := m.cleanup(ctx, cl); why != "" {
			final += "; ServiceAccount kept: " + why
		}
	}

	// Step 5.
	m.forgetDeletes(cl.Name)
	return m.d.Store.InTx(ctx, func(tx *store.Tx) error {
		return clusterops.FinishOffboard(tx, op.Actor, cl.Name, final)
	})
}

// waitForDelete is the message while ArgoCD deletes apps. In orphan mode each of
// them got a delete without cascade already, so something else than the cascade
// holds it, for example the finalizer of a PostDelete hook.
func waitForDelete(apps []string, uninstall bool) string {
	sort.Strings(apps)
	msg := "waiting for ArgoCD to finish deleting " + strings.Join(apps, ", ")
	if !uninstall {
		msg += "; if this does not end, remove the finalizers (metadata.finalizers) of these Applications by hand in the cluster of ArgoCD"
	}
	return msg
}

// offboardStopped shows on op that ArgoCD failed on a step about the cluster as a
// whole, and returns the error. When ArgoCD itself may be down, it counts no time:
// pass does that, once it knows that ArgoCD works for another cluster.
func (m *Manager) offboardStopped(ctx context.Context, op *store.Operation, step string, err error) error {
	err = aboutCluster(err)
	if workerWide(err) || isClusterError(err) {
		_ = m.d.Store.SetOperationMessage(ctx, op.ID, step+": "+err.Error())
	} else {
		_ = m.progress(ctx, op, step, err.Error())
	}
	return err
}

// offboardDeletes is what one offboard did so far. It is in memory only: after a
// leader change, an Application can get one more delete, and a record that the last
// leader deleted can be reported as not found when its pass ended too early.
type offboardDeletes struct {
	op      string
	apps    map[string]bool // the Applications with a delete that ArgoCD accepted
	records map[string]bool // the servers where ArgoCD showed a record of ours
}

// offboardState returns what the offboard op of cluster did so far. The caller
// holds deletedMu.
func (m *Manager) offboardState(cluster, op string) offboardDeletes {
	d := m.deleted[cluster]
	if d.op != op {
		d = offboardDeletes{op, map[string]bool{}, map[string]bool{}}
		m.deleted[cluster] = d
	}
	return d
}

// deleteSent reports whether firstDelete knows app in the offboard op.
func (m *Manager) deleteSent(cluster, op, app string) bool {
	m.deletedMu.Lock()
	defer m.deletedMu.Unlock()
	return m.offboardState(cluster, op).apps[app]
}

// firstDelete remembers a delete that ArgoCD accepted, and reports if it is the
// first one of this Application in the offboard op. One that somebody creates again
// each time is no progress.
func (m *Manager) firstDelete(cluster, op, app string) bool {
	m.deletedMu.Lock()
	defer m.deletedMu.Unlock()
	d := m.offboardState(cluster, op)
	first := !d.apps[app]
	d.apps[app] = true
	return first
}

// recordSeen remembers that ArgoCD showed a record of ours at server.
func (m *Manager) recordSeen(cluster, op, server string) {
	m.deletedMu.Lock()
	defer m.deletedMu.Unlock()
	m.offboardState(cluster, op).records[server] = true
}

// neverSeen returns the servers at which recordSeen saw no record in the offboard op.
func (m *Manager) neverSeen(cluster, op string, servers []string) (out []string) {
	m.deletedMu.Lock()
	defer m.deletedMu.Unlock()
	for _, s := range servers {
		if !m.offboardState(cluster, op).records[s] {
			out = append(out, s)
		}
	}
	return out
}

// forgetDeletes forgets what offboardState holds about a cluster.
func (m *Manager) forgetDeletes(cluster string) {
	m.deletedMu.Lock()
	defer m.deletedMu.Unlock()
	delete(m.deleted, cluster)
}

// deletesSent is what one pass did with the Applications of an offboard.
type deletesSent struct {
	all     int  // the deletes that were sent
	first   bool // ArgoCD began to delete one more Application (see firstDelete)
	tripped bool // the delete breaker held back a cascade delete
	paced   bool // a cascade delete waits for the next minute
}

// deleteApps deletes the Applications of the present instances. In uninstall
// mode an Application waits while an Application of an addon that depends on
// its addon is still present; cascade follows the addon's uninstall_policy,
// but an IMPORTED instance never cascades: another tool still owns its objects.
// An instance in unlabelled counts as such a dependent, and gets no delete: its
// Application has no label of ours.
// In orphan mode every Application goes at once, without cascade. An
// Application in deleting (ArgoCD is still deleting it) gets no delete, but in
// orphan mode it gets deletes until ArgoCD accepts one, see offboard. It
// tries every other delete and returns what it sent, and the first error that is not
// about the breaker. Non-cascade deletes still go while the breaker is tripped, or
// while a cascade delete waits for a slot.
func (m *Manager) deleteApps(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster, op *store.Operation, present, unlabelled []store.Instance, deleting map[string]bool, uninstall bool) (sent deletesSent, err error) {
	project := onboard.ProjectName(cl.Name)
	addons := map[string]store.Addon{}
	dependents := slices.Concat(present, unlabelled)
	if uninstall {
		for _, i := range dependents {
			if _, ok := addons[i.Addon]; ok {
				continue
			}
			ad, err := m.d.Store.GetAddon(ctx, i.Addon)
			if err != nil {
				return sent, err
			}
			addons[i.Addon] = ad
		}
	}
	var first error
	for _, i := range present {
		name := cl.Name + "-" + i.Instance
		if deleting[name] && (uninstall || m.deleteSent(cl.Name, op.ID, name)) {
			continue
		}
		cascade := false
		if uninstall {
			if dependentPresent(i, dependents, addons) {
				continue
			}
			cascade = addons[i.Addon].UninstallPolicy == "cascade" && i.ManagementMode == "MANAGED"
		}
		err := m.deleteApp(ctx, c, inst.Name, source{cl.Name, true}, name, inst.Namespace, project, cascade)
		switch {
		case errors.Is(err, ErrBreakerTripped):
			sent.tripped = true
			continue
		case errors.Is(err, errWaitForSlot):
			sent.paced = true
			continue
		}
		sent.all++
		// "Not found" is no error below: for one that is being deleted, ArgoCD
		// takes the cascade finalizer away first, and then finds nothing to delete.
		if err == nil && m.firstDelete(cl.Name, op.ID, name) {
			sent.first = true
		}
		if err == nil || errors.Is(err, argocd.ErrNotFound) {
			continue
		}
		if workerWide(err) {
			return sent, err
		}
		if first == nil {
			first = err
		}
	}
	return sent, first
}

// dependentPresent reports whether another present instance belongs to an
// addon that depends on the addon of i.
func dependentPresent(i store.Instance, present []store.Instance, addons map[string]store.Addon) bool {
	for _, j := range present {
		if j.Instance == i.Instance || j.Addon == i.Addon {
			continue
		}
		for _, dep := range addons[j.Addon].DependsOn {
			if dep == i.Addon {
				return true
			}
		}
	}
	return false
}

// deleteRecords deletes the ArgoCD cluster records named name that
// runtime-manager made, by server. It reads the cluster again: record_servers
// says which ones these are, and an adopted cluster is refused. kept are the
// servers of the other records with that name: they are not ours. missing are the
// servers in record_servers at which no list showed a record in the offboard op.
// clusterlogin.DeleteRecord decides "gone" by listing the server again, never
// from the delete's status. No record of ours in the list means done.
//
// A server leaves record_servers as soon as its record is deleted. So when a
// later step fails, the next try does not touch a record that someone made
// there since. No push can change the list at the same time: a push needs a
// READY cluster and holds the cluster lock from that check to its end, and an
// offboard starts under the same lock. So the last push ended before the
// cluster became OFFBOARDING, and it never becomes READY again from there. A push
// that lost the lock cannot add a server: its save refuses an OFFBOARDING row.
//
// A change of the url of the ArgoCD empties the list of an unfinished onboarding.
// So the save refuses, with the error of CheckURL, once c talks to the old address:
// the list would come back, and count as proof in the new ArgoCD.
func (m *Manager) deleteRecords(ctx context.Context, c *argocd.Client, name, op string) (kept, missing []string, err error) {
	cl, err := m.d.Store.GetCluster(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	if err := clusterlogin.CheckOwner(cl); err != nil {
		return nil, nil, err
	}
	recs, err := named(ctx, c, name)
	if err != nil {
		return nil, nil, err
	}
	kept = clusterlogin.Foreign(recs, name, cl.RecordServers)
	left := slices.Clone(cl.RecordServers)
	for _, rec := range recs {
		if slices.Contains(kept, rec.Server) {
			continue
		}
		m.recordSeen(name, op, clusterlogin.TrimServer(rec.Server))
		if err := clusterlogin.DeleteRecord(ctx, c, rec.Server); err != nil {
			return nil, nil, fmt.Errorf("delete the record at %s: %w", validate.ShownURL(rec.Server), err)
		}
		left = slices.DeleteFunc(left, func(s string) bool { return s == clusterlogin.TrimServer(rec.Server) })
		err := m.d.Store.InTx(ctx, func(tx *store.Tx) error {
			if _, err := clusterlogin.CheckURL(tx, c); err != nil {
				return err
			}
			return tx.SetRecordServersOffboarding(name, left)
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return kept, m.neverSeen(name, op, left), nil
}

// named lists the cluster records with this name. It checks the names
// itself again, so a list that ignored the filter deletes nothing of others.
func named(ctx context.Context, c *argocd.Client, name string) ([]api.Cluster, error) {
	recs, err := c.ListClusters(ctx, name, "")
	if err != nil {
		return nil, err
	}
	var out []api.Cluster
	for _, r := range recs {
		if r.Name == name {
			out = append(out, r)
		}
	}
	return out, nil
}

// cleanup removes what the auth strategy made on the cluster, when the
// strategy can and the access provider still gives a kubeconfig. While another
// live cluster uses the same API server, the strategy keeps what that cluster
// may use (adapter.LoginInput.Shared). It returns
// why the objects were kept, or "" when there was nothing to keep. It never
// fails the offboard: ArgoCD no longer uses that login.
func (m *Manager) cleanup(ctx context.Context, cl store.Cluster) string {
	cleaner, ok := m.d.Login.Strategies[cl.AuthStrategy].(adapter.Cleaner)
	if !ok {
		return ""
	}
	kc, err := m.d.Login.Kubeconfig(ctx, cl, clusterlogin.Input{})
	if err != nil {
		return err.Error()
	}
	if len(kc) == 0 {
		return fmt.Sprintf("access provider %q gives no kubeconfig", cl.AccessProvider)
	}
	in := adapter.LoginInput{Cluster: cl.Info(), Kubeconfig: kc, Credentials: m.d.Login.Creds, Shared: m.d.Store.SharedServer(ctx, cl)}
	if err := cleaner.Cleanup(ctx, in); err != nil {
		m.d.Logger.Warn("reconciler: offboard cleanup", "cluster", cl.Name, "err", err)
		return err.Error()
	}
	return ""
}
