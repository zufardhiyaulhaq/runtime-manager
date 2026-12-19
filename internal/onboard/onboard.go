// Package onboard registers a cluster with its ArgoCD instance (spec §9).
// Every step is safe to run again, so a failed call is fixed by a retry.
package onboard

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/inventory"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/kubeconfig"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Error is an onboarding failure with its HTTP status.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

func fail(status int, format string, a ...any) error {
	return &Error{Status: status, Msg: fmt.Sprintf(format, a...)}
}

// Request is POST /v1/clusters.
type Request struct {
	Name string `json:"name"`
	// Inventory names the inventory that gives env, provider, labels and
	// argocd_endpoint (D3). Empty or Builtin: the request gives them.
	Inventory      string            `json:"inventory"`
	Env            string            `json:"env"`
	Provider       string            `json:"provider"`
	Labels         map[string]string `json:"labels"`
	ArgoCDInstance string            `json:"argocd_instance"`
	ArgoCDEndpoint adapter.Endpoint  `json:"argocd_endpoint"`
	Auth           struct {
		Strategy string          `json:"strategy"`
		Config   json.RawMessage `json:"config"`
		// Material is login material for this request only. It is never
		// stored, logged or returned.
		Material json.RawMessage `json:"material"`
	} `json:"auth"`
	Access struct {
		Provider      string `json:"provider"`
		Kubeconfig    string `json:"kubeconfig"`
		KubeconfigRef string `json:"kubeconfig_ref"`
	} `json:"access"`
}

// Service runs onboarding.
type Service struct {
	Store     *store.Store
	Registry  adapter.ArgoCDRegistry
	Login     clusterlogin.Deps
	NewArgoCD func(adapter.ArgoCDInstance) *argocd.Client
	// Instances gives the repos the cluster's AppProject accepts, and
	// installs the addons whose install_selector matches. It must be set.
	Instances *instances.Service
	// KubeVersion reads "major.minor" from a cluster with an admin
	// kubeconfig. Nil means KubeVersionFromKubeconfig.
	KubeVersion func(ctx context.Context, kubeconfig []byte) (string, error)
	// Inventory looks up a cluster of a request with inventory set. Nil
	// means no inventory is configured.
	Inventory *inventory.Service
	// Log gets the automatic installs that failed. Nil means slog.Default.
	Log *slog.Logger
}

// Builtin is the inventory of a cluster whose request gave its env,
// provider, labels and endpoint.
const Builtin = "builtin"

// DetachTimeout bounds the work onboarding does after step 0, and the
// auto-installs after READY. That work runs on even if the caller goes away.
const DetachTimeout = 2 * time.Minute

// ProjectName is the AppProject of a cluster.
func ProjectName(cluster string) string { return "addons-" + cluster }

func (req Request) row() (store.Cluster, error) {
	access := map[string]string{}
	if req.Access.KubeconfigRef != "" {
		access["kubeconfig_ref"] = req.Access.KubeconfigRef
	}
	ac, _ := json.Marshal(access)
	auth := req.Auth.Config
	if len(bytes.TrimSpace(auth)) == 0 || string(bytes.TrimSpace(auth)) == "null" {
		auth = json.RawMessage(`{}`)
	}
	return store.Cluster{
		Name: req.Name, Env: req.Env, Provider: req.Provider, Labels: req.Labels,
		ArgoCDInstance: req.ArgoCDInstance, Endpoint: req.ArgoCDEndpoint,
		AuthStrategy: req.Auth.Strategy, AuthConfig: auth,
		AccessProvider: req.Access.Provider, AccessConfig: ac, InventorySource: req.Inventory, State: store.ClusterOnboarding,
	}, nil
}

