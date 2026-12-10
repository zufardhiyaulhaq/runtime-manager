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
	"net/http"
	"reflect"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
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
	Name           string            `json:"name"`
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
	// Instances installs the addons whose install_selector matches. Nil
	// turns that off.
	Instances *instances.Service
	// KubeVersion reads "major.minor" from a cluster with an admin
	// kubeconfig. Nil means KubeVersionFromKubeconfig.
	KubeVersion func(ctx context.Context, kubeconfig []byte) (string, error)
}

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
		AccessProvider: req.Access.Provider, AccessConfig: ac, State: store.ClusterOnboarding,
	}, nil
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
func (s *Service) onboard(ctx context.Context, p adapter.Principal, req Request) (store.Cluster, bool, error) {
	if req.Access.Provider == "" {
		req.Access.Provider = "inline"
	}
	strategy, ok := s.Login.Strategies[req.Auth.Strategy]
	if !ok {
		return store.Cluster{}, false, fail(http.StatusUnprocessableEntity, "auth strategy %q is not available", req.Auth.Strategy)
	}
	if _, ok := s.Login.Access[req.Access.Provider]; strategy.NeedsBootstrap() && !ok {
		return store.Cluster{}, false, fail(http.StatusUnprocessableEntity, "access provider %q is not available", req.Access.Provider)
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
		var le *clusterlogin.Error
		if errors.As(err, &le) {
			return store.Cluster{}, false, fail(le.Status, "%s", le.Msg)
		}
		return store.Cluster{}, false, err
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

	// Steps 0-5 hold the cluster lock: two calls for one name never push at
	// the same time, so neither deletes the record of the other.
	unlock, err := s.Store.LockCluster(ctx, req.Name)
	if errors.Is(err, store.ErrBusy) {
		return store.Cluster{}, false, fail(http.StatusConflict, "%v", err)
	}
	if err != nil {
		return store.Cluster{}, false, err
	}
	defer unlock()

	// Step 0: record the cluster as ONBOARDING (or return the READY one).
	// prev is the server of an earlier failed attempt, read before the row
	// is overwritten: its ArgoCD record is ours to delete.
	var row store.Cluster
	var prev string
	done := false
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		cur, err := tx.GetClusterForUpdate(req.Name)
		if err == nil && cur.State == store.ClusterOnboarding {
			prev = cur.Endpoint.Server
		}
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		case cur.ArgoCDInstance != req.ArgoCDInstance && cur.State != store.ClusterOffboarded:
			return fail(http.StatusConflict, "cluster %s is managed by ArgoCD instance %s", req.Name, cur.ArgoCDInstance)
		case cur.State == store.ClusterReady && sameSpec(cur, want):
			row, done = cur, true
			return nil
		case cur.State == store.ClusterReady || cur.State == store.ClusterOffboarding:
			return fail(http.StatusConflict, "cluster %s is %s with another spec; onboarding does not change an onboarded cluster", req.Name, cur.State)
		}
		if inst.Status != "active" {
			return fail(http.StatusConflict, "ArgoCD instance %s is %s and takes no new clusters", inst.Name, inst.Status)
		}
		row, err = tx.UpsertCluster(want)
		if err != nil {
			return err
		}
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "onboard-start", ObjectKind: "cluster", ObjectKey: req.Name, After: row})
	})
	if err != nil || done {
		return row, false, err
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
	var le *clusterlogin.Error
	switch {
	case errors.As(err, &le):
		return row, false, fail(le.Status, "%s", le.Msg)
	case err != nil:
		return row, false, err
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
	resolved, err := s.Registry.Get(ctx, req.ArgoCDInstance)
	if err != nil {
		return row, false, fail(http.StatusUnprocessableEntity, "%v", err)
	}
	ac := s.NewArgoCD(resolved)
	// Only the record of an earlier failed attempt (prev) may be deleted; a
	// record with this name anywhere else is someone else's: 409.
	_, err = clusterlogin.PushNew(ctx, ac, api.Cluster{Name: req.Name, Server: row.Endpoint.Server, Config: login.Config}, prev)
	switch {
	case errors.Is(err, clusterlogin.ErrServerTaken), errors.Is(err, clusterlogin.ErrNameTaken):
		return row, false, fail(http.StatusConflict, "%v", err)
	case err != nil:
		return row, false, fail(http.StatusBadGateway, "ArgoCD cluster record: %v", err)
	}
	repos, err := s.Store.CatalogRepoURLs(ctx)
	if err != nil {
		return row, false, err
	}
	if _, err := ac.UpsertProject(ctx, Project(req.Name, repos)); err != nil {
		return row, false, fail(http.StatusBadGateway, "ArgoCD project upsert: %v", err)
	}

	// Step 5: READY. The row is locked first: when a parallel call got here
	// before us, the cluster is READY already and this call did not make it so.
	created := false
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		created = false
		cur, err := tx.GetClusterForUpdate(req.Name)
		if err != nil {
			return err
		}
		if cur.State == store.ClusterReady {
			// The lock makes this rare (a writer that does not take it).
			// Another spec means our push may not be what ArgoCD has.
			if !sameSpec(cur, want) {
				return fail(http.StatusConflict, "cluster %s was onboarded with another spec by another call", req.Name)
			}
			row = cur
			return nil
		}
		if cur.State != store.ClusterOnboarding {
			return fail(http.StatusConflict, "cluster %s is %s", req.Name, cur.State)
		}
		if _, err := tx.SetClusterLogin(req.Name, row.Endpoint, row.AuthConfig, login.RefsHash); err != nil {
			return err
		}
		row, err = tx.SetClusterState(req.Name, store.ClusterReady)
		if err != nil {
			return err
		}
		created = true
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "onboard", ObjectKind: "cluster", ObjectKey: req.Name, After: row})
	})
	return row, err == nil && created, err
}

// Project is the AppProject of a cluster: this cluster is the only
// destination and the catalog repos are the only sources.
func Project(cluster string, repos []string) api.AppProject {
	if repos == nil {
		repos = []string{}
	}
	return api.AppProject{
		Metadata: api.ObjectMeta{Name: ProjectName(cluster), Labels: map[string]string{"runtime-manager.io/managed-by": "runtime-manager"}},
		Spec: api.AppProjectSpec{
			Description:              "Addons of cluster " + cluster + ", managed by runtime-manager",
			SourceRepos:              repos,
			Destinations:             []api.Destination{{Name: cluster, Namespace: "*"}},
			ClusterResourceWhitelist: []api.GroupKind{{Group: "*", Kind: "*"}},
		},
	}
}

// KubeVersionFromKubeconfig reads the API server version as "major.minor".
func KubeVersionFromKubeconfig(ctx context.Context, kubeconfig []byte) (string, error) {
	cfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return "", err
	}
	cfg.Timeout = 10 * time.Second
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return "", err
	}
	v, err := cs.Discovery().ServerVersion()
	if err != nil {
		return "", err
	}
	return v.Major + "." + strings.TrimRight(v.Minor, "+"), nil
}
