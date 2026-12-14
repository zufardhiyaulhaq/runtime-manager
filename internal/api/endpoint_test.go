package api_test

import (
	"context"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

func appNamed(name, cluster string) argoapi.Application {
	a := argoapi.Application{}
	a.Metadata.Name = name
	a.Spec.Destination.Name = cluster
	return a
}

const (
	newServer = "https://10.0.0.11:6443"
	caOne     = "Q0EtMQ==" // "CA-1"
	caTwo     = "Q0EtMg==" // "CA-2"
)

// endpointCluster onboards c1 with the test-material strategy at argoServer.
func endpointCluster(t *testing.T, h *harness, name string) resp {
	t.Helper()
	h.seedArgoCD("a1")
	return endpointClusterAt(t, h, name, argoServer)
}

func endpointClusterAt(t *testing.T, h *harness, name, server string) resp {
	t.Helper()
	body := map[string]any{
		"name": name, "argocd_instance": "a1",
		"argocd_endpoint": map[string]any{"server": server, "ca_data": caOne},
		"auth":            map[string]any{"strategy": testMaterialStrategy, "material": map[string]any{"token": "tok"}},
	}
	r := h.do("POST", "/v1/clusters", body)
	if r.Code != 201 {
		t.Fatalf("onboard %s: %d %s", name, r.Code, r.Body)
	}
	return r
}

func (h *harness) patchEndpoint(name string, ep map[string]any, cur resp) resp {
	h.t.Helper()
	body := map[string]any{"argocd_endpoint": ep, "material": map[string]any{"token": "tok"}}
	return h.do("PATCH", "/v1/clusters/"+name+"/argocd-endpoint", body, "If-Match", etag(cur))
}

func (h *harness) upserts() int {
	n := 0
	for _, c := range h.argo.ClusterCalls() {
		if strings.HasPrefix(c, "POST ") {
			n++
		}
	}
	return n
}

func opOf(t *testing.T, r resp) map[string]any {
	t.Helper()
	op, _ := r.json(t)["operation"].(map[string]any)
	if op == nil {
		t.Fatalf("no operation in %s", r.Body)
	}
	return op
}

func TestEndpointSameServerNewCA(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	before := h.upserts()
	r := h.patchEndpoint("c1", map[string]any{"ca_data": caTwo}, cur)
	if r.Code != 200 || etag(r) == etag(cur) {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	if h.upserts()-before != 1 {
		t.Errorf("calls = %v", h.argo.ClusterCalls())
	}
	got := h.argo.ClustersNamed("c1")
	if len(got) != 1 || got[0].Server != argoServer || string(got[0].Config.TLSClientConfig.CAData) != "CA-2" {
		t.Fatalf("argocd = %+v", got)
	}
	c := r.json(t)["cluster"].(map[string]any)["argocd_endpoint"].(map[string]any)
	if c["ca_data"] != caTwo || c["server"] != argoServer {
		t.Errorf("cluster endpoint = %v", c)
	}
	op := opOf(t, r)
	if op["state"] != "SUCCEEDED" || op["kind"] != "update-endpoint" {
		t.Errorf("op = %v", op)
	}
	p := op["params"].(map[string]any)
	if p["from"].(map[string]any)["ca_data"] != caOne || p["to"].(map[string]any)["ca_data"] != caTwo {
		t.Errorf("params = %v", p)
	}
	if now := h.do("GET", "/v1/clusters/c1", nil); etag(now) != etag(r) {
		t.Errorf("etag %q vs %q", etag(now), etag(r))
	}
	if a := h.tableText(t, "audit_log"); !strings.Contains(a, "update-endpoint") {
		t.Errorf("audit = %s", a)
	}
}

func TestEndpointNewServer(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.argo.PutApp(appNamed("app1", "c1"))
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
	if r.Code != 200 {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	got := h.argo.ClustersNamed("c1")
	if len(got) != 1 || got[0].Server != newServer {
		t.Fatalf("argocd = %+v", got)
	}
	// Fields not named keep their value.
	if string(got[0].Config.TLSClientConfig.CAData) != "CA-1" {
		t.Errorf("ca = %q", got[0].Config.TLSClientConfig.CAData)
	}
	if apps := h.argo.Apps(); len(apps) != 1 || len(h.argo.Deletes()) != 0 {
		t.Errorf("apps = %v deletes = %v", apps, h.argo.Deletes())
	}
	if op := opOf(t, r); op["state"] != "SUCCEEDED" {
		t.Errorf("op = %v", op)
	}
	if c := h.do("GET", "/v1/clusters/c1", nil).json(t)["argocd_endpoint"].(map[string]any); c["server"] != newServer {
		t.Errorf("row = %v", c)
	}
}

func TestEndpointBadServerChangesNothing(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.argo.RejectServer(newServer)
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
	if r.Code != 502 {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	id, _ := r.json(t)["operation_id"].(string)
	if id == "" {
		t.Fatalf("no operation_id: %s", r.Body)
	}
	op := h.do("GET", "/v1/operations/"+id, nil).json(t)
	if op["state"] != "FAILED" || !strings.Contains(op["message"].(string), "version") {
		t.Errorf("op = %v", op)
	}
	got := h.argo.ClustersNamed("c1")
	if len(got) != 1 || got[0].Server != argoServer || string(got[0].Config.TLSClientConfig.CAData) != "CA-1" || got[0].Config.BearerToken != "tok" {
		t.Errorf("argocd = %+v", got)
	}
	now := h.do("GET", "/v1/clusters/c1", nil)
	if etag(now) != etag(cur) || now.json(t)["argocd_endpoint"].(map[string]any)["server"] != argoServer {
		t.Errorf("row changed: %s", now.Body)
	}
}

// The server has an ArgoCD record of a cluster that runtime-manager does not
// know. Only ArgoCD shows it, so the Operation is there already.
func TestEndpointServerTaken409(t *testing.T) {
	h := newHarness(t)
	c1 := endpointCluster(t, h, "c1")
	h.argo.PutCluster(owned("c2", newServer, nil))
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, c1)
	if r.Code != 409 || !strings.Contains(r.Body.String(), "c2") {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	if id, _ := r.json(t)["operation_id"].(string); id == "" {
		t.Errorf("no operation_id: %s", r.Body)
	} else if op := h.do("GET", "/v1/operations/"+id, nil).json(t); op["state"] != "FAILED" {
		t.Errorf("op = %v", op)
	}
	if g := h.argo.ClustersNamed("c1"); len(g) != 1 || g[0].Server != argoServer {
		t.Errorf("c1 = %+v", g)
	}
	if g := h.argo.ClustersNamed("c2"); len(g) != 1 || g[0].Server != newServer {
		t.Errorf("c2 = %+v", g)
	}
	if now := h.do("GET", "/v1/clusters/c1", nil); etag(now) != etag(c1) {
		t.Errorf("row changed")
	}
}

func TestEndpointOldRecordLeftThenCleaned(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.argo.FailClusterDelete(argoServer)
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
	if r.Code != 502 {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	id, _ := r.json(t)["operation_id"].(string)
	op := h.do("GET", "/v1/operations/"+id, nil).json(t)
	msg, _ := op["message"].(string)
	if op["state"] != "FAILED" || !strings.Contains(msg, argoServer) || !strings.Contains(msg, "duplicate name") {
		t.Errorf("op = %v", op)
	}
	if g := h.argo.ClustersNamed("c1"); len(g) != 2 {
		t.Fatalf("argocd = %+v", g)
	}
	row := h.do("GET", "/v1/clusters/c1", nil)
	j := row.json(t)
	if j["argocd_endpoint"].(map[string]any)["server"] != newServer || j["last_error"] != msg {
		t.Errorf("row = %s", row.Body)
	}
	// The same PATCH, with no field named, finishes the cleanup.
	r = h.patchEndpoint("c1", map[string]any{}, row)
	if r.Code != 200 {
		t.Fatalf("retry: %d %s", r.Code, r.Body)
	}
	if g := h.argo.ClustersNamed("c1"); len(g) != 1 || g[0].Server != newServer {
		t.Errorf("argocd = %+v", g)
	}
	if lr := r.json(t)["cluster"].(map[string]any)["last_error"]; lr != "" {
		t.Errorf("last_error = %v", lr)
	}
	if op := opOf(t, r); op["state"] != "SUCCEEDED" {
		t.Errorf("op = %v", op)
	}
}

func TestEndpointNotReady409(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	if _, err := h.store.Pool().Exec(t.Context(), `UPDATE clusters SET state = 'ONBOARDING' WHERE name = 'c1'`); err != nil {
		t.Fatal(err)
	}
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
	if r.Code != 409 {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	if g := h.argo.ClustersNamed("c1"); len(g) != 1 || g[0].Server != argoServer {
		t.Errorf("argocd = %+v", g)
	}
}

func TestEndpointMaterialNeverStored(t *testing.T) {
	const sentinel = "SENTINEL-TOKEN"
	h := newHarness(t)
	h.seedArgoCD("a1")
	body := providedTokenBody("c1", map[string]any{"strategy": "provided-token", "material": map[string]any{"token": "first"}})
	body["argocd_endpoint"] = map[string]any{"server": argoServer}
	cur := h.do("POST", "/v1/clusters", body)
	if cur.Code != 201 {
		t.Fatalf("onboard: %d %s", cur.Code, cur.Body)
	}
	r := h.do("PATCH", "/v1/clusters/c1/argocd-endpoint",
		map[string]any{"argocd_endpoint": map[string]any{"server": newServer}, "material": map[string]any{"token": sentinel}}, "If-Match", etag(cur))
	if r.Code != 200 {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	if g := h.argo.ClustersNamed("c1"); len(g) != 1 || g[0].Config.BearerToken != sentinel {
		t.Fatalf("material did not reach ArgoCD: %+v", g)
	}
	bodies := []string{r.Body.String(), h.logs.String()}
	for _, path := range []string{"/v1/clusters/c1", "/v1/operations", "/v1/audit"} {
		bodies = append(bodies, h.do("GET", path, nil).Body.String())
	}
	for _, tbl := range []string{"clusters", "operations", "audit_log"} {
		bodies = append(bodies, h.tableText(t, tbl))
	}
	for i, b := range bodies {
		if strings.Contains(b, sentinel) {
			t.Errorf("place %d holds the material", i)
		}
	}
}

func TestEndpointStaleETag412(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	if r := h.patchEndpoint("c1", map[string]any{"ca_data": caTwo}, cur); r.Code != 200 {
		t.Fatalf("first: %d %s", r.Code, r.Body)
	}
	if r := h.patchEndpoint("c1", map[string]any{"ca_data": caOne}, cur); r.Code != 412 {
		t.Errorf("stale: %d %s", r.Code, r.Body)
	}
	if r := h.do("PATCH", "/v1/clusters/c1/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{}}); r.Code != 428 {
		t.Errorf("no If-Match: %d", r.Code)
	}
	if r := h.as("ops-token", "PATCH", "/v1/clusters/c1/argocd-endpoint", map[string]any{}, "If-Match", etag(cur)); r.Code != 403 {
		t.Errorf("operator: %d", r.Code)
	}
}

// TestEndpointRowSaveFails: ArgoCD took the new record, but the cluster row
// cannot be updated. The caller must learn that, with the Operation id, and
// the Operation must not stay RUNNING.
func TestEndpointRowSaveFails(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	ctx := t.Context()
	for _, q := range []string{
		`CREATE FUNCTION rm_block_cluster_update() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'blocked by test'; END $$ LANGUAGE plpgsql`,
		`CREATE TRIGGER rm_block BEFORE UPDATE OF argocd_endpoint ON clusters FOR EACH ROW EXECUTE FUNCTION rm_block_cluster_update()`,
	} {
		if _, err := h.store.Pool().Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
	if r.Code != 502 || r.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("patch: %d %s", r.Code, r.Body)
	}
	j := r.json(t)
	id, _ := j["operation_id"].(string)
	if id == "" || !strings.Contains(j["detail"].(string), "new endpoint is live") || !strings.Contains(j["detail"].(string), "row was not updated") {
		t.Fatalf("problem = %s", r.Body)
	}
	op := h.do("GET", "/v1/operations/"+id, nil).json(t)
	if op["state"] != "FAILED" || !strings.Contains(op["message"].(string), "new endpoint is live") {
		t.Errorf("op = %v", op)
	}
	if g := h.argo.ClustersNamed("c1"); len(g) != 1 || g[0].Server != newServer {
		t.Errorf("argocd = %+v", g)
	}

	// The 409 for another cluster names the call that ends this state. The repair of
	// the list alone would leave 2 records.
	wantError(t, h.do("POST", "/v1/clusters", onboardOn("c2", "a1", newServer)), 409, usedBy(newServer, "c1", "a1")+reservedHint)
	if _, err := h.store.Pool().Exec(ctx, `DROP TRIGGER rm_block ON clusters`); err != nil {
		t.Fatal(err)
	}
	if r := h.patchEndpoint("c1", map[string]any{}, h.do("GET", "/v1/clusters/c1", nil)); r.Code != 200 {
		t.Fatalf("empty patch: %d %s", r.Code, r.Body)
	}
	if g := h.argo.ClustersNamed("c1"); len(g) != 1 || g[0].Server != argoServer {
		t.Errorf("argocd after the empty patch = %+v", g)
	}
	if r := h.do("POST", "/v1/clusters", onboardOn("c2", "a1", newServer)); r.Code != 201 {
		t.Errorf("onboard c2: %d %s", r.Code, r.Body)
	}
}

// offboardDuringLogin is materialStrategy, and an offboard starts while it runs.
type offboardDuringLogin struct {
	materialStrategy
	start func()
}

func (s offboardDuringLogin) Login(ctx context.Context, in adapter.LoginInput) (argoapi.ClusterConfig, error) {
	s.start()
	return s.materialStrategy.Login(ctx, in)
}

// The cluster lock is lost when its database connection dies. An offboard can
// then start in the middle of a move: the move must not make a record that the
// offboard does not see.
func TestMoveStopsWhenOffboardStarted(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	n := h.upserts()
	h.rdeps.Login.Strategies[testMaterialStrategy] = offboardDuringLogin{start: func() { h.setState("c1", store.ClusterOffboarding) }}
	r := h.patchEndpoint("c1", map[string]any{"server": newServer}, cur)
	if r.Code < 500 {
		t.Errorf("move: %d %s", r.Code, r.Body)
	}
	if got := h.upserts(); got != n {
		t.Errorf("the move sent %d creates to ArgoCD, want none", got-n)
	}
	h.wantRecordServers(argoServer)
}