// checkInventoryFields refuses a request that names an inventory and also
// gives a field the inventory owns (D3).
func checkInventoryFields(req Request) error {
	if req.Inventory == Builtin {
		return nil
	}
	var given []string
	if req.Env != "" {
		given = append(given, "env")
	}
	if req.Provider != "" {
		given = append(given, "provider")
	}
	if req.Labels != nil {
		given = append(given, "labels")
	}
	if req.ArgoCDEndpoint != (adapter.Endpoint{}) {
		given = append(given, "argocd_endpoint")
	}
	if len(given) > 0 {
		return fail(http.StatusBadRequest, "do not send %s with inventory %s: the inventory gives them", strings.Join(given, ", "), req.Inventory)
	}
	return nil
}

// fromInventory fills env, provider, labels and argocd_endpoint from the
// inventory the request names. It runs before step 0, so a failed lookup
// leaves no row.
func (s *Service) fromInventory(ctx context.Context, req *Request) error {
	if req.Inventory == Builtin {
		return nil
	}
	if s.Inventory == nil {
		return fail(http.StatusUnprocessableEntity, "inventory %q is not configured", req.Inventory)
	}
	c, err := s.Inventory.Lookup(ctx, req.Inventory, req.Name)
	switch {
	case errors.Is(err, inventory.ErrUnknown):
		return fail(http.StatusUnprocessableEntity, "inventory %q is not configured", req.Inventory)
	case errors.Is(err, adapter.ErrNotFound):
		return fail(http.StatusUnprocessableEntity, "cluster %s is not in inventory %s", req.Name, req.Inventory)
	case err != nil:
		// The error names the inventory and never holds an answer body.
		return fail(http.StatusBadGateway, "%v", err)
	}
	req.Env, req.Provider, req.Labels = c.Env, c.Provider, c.Labels
	req.ArgoCDEndpoint = adapter.Endpoint{Server: c.Endpoint.Server, CAData: c.Endpoint.CAData,
		ServerName: c.Endpoint.ServerName, ProxyURL: c.Endpoint.ProxyURL}
	return nil
}

// withInventoryData is cur with the fields an inventory owns taken from
// want, when want comes from an inventory: those fields are the inventory's
// to change.
func withInventoryData(cur, want store.Cluster) store.Cluster {
	if want.InventorySource != Builtin {
		cur.Env, cur.Provider, cur.Labels = want.Env, want.Provider, want.Labels
	}
	return cur
}

// sameSpec compares the fields a caller sets.
func sameSpec(a, b store.Cluster) bool {
	norm := func(c store.Cluster) []any {
		var auth, access any
		_ = json.Unmarshal(c.AuthConfig, &auth)
		_ = json.Unmarshal(c.AccessConfig, &access)
		l := c.Labels
		if l == nil {
			l = map[string]string{}
		}
		return []any{c.Env, c.Provider, l, c.ArgoCDInstance, c.Endpoint, c.AuthStrategy, auth, c.AccessProvider, access}
	}
	return reflect.DeepEqual(norm(a), norm(b))
}

