package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adopt"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterops"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/events"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/inventory"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/login"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/metrics"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/namespaces"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	rmotel "github.com/zufardhiyaulhaq/runtime-manager/internal/otel"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/registry"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/ui"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/inline"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/statictoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/clientcert"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/exec"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/providedtoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/satoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authz/roles"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/db"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/k8ssecret"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/driver/argocdhelm"
)

// Run starts the API, the ops endpoints and the reconciler, and blocks until
// ctx ends. Then it stops the reconciler, which also gives the leader lock back,
// and lets running HTTP calls end for up to shutdownDrain.
func Run(ctx context.Context, configPath string, opts ...Option) error {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	// Check adapter names before touching anything.
	if _, err := byName("auth strategy", nil, o.strategies, adapter.ClusterAuthStrategy.Name); err != nil {
		return err
	}
	if _, err := buildAccess(nil, nil, o.access); err != nil {
		return err
	}
	if _, err := byName("driver", nil, o.drivers, adapter.Driver.Type); err != nil {
		return err
	}
	if _, err := byName("approval gate", nil, o.gates, adapter.ApprovalGate.Name); err != nil {
		return err
	}
	if _, _, err := buildSinks(config.Events{}, o.sinks); err != nil {
		return err
	}
	if _, err := buildInventories(nil, o.inventories); err != nil {
		return err
	}
	if _, err := buildCatalogSources(nil, o.catalogs); err != nil {
		return err
	}
	log := o.logger
	if log == nil {
		log = slog.New(slog.NewJSONHandler(os.Stderr, nil))
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	// Traces are off unless the OTEL_* env vars turn them on.
	otelShutdown, err := rmotel.Setup(ctx, o.version)
	if err != nil {
		return err
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := otelShutdown(sctx); err != nil {
			log.Warn("otel: shutdown", "err", err.Error())
		}
	}()
	gates, err := buildGates(cfg.Approval, o.gates)
	if err != nil {
		return err
	}
	policy, err := approval.NewPolicy(cfg.Approval.Rules, gates)
	if err != nil {
		return err
	}
	sinks, filters, err := buildSinks(cfg.Events, o.sinks)
	if err != nil {
		return err
	}
	// The inventories are for onboarding and the leader's re-read loop.
	inventories, err := buildInventories(cfg.Inventories, o.inventories)
	if err != nil {
		return err
	}
	// The catalog sources are for the leader's catalog sync.
	catalogs, err := buildCatalogSources(cfg.CatalogSources, o.catalogs)
	if err != nil {
		return err
	}
	invTypes := map[string]string{}
	invIntervals := map[string]time.Duration{}
	for _, c := range cfg.Inventories {
		invTypes[c.Name], invIntervals[c.Name] = c.Type, c.Interval
	}
	catTypes := map[string]string{}
	catInfos := map[string]catalog.Info{}
	for _, c := range cfg.CatalogSources {
		catTypes[c.Name] = c.Type
		catInfos[c.Name] = catalog.Info{URL: c.URL, Branch: c.Branch, Path: c.Path, Interval: c.Interval, HasToken: c.Token != ""}
	}
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	catalog.WarnUnusedNamespacesAddon(ctx, st, log)

	dbc, err := db.New(st.Pool(), cfg.Credentials.DBKey)
	if err != nil {
		return err
	}
	builtin := []adapter.CredentialStore{dbc}
	if k := cfg.CredentialStores.K8sSecret; k != nil {
		cs, err := k8ssecret.Clientset(k.KubeconfigPath)
		if err != nil {
			return err
		}
		ks, err := k8ssecret.New(k8ssecret.Options{Clientset: cs, Namespaces: k.Namespaces})
		if err != nil {
			return err
		}
		builtin = append(builtin, ks)
	}
	credMap, err := byName("credential store", builtin, o.creds, adapter.CredentialStore.Scheme)
	if err != nil {
		return err
	}
	var credList []adapter.CredentialStore
	for _, c := range credMap {
		credList = append(credList, c)
	}
	creds, err := credential.NewRouter(credList...)
	if err != nil {
		return err
	}
	strategies, _ := byName("auth strategy", []adapter.ClusterAuthStrategy{satoken.New(satoken.Options{}), clientcert.New(), providedtoken.New(), exec.New()}, o.strategies, adapter.ClusterAuthStrategy.Name)
	access, err := buildAccess(cfg.AccessProviders, []adapter.ClusterAccessProvider{inline.New(creds)}, o.access)
	if err != nil {
		return err
	}
	drivers, _ := byName("driver", []adapter.Driver{argocdhelm.New()}, o.drivers, adapter.Driver.Type)

	promReg := prometheus.NewRegistry()
	promReg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m := metrics.New(promReg)

	// lp is nil with no auth.oidc and no static token: no login, no sessions.
	lp := buildLogin(&cfg, st, m, log, o.oidcRetry)
	authn := authChain(o.authn, statictoken.New(staticTokens(&cfg)), lp)
	authz := o.authz
	if authz == nil {
		authz = roles.New(cfg.Auth.Roles.Admin, cfg.Auth.Roles.Operator, cfg.Auth.Roles.Viewer)
	}

	reg := registry.NewBuiltin(st, creds)
	hc := &http.Client{Transport: rmotel.Transport(nil), Timeout: argoCDTimeout}
	newArgo := func(i adapter.ArgoCDInstance) *argocd.Client {
		return argocd.New(i, hc).WithTargetTimeout(argocd.TargetTimeout)
	}
	inst := &instances.Service{Store: st, Drivers: drivers, Authorizer: authz, NamespaceChart: cfg.NamespaceChart(),
		AppNamespace: func(ctx context.Context, name string) (string, error) {
			i, err := st.GetArgoCDInstance(ctx, name)
			return i.Namespace, err
		}}
	clusterLogin := clusterlogin.Deps{Strategies: strategies, Access: access, Creds: creds}
	invs := &inventory.Service{Store: st, Inventories: inventories, Types: invTypes}
	cats := &catalog.Syncer{Store: st, Sources: catalogs, Types: catTypes, Infos: catInfos, Creds: creds, Log: log}
	cats.WarnHidden(ctx)
	ob := &onboard.Service{Store: st, Registry: reg, Login: clusterLogin, NewArgoCD: newArgo, Instances: inst, Inventory: invs, Log: log}
	cops := &clusterops.Service{Store: st, Registry: reg, Login: clusterLogin, NewArgoCD: newArgo, Log: log, OperationTimeout: cfg.Reconcile.OperationTimeout}
	nss := &namespaces.Service{Store: st}
	// With no rules the policy gates nothing, so every write runs as before.
	appr := &approval.Service{Store: st, Policy: policy, Gates: gates, Authz: authz,
		CallbackBase: cfg.Approval.CallbackBaseURL, Log: log,
		Appliers: map[string]approval.Applier{
			approval.KindInstall: inst.Apply, approval.KindUpdate: inst.Apply, approval.KindUninstall: inst.Apply, approval.KindAdopt: inst.Apply,
			approval.KindOffboard: cops.ApplyOffboard, approval.KindUpdateEndpoint: cops.ApplyEndpoint,
			approval.KindNamespaceDelete: nss.ApplyDelete,
		}}
	inst.Approval, cops.Approval, nss.Approval = appr, appr, appr

	var flow *login.Flow
	if lp != nil {
		flow = lp.flow
	}
	apiH := api.NewHandler(api.Deps{Logger: log, Store: st, Authenticators: authn, Authorizer: authz, ExternalURL: cfg.ExternalURL,
		Services: api.Services{Creds: creds, Registry: reg, NewArgoCD: newArgo, Adopt: &adopt.Service{Store: st, Registry: reg, NewArgoCD: newArgo, Instances: inst}, Onboard: ob, Instances: inst, ClusterOps: cops,
			Namespaces: nss, Approval: appr, Inventory: invs, Catalog: cats, Login: flow}})
	// /v1/ and /auth/ go to the API; every other path is the UI.
	uiMux := http.NewServeMux()
	uiMux.Handle("/v1/", apiH)
	uiMux.Handle("/auth/", apiH)
	uiMux.Handle("/", ui.Handler(ui.Config{
		Login: lp != nil && lp.provider != nil, TokenLogin: lp != nil && len(lp.flow.Tokens) > 0, Version: o.version}))
	opsH := api.NewOpsHandler(st, promReg)

	apiL, opsL := o.apiL, o.opsL
	if apiL == nil {
		if apiL, err = net.Listen("tcp", cfg.Listen); err != nil {
			return err
		}
	}
	if opsL == nil {
		if opsL, err = net.Listen("tcp", cfg.OpsListen); err != nil {
			apiL.Close()
			return err
		}
	}
	// Only the API listener is traced; the ops listener (probes, metrics)
	// is not.
	limits := defaultTimeouts
	if o.timeouts != nil {
		limits = *o.timeouts
	}
	apiSrv := newHTTPServer(rmotel.Handler(uiMux), limits)
	opsSrv := newHTTPServer(opsH, limits)

	rctx, rcancel := context.WithCancel(context.Background())
	rdeps := reconcile.Deps{Store: st, Registry: reg, Instances: inst, ClusterOps: cops, Login: clusterLogin, NewArgoCD: newArgo,
		Config: cfg.Reconcile, Metrics: m, Logger: log, Approval: appr, ApprovalInterval: cfg.Approval.PollInterval,
		AutoInstalls: ob,
		// The deliverer runs with no sinks too: it marks events fanned out
		// and deletes old ones, so the outbox does not grow.
		Events:         &events.Deliverer{Store: st, Sinks: sinks, Filters: filters, Metrics: m, Logger: log},
		EventsInterval: cfg.Events.Interval,
		Inventory:      invs, InventoryIntervals: invIntervals,
		Catalog: cats}
	if lp != nil {
		// The leader counts and purges the sessions only when login is on.
		rdeps.Sessions, rdeps.SessionIdle = st, lp.flow.Idle
	}
	mgr := reconcile.New(rdeps)
	// The reconciler has its own context: it stops before the running calls end.
	mctx, mcancel := context.WithCancel(rctx)
	defer mcancel()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	if lp != nil && lp.provider != nil {
		// Discovery runs on every replica, not only the leader, until it
		// works. rctx lives as long as the server: go-oidc fetches signing
		// keys with it later.
		wg.Add(1)
		go func() { defer wg.Done(); lp.provider.Run(rctx) }()
	}
	wg.Add(3)
	go func() { defer wg.Done(); _ = mgr.Run(mctx) }()
	go func() { defer wg.Done(); errs <- serve(apiSrv, apiL) }()
	go func() { defer wg.Done(); errs <- serve(opsSrv, opsL) }()
	log.Info("runtime-manager started", "api", apiL.Addr().String(), "ops", opsL.Addr().String())

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errs:
	}
	// First the reconciler: it can hold the row of a cluster while ArgoCD works on
	// an Application, and a running call can wait for that row.
	mcancel()
	sctx, scancel := context.WithTimeout(context.Background(), shutdownDrain)
	defer scancel()
	_ = apiSrv.Shutdown(sctx)
	_ = opsSrv.Shutdown(sctx)
	rcancel()
	wg.Wait()
	if runErr != nil {
		return fmt.Errorf("server: %w", runErr)
	}
	return nil
}

// timeouts limit how long a client can hold a connection without a full
// request.
type timeouts struct{ header, read, idle time.Duration }

// shutdownDrain is how long running calls have to end at the stop. A call that
// already changed ArgoCD must still save the row, and can wait for it. The chart
// gives the pod more time than this (terminationGracePeriodSeconds).
const shutdownDrain = clusterlogin.RowTimeout + 15*time.Second

// argoCDTimeout is how long a call to ArgoCD may take. The calls in which ArgoCD
// can wait for a target cluster get argocd.TargetTimeout. Only the reconciler
// makes them, but it holds the cluster row during a create or an upsert. So while
// a cluster does not answer, a request that changes the row (an endpoint change,
// a rotation, an offboard) can wait that long too.
const argoCDTimeout = 30 * time.Second

var defaultTimeouts = timeouts{header: 10 * time.Second, read: 30 * time.Second, idle: 2 * time.Minute}

// newHTTPServer has no WriteTimeout: an onboard call can take more than 2 minutes
// before it answers. read ends with the request body, so it does not cut such a
// call.
func newHTTPServer(h http.Handler, t timeouts) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: t.header, ReadTimeout: t.read, IdleTimeout: t.idle}
}

func serve(s *http.Server, l net.Listener) error {
	if err := s.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
