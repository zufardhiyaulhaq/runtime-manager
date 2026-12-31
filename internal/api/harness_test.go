package api_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	apispec "github.com/zufardhiyaulhaq/runtime-manager/api"
	adoptpkg "github.com/zufardhiyaulhaq/runtime-manager/internal/adopt"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterops"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/inventory"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/namespaces"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/nschart"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/registry"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/inline"
	httpgate "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/http"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/statictoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/providedtoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authstrategy/satoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authz/roles"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/db"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/driver/argocdhelm"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// testMaterialStrategy names a test-only strategy that reads {"token": ...}
// from the request material, like provided-token does.
const testMaterialStrategy = "test-material"

type materialStrategy struct{}

func (materialStrategy) Name() string         { return testMaterialStrategy }
func (materialStrategy) NeedsBootstrap() bool { return false }
func (materialStrategy) Login(_ context.Context, in adapter.LoginInput) (argoapi.ClusterConfig, error) {
	var m struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(in.Material, &m); err != nil || m.Token == "" {
		return argoapi.ClusterConfig{}, errors.New("test-material: send material.token")
	}
	return argoapi.ClusterConfig{BearerToken: m.Token}, nil
}

// syncBuffer is a bytes.Buffer safe for the logger's concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

var specDoc = func() *openapi3.T {
	doc, err := openapi3.NewLoader().LoadFromData(apispec.OpenAPI)
	if err != nil {
		panic(err)
	}
	return doc
}()

type harness struct {
	t     *testing.T
	h     http.Handler
	store *store.Store
	argo  *argocdfake.Server
	kube  *fake.Clientset
	creds adapter.CredentialStore
	// kubeVersion is what onboarding reads from the cluster ("" = unknown).
	kubeVersion *string
	// beforeLogin, when set, runs inside onboarding after step 0 and before
	// the cluster is marked READY (it is the kube version read).
	beforeLogin *func()
	// logs holds everything the API logged, at debug level and up.
	logs *syncBuffer
	// rdeps are the reconciler's dependencies; startReconciler runs it.
	rdeps reconcile.Deps
	// rlogs holds everything the reconciler logged.
	rlogs *syncBuffer
	// cops is the cluster operations service, for tests that tune it.
	cops *clusterops.Service
	// approval gates every write of addon "gated" with gate.
	approval *approval.Service
	gate     *testGate
	// inv is inventory "inv1" (type "test"); invSvc reads it.
	inv    *testInventory
	invSvc *inventory.Service
	// access is the login's access providers; a test may add one.
	access map[string]adapter.ClusterAccessProvider
	// cat is catalog source "git1" (type "git"); catSync syncs it.
	cat     *testCatalog
	catSync *catalog.Syncer
}

// gatedAddon is the addon the harness policy sends to testGateName.
const (
	gatedAddon   = "gated"
	testGateName = "test-gate"
)

// testGate is the harness approval gate. Its refs are ref-1, ref-2, ...
// and its decision is the test's to set; it starts pending.
type testGate struct {
	mu       sync.Mutex
	requests []adapter.ApprovalRequest
	decision adapter.ApprovalDecision
}

func (g *testGate) Name() string { return testGateName }

func (g *testGate) Request(_ context.Context, r adapter.ApprovalRequest) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, r)
	return "ref-" + strconv.Itoa(len(g.requests)), nil
}

func (g *testGate) Status(context.Context, string) (adapter.ApprovalDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.decision.State == "" {
		return adapter.ApprovalDecision{State: adapter.ApprovalPending}, nil
	}
	return g.decision, nil
}

// testGateSecret signs the harness gate's callbacks.
var testGateSecret = []byte("test-gate-secret")

// VerifyCallback checks a callback the way the built-in http gate does, with
// testGateSecret.
func (g *testGate) VerifyCallback(h http.Header, body []byte, now time.Time) (string, adapter.ApprovalDecision, error) {
	return httpgate.New(httpgate.Options{Name: testGateName, URL: "http://gate.invalid", Secret: testGateSecret}).VerifyCallback(h, body, now)
}

func (g *testGate) seen() []adapter.ApprovalRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]adapter.ApprovalRequest(nil), g.requests...)
}

// decide sets the gate's answer for every ref and runs one approval poll.
func (h *harness) decide(state adapter.ApprovalState, msg string) {
	h.t.Helper()
	h.gate.mu.Lock()
	h.gate.decision = adapter.ApprovalDecision{State: state, Message: msg}
	h.gate.mu.Unlock()
	if err := h.approval.Poll(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

// fillTokens plays the token controller: it fills every token Secret on get.
func fillTokens(cs *fake.Clientset, token string) {
	var n atomic.Int32
	cs.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		obj, err := cs.Tracker().Get(corev1.SchemeGroupVersion.WithResource("secrets"), a.GetNamespace(), a.(k8stesting.GetAction).GetName())
		if err != nil {
			return true, nil, err
		}
		s := obj.(*corev1.Secret).DeepCopy()
		if len(s.Data["token"]) == 0 {
			// The first Secret has the plain token; the later ones have their
			// name in it, so tests can tell them apart.
			tok := token
			if n.Add(1) > 1 {
				tok = token + "-" + s.Name
			}
			s.Data = map[string][]byte{"token": []byte(tok), "ca.crt": []byte("cluster-ca")}
			_ = cs.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), s, a.GetNamespace())
		}
		return true, s, nil
	})
}