// onboard runs the steps. created is true when this call made the cluster READY.
// onReady runs when the cluster is READY, also when it was before. It runs after the
// commit, because Put takes a share lock on the cluster row, and while the call still
// has the cluster lock. onboard returns the row that onReady returns.
func (s *Service) onboard(ctx context.Context, p adapter.Principal, req Request, onReady func(store.Cluster) store.Cluster) (store.Cluster, bool, error) {
	if req.Access.Provider == "" {
		req.Access.Provider = "inline"
	}
	if req.Inventory == "" {
		req.Inventory = Builtin
	}
	if err := checkInventoryFields(req); err != nil {
		return store.Cluster{}, false, err
	}
	strategy, ok := s.Login.Strategies[req.Auth.Strategy]
	if !ok {
		return store.Cluster{}, false, fail(http.StatusUnprocessableEntity, "auth strategy %q is not available", req.Auth.Strategy)
	}
	if _, ok := s.Login.Access[req.Access.Provider]; strategy.NeedsBootstrap() && !ok {
		return store.Cluster{}, false, fail(http.StatusUnprocessableEntity, "access provider %q is not available", req.Access.Provider)
	}
	if err := s.fromInventory(ctx, &req); err != nil {
		return store.Cluster{}, false, err
	}
	if err := validate.Labels(req.Labels); err != nil {
		return store.Cluster{}, false, fail(http.StatusUnprocessableEntity, "labels: %v", err)
	}
	// ArgoCD stores the server without a trailing '/': store the same, so
	// the push never takes its own record for an old one.
	req.ArgoCDEndpoint.Server = clusterlogin.TrimServer(req.ArgoCDEndpoint.Server)
	if req.ArgoCDEndpoint.Server == "" {
		return store.Cluster{}, false, fail(http.StatusUnprocessableEntity, "argocd_endpoint.server is required")
	}
	// Check auth.config before step 0 stores it: a secret put in a field
	// the strategy does not know is refused here, never stored.
	if err := s.Login.ValidateConfig(req.Auth.Strategy, req.Auth.Config); err != nil {
		return store.Cluster{}, false, loginErr(err)
	}
	inst, err := s.Store.GetArgoCDInstance(ctx, req.ArgoCDInstance)
	if errors.Is(err, store.ErrNotFound) {
		return store.Cluster{}, false, fail(http.StatusUnprocessableEntity, "ArgoCD instance %q does not exist", req.ArgoCDInstance)
	}
	if err != nil {
		return store.Cluster{}, false, err
	}
	want, err := req.row()
	if err != nil {
		return store.Cluster{}, false, err
	}

	// Steps 0-5 and the automatic installs hold the cluster lock: two calls for one
	// name never push at the same time, so neither deletes the record of the other.
	unlock, err := s.Store.LockCluster(ctx, req.Name)
	if errors.Is(err, store.ErrBusy) {
		return store.Cluster{}, false, fail(http.StatusConflict, "%v", err)
	}
	if err != nil {
		return store.Cluster{}, false, err
	}
	defer unlock()

	// Before the row is written: a bad URL is 422, a record or a project in
	// ArgoCD that is not ours is 409, and both leave nothing behind.
	if err := s.checkStart(ctx, want, inst); err != nil {
		return store.Cluster{}, false, err
	}

	// Step 0: record the cluster as ONBOARDING (or return the READY one). The
	// row shows the endpoint of this attempt. Which ArgoCD records are ours
	// is in record_servers, which step 0 does not change.
	var row store.Cluster
	done := false
	err = s.Store.InTx(ctx, func(tx *store.Tx) (err error) {
		// First: after this the instance cannot change its namespace, so what
		// the rest of the call reads of it stays true. Its url can change, and
		// argoCD checks that.
		inst, err = tx.ShareArgoCDInstance(req.ArgoCDInstance)
		if err != nil {
			return err
		}
		cur, err := tx.GetClusterForUpdate(req.Name)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		case cur.Origin == store.OriginAdopted && cur.State == store.ClusterOnboarding:
			return fail(http.StatusConflict, "the adopt of cluster %s from ArgoCD instance %s is not finished: send POST /v1/clusters/%s:adopt again with that instance, or release the cluster with DELETE /v1/clusters/%s", req.Name, cur.ArgoCDInstance, req.Name, req.Name)
		case cur.State == store.ClusterOffboarding:
			return fail(http.StatusConflict, "%s", Offboarding(cur, "onboard it again"))
		case cur.Origin == store.OriginAdopted && cur.State != store.ClusterOffboarded:
			return fail(http.StatusConflict, "cluster %s is adopted already: its ArgoCD record belongs to someone else, and onboarding does not replace it", req.Name)
		case cur.ArgoCDInstance != req.ArgoCDInstance && cur.State == store.ClusterOnboarding:
			return fail(http.StatusConflict, "onboarding of cluster %s on ArgoCD instance %s is not finished: send it again with that instance, or remove it with DELETE /v1/clusters/%s and then onboard it here", req.Name, cur.ArgoCDInstance, req.Name)
		case cur.ArgoCDInstance != req.ArgoCDInstance && cur.State != store.ClusterOffboarded:
			return fail(http.StatusConflict, "cluster %s is managed by ArgoCD instance %s", req.Name, cur.ArgoCDInstance)
		case cur.State == store.ClusterReady && sameSpec(cur, want) && cur.InventorySource == want.InventorySource:
			row, done = cur, true
			return nil
		case cur.State == store.ClusterReady && sameSpec(withInventoryData(cur, want), want):
			// The same cluster, moved to another inventory, or with newer
			// data from its inventory (D3). Only the inventory and the
			// fields it owns change; the login stays as it is.
			moved := want
			moved.State = cur.State
			if row, err = tx.UpsertCluster(moved); err != nil {
				return err
			}
			done = true
			return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "set-inventory", ObjectKind: "cluster", ObjectKey: req.Name, Before: cur, After: row})
		case cur.State == store.ClusterReady:
			return fail(http.StatusConflict, "cluster %s is %s with another spec; onboarding does not change an onboarded cluster", req.Name, cur.State)
		}
		if inst.Status != "active" {
			return fail(http.StatusConflict, "ArgoCD instance %s is %s and takes no new clusters", inst.Name, inst.Status)
		}
		// Again, with the write: the cluster lock does not stop a call for
		// another name with the same server.
		if err := checkServer(tx, cur, want); err != nil {
			return err
		}
		row, err = tx.UpsertCluster(want)
		if err != nil {
			return err
		}
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "onboard-start", ObjectKind: "cluster", ObjectKey: req.Name, After: row})
	})
	if err != nil {
		return row, false, err
	}
	if done {
		return onReady(row), false, nil
	}
	// From here on the work talks to the cluster and ArgoCD. The caller
	// going away must not stop it halfway, or ArgoCD may hold a record the
	// row never learns about.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DetachTimeout)
	defer cancel()

	// Steps 1-4: build the login, push it, then the project.
	in := clusterlogin.Input{Material: req.Auth.Material}
	if req.Access.Kubeconfig != "" {
		kc, err := base64.StdEncoding.DecodeString(req.Access.Kubeconfig)
		if err != nil {
			return row, false, fail(http.StatusBadRequest, "access.kubeconfig is not base64")
		}
		in.Kubeconfig = kc
	}
	login, err := s.Login.Login(ctx, row, row.Endpoint, in)
	if err != nil {
		return row, false, loginErr(err)
	}
	// ArgoCD reports a cluster's version only once it has Applications on
	// it, so read it now when we hold a kubeconfig. Best effort: the
	// reconciler refreshes it from ArgoCD later.
	if login.Kubeconfig != nil {
		read := s.KubeVersion
		if read == nil {
			read = KubeVersionFromKubeconfig
		}
		if v, err := read(ctx, login.Kubeconfig); err == nil && v != "" {
			if err := s.Store.SetK8sVersion(ctx, req.Name, v); err != nil {
				return row, false, err
			}
		}
	}
	// inst and row are from one transaction, so the record_servers of row are in
	// the ArgoCD of ac.
	ac, err := s.argoCD(ctx, inst)
	if err != nil {
		return row, false, err
	}
	// The push checks the records again, for one made since checkStart.
	if err := clusterlogin.PushNew(ctx, ac, api.Cluster{Name: req.Name, Server: row.Endpoint.Server, Config: login.Config}, clusterlogin.MineOfOnboarding(ctx, s.Store, ac, row)); err != nil {
		if errors.Is(err, clusterlogin.ErrSave) || errors.Is(err, clusterlogin.ErrCleanup) {
			// With ErrCleanup the new record was saved before.
			if lost := CheckRowNow(ctx, s.Store, row, Made{Record: errors.Is(err, clusterlogin.ErrCleanup)}); lost != nil {
				return row, false, lost
			}
		}
		return row, false, recordErr(err)
	}
	repos, err := s.Instances.ProjectRepos(ctx)
	if err != nil {
		return row, false, err
	}
	// Again, for a project made since checkStart: the login above can take
	// minutes.
	if _, err := CheckProject(ctx, ac, req.Name); err != nil {
		return row, false, err
	}
	if err := CheckRowNow(ctx, s.Store, row, Made{Record: true}); err != nil {
		return row, false, err
	}
	if _, err := ac.UpsertProject(ctx, Project(req.Name, repos)); err != nil {
		return row, false, fail(http.StatusBadGateway, "ArgoCD project upsert: %v", err)
	}

	// Step 5: READY, but only the row that this call wrote.
	var ready store.Cluster
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		// ErrNotFound: the cluster was removed, and then its ArgoCD instance.
		if _, err := clusterlogin.CheckURL(tx, ac); err != nil && !errors.Is(err, store.ErrNotFound) {
			return loginErr(err)
		}
		cur, err := tx.GetClusterForUpdate(req.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := CheckRow(cur, row, Made{Record: true, Project: true}); err != nil {
			return err
		}
		if !slices.Contains(cur.RecordServers, row.Endpoint.Server) {
			// The push added it. Only a url that changed, and then changed back,
			// takes it out. Without it, nothing knows that the record is ours.
			return loginErr(clusterlogin.URLChanged(req.ArgoCDInstance))
		}
		if _, err := tx.SetClusterLogin(req.Name, row.Endpoint, row.AuthConfig, login.RefsHash); err != nil {
			return err
		}
		if ready, err = tx.SetClusterState(req.Name, store.ClusterReady); err != nil {
			return err
		}
		if ready, err = tx.StartAutoInstalls(req.Name); err != nil {
			return err
		}
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "onboard", ObjectKind: "cluster", ObjectKey: req.Name, After: ready})
	})
	if err != nil {
		return row, false, err
	}
	return onReady(ready), true, nil
}

// Offboarding is the text of the 409 for an onboard or adopt call of cur, which is
// OFFBOARDING. again is what to do later. After an offboard that FAILED, only another
// DELETE goes on.
func Offboarding(cur store.Cluster, again string) string {
	removal := "offboard"
	if cur.Origin == store.OriginAdopted {
		removal = "release"
	}
	return fmt.Sprintf("cluster %s (%s) is OFFBOARDING; %s when it is OFFBOARDED; if its last %s failed, send DELETE /v1/clusters/%s again", cur.Name, cur.Origin, again, removal, cur.Name)
}

// Made is what a call made in ArgoCD, or may have made.
type Made struct{ Record, Project bool }

// CheckRow returns the error of Lost when cur, the row of the cluster now, is not row
// any more, which UpsertCluster returned to this onboard or adopt call.
func CheckRow(cur, row store.Cluster, made Made) error {
	if cur.Onboards(row) {
		return nil
	}
	return Lost(cur, row, made)
}

// Lost is the *Error 409 of a call that worked on row, but another call removed that
// cluster or used its name again: the call lost the cluster lock. cur is the row now,
// or zero when there is none. made is what the call did in ArgoCD so far. The call
// changes nothing in ArgoCD after it sees this, so the error names what can stay
// there. It leaves out what the cluster in cur has for sure: the record when
// record_servers has its server, or when it was adopted at that server, and the
// project when its DELETE removes it.
func Lost(cur, row store.Cluster, made Made) error {
	now := "it does not exist now"
	if cur.Name != "" {
		now = fmt.Sprintf("it is %s on ArgoCD instance %s now", cur.State, cur.ArgoCDInstance)
	}
	msg := fmt.Sprintf("cluster %s is not the one of this call any more: another call removed it or sent it again, and %s", row.Name, now)
	live := cur.ArgoCDInstance == row.ArgoCDInstance && (cur.State == store.ClusterOnboarding || cur.State == store.ClusterReady)
	hasRecord := live && (slices.Contains(cur.RecordServers, row.Endpoint.Server) ||
		cur.Origin == store.OriginAdopted && cur.Endpoint.Server == row.Endpoint.Server)
	hasProject := live && !cur.MadeNoRecord()
	var left []string
	if made.Record && !hasRecord {
		left = append(left, fmt.Sprintf("the cluster record %s at %s", row.Name, validate.ShownURL(row.Endpoint.Server)))
	}
	if made.Project && !hasProject {
		left = append(left, "the project "+ProjectName(row.Name))
	}
	if len(left) == 0 {
		return fail(http.StatusConflict, "%s; read the cluster, and send this call again if you still need it", msg)
	}
	return fail(http.StatusConflict, "%s; this call may have left %s in ArgoCD instance %s: read the cluster again, and delete in that ArgoCD what it does not use", msg, strings.Join(left, " and "), row.ArgoCDInstance)
}