// newHarness builds the test API. Each opt may change the API's Deps before
// the handler is built.
func newHarness(t *testing.T, opts ...func(*api.Deps)) *harness {
	t.Helper()
	st := storetest.New(t)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	dbc, err := db.New(st.Pool(), key)
	if err != nil {
		t.Fatal(err)
	}
	creds, _ := credential.NewRouter(dbc)
	argo := argocdfake.New("argo-token")
	t.Cleanup(argo.Close)
	kube := fake.NewSimpleClientset()
	fillTokens(kube, "jwt-1")
	reg := registry.NewBuiltin(st, creds)
	newArgo := func(i adapter.ArgoCDInstance) *argocd.Client { return argocd.New(i, http.DefaultClient) }
	kubeVersion := new(string)
	beforeLogin := new(func())
	inv := &testInventory{clusters: map[string]adapter.InventoryCluster{}}
	invSvc := &inventory.Service{Store: st, Inventories: map[string]adapter.ClusterInventory{"inv1": inv}, Types: map[string]string{"inv1": "test"}}
	access := map[string]adapter.ClusterAccessProvider{"inline": inline.New(creds)}
	cat := &testCatalog{}
	catSync := &catalog.Syncer{Store: st, Sources: map[string]adapter.CatalogSource{"git1": cat}, Types: map[string]string{"git1": "git"}, Creds: creds}
	ob := &onboard.Service{
		Inventory: invSvc,
		KubeVersion: func(context.Context, []byte) (string, error) {
			if *beforeLogin != nil {
				(*beforeLogin)()
			}
			return *kubeVersion, nil
		},
		Store:    st,
		Registry: reg,
		Login: clusterlogin.Deps{
			Strategies: map[string]adapter.ClusterAuthStrategy{
				"serviceaccount-token": satoken.New(satoken.Options{
					TokenWait: time.Second, Clientset: func([]byte) (kubernetes.Interface, error) { return kube, nil }}),
				testMaterialStrategy: materialStrategy{},
				"provided-token":     providedtoken.New(),
			},
			Access: access,
			Creds:  creds,
		},
		NewArgoCD: newArgo,
	}
	cops := &clusterops.Service{Store: st, Registry: reg, Login: ob.Login, NewArgoCD: newArgo}
	authz := roles.New([]string{"admins"}, []string{"ops"}, []string{"view"})
	inst := &instances.Service{Store: st, Drivers: map[string]adapter.Driver{"argocd-helm": argocdhelm.New()}, Authorizer: authz,
		NamespaceChart: nschart.Chart{RepoURL: "https://charts.example.com", Chart: "system-namespaces", TargetRevision: "0.1.0"}}
	ob.Instances = inst
	nss := &namespaces.Service{Store: st}
	logs := &syncBuffer{}
	gate := &testGate{}
	gates := map[string]adapter.ApprovalGate{testGateName: gate}
	policy, err := approval.NewPolicy([]config.ApprovalRule{
		{Addons: []string{gatedAddon}, Gate: testGateName},
		{Kinds: []string{"offboard", "update-endpoint", "namespace-delete"}, ClusterSelector: map[string]string{"approval": "required"}, Gate: testGateName},
		{Kinds: []string{"update-endpoint", "namespace-delete"}, ClusterSelector: map[string]string{"approval": "partial"}, Gate: testGateName},
	}, gates)
	if err != nil {
		t.Fatal(err)
	}
	appr := &approval.Service{Store: st, Policy: policy, Gates: gates, Authz: authz,
		Appliers: map[string]approval.Applier{"install": inst.Apply, "update": inst.Apply, "uninstall": inst.Apply, "adopt": inst.Apply,
			"offboard": cops.ApplyOffboard, "update-endpoint": cops.ApplyEndpoint, "namespace-delete": nss.ApplyDelete},
		Log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	inst.Approval = appr
	cops.Approval = appr
	nss.Approval = appr
	deps := api.Deps{
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Store:  st,
		Authenticators: []adapter.Authenticator{statictoken.New([]statictoken.Token{
			{Name: "admin", Token: "admin-token", Groups: []string{"admins"}},
			{Name: "ops", Token: "ops-token", Groups: []string{"ops"}},
			{Name: "viewer", Token: "viewer-token", Groups: []string{"view"}},
		})},
		Authorizer: authz,
		Services: api.Services{Creds: creds, Registry: reg, NewArgoCD: newArgo, Adopt: &adoptpkg.Service{Store: st, Registry: reg, NewArgoCD: newArgo, Instances: inst}, Onboard: ob, Instances: inst, ClusterOps: cops, Namespaces: nss, Approval: appr,
			Inventory: invSvc, Catalog: catSync},
	}
	for _, opt := range opts {
		opt(&deps)
	}
	ob.Log = deps.Logger
	h := api.NewHandler(deps)
	rlogs := &syncBuffer{}
	rdeps := reconcile.Deps{Store: st, Registry: reg, Instances: inst, ClusterOps: cops, Login: ob.Login, NewArgoCD: newArgo,
		Logger: slog.New(slog.NewTextHandler(rlogs, nil)), LeaderRetry: 100 * time.Millisecond,
		// A test that wants the approval poller sets rdeps.Approval.
		ApprovalInterval: 50 * time.Millisecond,
		AutoInstalls:     ob, AutoInstallsInterval: 50 * time.Millisecond}
	return &harness{t: t, h: h, store: st, argo: argo, kube: kube, creds: creds, kubeVersion: kubeVersion, beforeLogin: beforeLogin, logs: logs, rdeps: rdeps, rlogs: rlogs, cops: cops, approval: appr, gate: gate, inv: inv, invSvc: invSvc, access: access, cat: cat, catSync: catSync}
}

// startReconciler runs the reconciler against the harness until the test
// ends and returns it. Zero fields of cfg get short test values.
func (h *harness) startReconciler(cfg config.Reconcile) *reconcile.Manager {
	h.t.Helper()
	if cfg.Interval == 0 {
		cfg.Interval = 50 * time.Millisecond
	}
	if cfg.OperationTimeout == 0 {
		cfg.OperationTimeout = time.Minute
	}
	if cfg.MaxBackoff == 0 {
		cfg.MaxBackoff = 100 * time.Millisecond
	}
	d := h.rdeps
	d.Config = cfg
	m := reconcile.New(d)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _ = m.Run(ctx) }()
	h.t.Cleanup(func() { cancel(); wg.Wait() })
	eventually(h.t, 5*time.Second, "reconciler leads", m.IsLeader)
	return m
}