// CheckRowNow is CheckRow with the row read now, for right before a write to ArgoCD.
func CheckRowNow(ctx context.Context, st *store.Store, row store.Cluster, made Made) error {
	cur, err := st.GetCluster(ctx, row.Name)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return CheckRow(cur, row, made)
}

// argoCD is a client for inst with its token, or an *Error: 422 without a token, and
// 409 when the url changed since inst was read.
func (s *Service) argoCD(ctx context.Context, inst store.ArgoCDInstance) (*argocd.Client, error) {
	resolved, err := s.Registry.Get(ctx, inst.Name)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, "%v", err)
	}
	if !inst.SameURL(resolved.URL) {
		return nil, loginErr(clusterlogin.URLChanged(inst.Name))
	}
	return s.NewArgoCD(resolved), nil
}

// loginErr turns a *clusterlogin.Error into an error of this package.
func loginErr(err error) error {
	var le *clusterlogin.Error
	if errors.As(err, &le) {
		return fail(le.Status, "%s", le.Msg)
	}
	return err
}

// recordErr maps an error of CheckNew or PushNew.
func recordErr(err error) error {
	var le *clusterlogin.Error
	switch {
	case errors.As(err, &le): // the url of the ArgoCD changed
		return loginErr(le)
	case errors.Is(err, clusterlogin.ErrSave):
		return err
	case errors.Is(err, clusterlogin.ErrServerTaken), errors.Is(err, clusterlogin.ErrNameTaken):
		return fail(http.StatusConflict, "%v", err)
	}
	return fail(http.StatusBadGateway, "ArgoCD cluster record: %v", err)
}

// checkServer refuses, with 409, the server of want when another live cluster
// uses it. cur is the row now. A half-done onboarding that may have a record at
// the server has the server already, so its retry always goes on.
func checkServer(tx *store.Tx, cur, want store.Cluster) error {
	if cur.State == store.ClusterOnboarding && cur.Origin == store.OriginOnboarded && cur.ArgoCDInstance == want.ArgoCDInstance &&
		slices.Contains(cur.RecordServers, want.Endpoint.Server) {
		return nil
	}
	err := tx.CheckServer(want.Name, want.ArgoCDInstance, want.Endpoint.Server)
	var used *store.ServerUsedError
	if errors.As(err, &used) {
		return fail(http.StatusConflict, "%v", used)
	}
	return err
}

// checkStart refuses, with 422, an onboarding to an endpoint with a URL that is
// not valid, and with 409 one that would touch an ArgoCD record or an AppProject
// that runtime-manager did not make, or whose server another live cluster uses.
// It looks only when step 0 is about to start an attempt; step 0 decides every
// other case by itself, and none of them stores another endpoint. The caller
// holds the cluster lock.
func (s *Service) checkStart(ctx context.Context, want store.Cluster, inst store.ArgoCDInstance) error {
	cur, err := s.Store.GetCluster(ctx, want.Name)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	starts := err != nil || cur.State == store.ClusterOffboarded ||
		(cur.State == store.ClusterOnboarding && cur.Origin == store.OriginOnboarded && cur.ArgoCDInstance == want.ArgoCDInstance)
	if !starts || inst.Status != "active" {
		return nil
	}
	if err := validate.Endpoint(want.Endpoint.Server, want.Endpoint.ProxyURL); err != nil {
		from := ""
		if want.InventorySource != Builtin {
			from = "inventory " + want.InventorySource + ": "
		}
		return fail(http.StatusUnprocessableEntity, "%sargocd_endpoint.%v", from, err)
	}
	if err := s.Store.InTx(ctx, func(tx *store.Tx) error { return checkServer(tx, cur, want) }); err != nil {
		return err
	}
	ac, err := s.argoCD(ctx, inst)
	if err != nil {
		return err
	}
	if err := clusterlogin.CheckNew(ctx, ac, want.Name, want.Endpoint.Server, clusterlogin.MineOfOnboarding(ctx, s.Store, ac, cur)); err != nil {
		return recordErr(err)
	}
	_, err = CheckProject(ctx, ac, want.Name)
	return err
}