// eventually fails the test when cond is not true within d.
func eventually(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

type resp struct {
	*httptest.ResponseRecorder
}

func (r resp) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", r.Body.String(), err)
	}
	return m
}

// do sends a request as token ("admin" by default) and checks the response
// against api/openapi.yaml.
func (h *harness) do(method, path string, body any, hdr ...string) resp {
	h.t.Helper()
	return h.as("admin-token", method, path, body, hdr...)
}

// as sends a request as token; an empty token sends no Authorization header.
func (h *harness) as(token, method, path string, body any, hdr ...string) resp {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		if s, ok := body.(string); ok {
			rd = strings.NewReader(s)
		} else {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
	}
	r := httptest.NewRequest(method, path, rd)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, r)
	h.checkSpec(method, path, rec)
	return resp{rec}
}

func (h *harness) checkSpec(method, path string, rec *httptest.ResponseRecorder) {
	h.t.Helper()
	opID, params, ok := api.Match(method, strings.SplitN(path, "?", 2)[0])
	if !ok {
		return
	}
	var route *routers.Route
	for tmpl, item := range specDoc.Paths.Map() {
		for m, op := range item.Operations() {
			if op.OperationID == opID {
				route = &routers.Route{Spec: specDoc, Path: tmpl, PathItem: item, Method: m, Operation: op}
			}
		}
	}
	req := httptest.NewRequest(method, path, nil)
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route},
		Status:                 rec.Code,
		Header:                 rec.Header(),
		Body:                   io.NopCloser(bytes.NewReader(rec.Body.Bytes())),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true},
	}
	if err := openapi3filter.ValidateResponse(context.Background(), in); err != nil {
		h.t.Errorf("%s %s → %d does not match openapi.yaml: %v\nbody: %s", method, path, rec.Code, err, rec.Body.String())
	}
}

func etag(r resp) string { return r.Header().Get("ETag") }

// seedArgoCD registers ArgoCD instance a1 (pointing at the fake) with credentials.
func (h *harness) seedArgoCD(name string) {
	h.t.Helper()
	if r := h.do("POST", "/v1/argocd-instances", map[string]any{"name": name, "url": h.argo.URL()}); r.Code != 201 {
		h.t.Fatalf("create argocd: %d %s", r.Code, r.Body)
	}
	if r := h.do("PUT", "/v1/argocd-instances/"+name+"/credentials", map[string]any{"token": "argo-token"}); r.Code != 204 {
		h.t.Fatalf("credentials: %d %s", r.Code, r.Body)
	}
}

func onboardBody(name, argo string) map[string]any {
	return map[string]any{
		"name": name, "env": "prod", "provider": "test", "labels": map[string]string{"env": "prod"},
		"argocd_instance": argo,
		"argocd_endpoint": map[string]any{"server": "https://10.0.0.10:6443"},
		"auth":            map[string]any{"strategy": "serviceaccount-token"},
		"access":          map[string]any{"kubeconfig": "U0VOVElORUwtS1VCRUNPTkZJRw=="}, // "SENTINEL-KUBECONFIG"
	}
}