// LabelManagedBy with the value ManagedBy is on every ArgoCD object that
// runtime-manager makes, except the cluster record.
const (
	LabelManagedBy = "runtime-manager.io/managed-by"
	ManagedBy      = "runtime-manager"
)

// ManagedByUs reports whether an ArgoCD object carries runtime-manager's label.
func ManagedByUs(o api.ObjectMeta) bool { return o.Labels[LabelManagedBy] == ManagedBy }

// CheckProject reports whether the cluster's AppProject exists. One without
// runtime-manager's label is someone else's: an *Error with 409. ArgoCD keeps
// the labels of a project when it is upserted, so the label proves who made it.
func CheckProject(ctx context.Context, ac *argocd.Client, cluster string) (exists bool, err error) {
	name := ProjectName(cluster)
	got, found, err := ac.FindProject(ctx, name)
	if err != nil {
		return false, fail(http.StatusBadGateway, "ArgoCD project: %v", err)
	}
	if found && !ManagedByUs(got.Metadata) {
		return true, fail(http.StatusConflict, "ArgoCD already has a project %s that runtime-manager did not make (no label %s=%s); rename or delete it first, or add the label if it is runtime-manager's", name, LabelManagedBy, ManagedBy)
	}
	return found, nil
}

// Project is the AppProject of a cluster: this cluster is the only
// destination, and the catalog repos plus the namespace chart repo are the
// only sources.
func Project(cluster string, repos []string) api.AppProject {
	if repos == nil {
		repos = []string{}
	}
	return api.AppProject{
		Metadata: api.ObjectMeta{Name: ProjectName(cluster), Labels: map[string]string{LabelManagedBy: ManagedBy}},
		Spec: api.AppProjectSpec{
			Description:              "Addons of cluster " + cluster + ", managed by runtime-manager",
			SourceRepos:              repos,
			Destinations:             []api.Destination{{Name: cluster, Namespace: "*"}},
			ClusterResourceWhitelist: []api.GroupKind{{Group: "*", Kind: "*"}},
		},
	}
}

// KubeVersionFromKubeconfig reads the API server version as "major.minor".
func KubeVersionFromKubeconfig(ctx context.Context, kc []byte) (string, error) {
	cs, err := kubeconfig.Clientset(kc, 10*time.Second)
	if err != nil {
		return "", err
	}
	v, err := cs.Discovery().ServerVersion()
	if err != nil {
		return "", err
	}
	return v.Major + "." + strings.TrimRight(v.Minor, "+"), nil
}
