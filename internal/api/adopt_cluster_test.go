package api_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

const ownerServer = "https://10.0.0.11:6443"

// ownerToken is the login in a record that runtime-manager did not make. It
// must stay in ArgoCD as it is, and never show up anywhere else.
const ownerToken = "SENTINEL-OWNER-TOKEN"

// owned is a record that someone else registered in ArgoCD.
func owned(name, server string, labels map[string]string) argoapi.Cluster {
	c := rec(name, server)
	c.Labels = labels
	c.Config.BearerToken = ownerToken
	return c
}

func (h *harness) adopt(name string, body map[string]any) resp {
	h.t.Helper()
	return h.do("POST", "/v1/clusters/"+name+":adopt", body)
}

// count runs a SELECT count(*).
func (h *harness) count(sql string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.store.Pool().QueryRow(h.t.Context(), sql, args...).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// events lists the event types of a cluster, oldest first.
func (h *harness) events(cluster string) []string {
	h.t.Helper()
	rows, err := h.store.Pool().Query(h.t.Context(), `SELECT type FROM events WHERE subject_kind = 'cluster' AND subject_key = $1 ORDER BY seq`, cluster)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// noClusterWrite fails when anything but a read of cluster records was sent.
func (h *harness) noClusterWrite() {
	h.t.Helper()
	for _, c := range h.argo.ClusterCalls() {
		if !strings.HasPrefix(c, "GET ") {
			h.t.Errorf("a cluster record write was sent: %s", c)
		}
	}
}

// recordKept fails unless name still has exactly one record, the one at
// server with the owner's login.
func (h *harness) recordKept(name, server string) {
	h.t.Helper()
	recs := h.argo.ClustersNamed(name)
	if len(recs) != 1 || recs[0].Server != server || recs[0].Config.BearerToken != ownerToken {
		h.t.Errorf("the owner's record of %s changed: %d records", name, len(recs))
	}
}

// nothingStored fails when a cluster row or audit row of name exists.
func (h *harness) nothingStored(name string) {
	h.t.Helper()
	if n := h.count(`SELECT count(*) FROM clusters WHERE name = $1`, name); n != 0 {
		h.t.Errorf("%d cluster rows of %s, want 0", n, name)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE object_kind = 'cluster' AND object_key = $1`, name); n != 0 {
		h.t.Errorf("%d audit rows of %s, want 0", n, name)
	}
}

func wantError(t *testing.T, r resp, code int, parts ...string) {
	t.Helper()
	if r.Code != code {
		t.Fatalf("%d %s, want %d", r.Code, r.Body, code)
	}
	for _, p := range parts {
		if !strings.Contains(r.Body.String(), p) {
			t.Errorf("%s does not say %q", r.Body, p)
		}
	}
}

func labelsOf(m map[string]any) map[string]string {
	out := map[string]string{}
	l, _ := m["labels"].(map[string]any)
	for k, v := range l {
		out[k], _ = v.(string)
	}
	return out
}

func TestAdoptCluster(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.do("POST", "/v1/addons", map[string]any{"name": "auto", "target_namespace": "auto", "install_selector": "env=prod"})
	if r := h.do("POST", "/v1/addons/auto/versions", map[string]any{"version": "1", "status": "default",
		"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": "auto", "target_revision": "1"}}); r.Code != 201 {
		t.Fatalf("version: %d %s", r.Code, r.Body)
	}
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod", "provider": "bare-metal"}))

	r := h.adopt("c1", map[string]any{"argocd_instance": "a1"})
	if r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	m := r.json(t)
	if m["origin"] != "adopted" || m["state"] != "READY" || m["auth_strategy"] != "external" || m["inventory"] != "builtin" ||
		m["env"] != "prod" || m["provider"] != "bare-metal" || m["k8s_version"] != "1.30" {
		t.Errorf("cluster = %v", m)
	}
	if s := m["argocd_endpoint"].(map[string]any)["server"]; s != ownerServer {
		t.Errorf("server = %v, want the record's", s)
	}
	if got := h.do("GET", "/v1/clusters/c1", nil); etag(got) == "" || etag(got) != etag(r) {
		t.Errorf("ETag of adopt %q, of get %q", etag(r), etag(got))
	}
	h.noClusterWrite()
	h.recordKept("c1", ownerServer)
	p, ok := h.argo.Projects()["addons-c1"]
	if !ok || len(p.Spec.Destinations) != 1 || p.Spec.Destinations[0].Name != "c1" ||
		!reflect.DeepEqual(p.Spec.SourceRepos, []string{"https://charts.example.com"}) {
		t.Errorf("project = %+v", p)
	}
	if n := h.count(`SELECT count(*) FROM instances WHERE cluster = 'c1'`); n != 0 || len(h.argo.Apps()) != 0 {
		t.Errorf("%d instances, %d Applications, want none: adopt installs nothing", n, len(h.argo.Apps()))
	}
	if ev := h.events("c1"); !reflect.DeepEqual(ev, []string{"cluster.adopted"}) {
		t.Errorf("events = %v", ev)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE action = 'adopt' AND object_kind = 'cluster' AND object_key = 'c1' AND actor = 'token:admin'`); n != 1 {
		t.Errorf("adopt audit rows = %d, want 1", n)
	}
	var auth, access string
	if err := h.store.Pool().QueryRow(t.Context(), `SELECT auth_config::text, access_config::text FROM clusters WHERE name = 'c1'`).Scan(&auth, &access); err != nil || auth != "{}" || access != "{}" {
		t.Errorf("auth_config %s access_config %s err %v, want empty", auth, access, err)
	}
	for what, s := range map[string]string{"answer": r.Body.String(), "log": h.logs.String(), "audit": h.do("GET", "/v1/audit", nil).Body.String()} {
		if strings.Contains(s, ownerToken) {
			t.Errorf("the %s holds the record's login", what)
		}
	}
}

func TestAdoptClusterLabelsFromRecord(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod", "region": "a"}))
	h.argo.PutCluster(owned("c2", "https://10.0.0.12:6443", map[string]string{"region": "a"}))
	h.argo.PutCluster(owned("c3", "https://10.0.0.13:6443", map[string]string{"env": "prod", "provider": "x"}))

	r := h.adopt("c1", map[string]any{"argocd_instance": "a1", "labels": map[string]string{"region": "b", "tier": "x"}})
	if r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	m := r.json(t)
	if want := map[string]string{"env": "prod", "region": "b", "tier": "x"}; m["env"] != "prod" || m["provider"] != "" || !reflect.DeepEqual(labelsOf(m), want) {
		t.Errorf("cluster = %v, want env prod, no provider and labels %v", m, want)
	}

	wantError(t, h.adopt("c2", map[string]any{"argocd_instance": "a1"}), 422, "env")
	h.nothingStored("c2")

	r = h.adopt("c3", map[string]any{"argocd_instance": "a1", "env": "stg", "provider": "y"})
	if m := r.json(t); r.Code != 201 || m["env"] != "stg" || m["provider"] != "y" {
		t.Errorf("the request's env and provider must win: %d %v", r.Code, m)
	}
}

func TestAdoptClusterInvalidLabels422(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	h.argo.PutCluster(owned("c2", "https://10.0.0.12:6443", map[string]string{"env": "prod", "SENTINEL-KEY": "SENTINEL VALUE"}))
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1", "labels": map[string]string{"team": "not valid"}}), 422, "team")
	// A bad label of the record is refused too, but its text is not shown.
	r := h.adopt("c2", map[string]any{"argocd_instance": "a1"})
	wantError(t, r, 422, "record")
	if strings.Contains(r.Body.String()+h.logs.String(), "SENTINEL") {
		t.Errorf("a label of the record is in the error or the log: %s", r.Body)
	}
	h.nothingStored("c1")
	h.nothingStored("c2")
}

func TestAdoptClusterDryRun(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod", "region": "a"}))
	body := map[string]any{"argocd_instance": "a1", "labels": map[string]string{"region": "b"}}
	dry := func() map[string]any {
		t.Helper()
		r := h.do("POST", "/v1/clusters/c1:adopt?dry_run=true", body)
		if r.Code != 200 || strings.Contains(r.Body.String(), ownerToken) {
			t.Fatalf("dry run: %d %s", r.Code, r.Body)
		}
		return r.json(t)
	}
	m := dry()
	record, _ := m["record"].(map[string]any)
	if record["name"] != "c1" || record["server"] != ownerServer || record["adoptable"] != true {
		t.Errorf("record = %v", record)
	}
	if m["env"] != "prod" || m["provider"] != "" || !reflect.DeepEqual(labelsOf(m), map[string]string{"env": "prod", "region": "b"}) ||
		m["project"] != "addons-c1" || m["project_exists"] != false || len(m["apps_in_project"].([]any)) != 0 {
		t.Errorf("plan = %v", m)
	}
	if len(h.argo.Projects()) != 0 {
		t.Errorf("the dry run made a project")
	}

	// A project that is ours, with an Application already in it.
	p := argoapi.AppProject{Metadata: argoapi.ObjectMeta{Name: "addons-c1", Labels: map[string]string{"runtime-manager.io/managed-by": "runtime-manager"}}}
	h.putProject(p)
	for name, project := range map[string]string{"zz": "addons-c1", "aa": "addons-c1", "other": "default"} {
		h.argo.PutApp(argoapi.Application{Metadata: argoapi.ObjectMeta{Name: name}, Spec: argoapi.ApplicationSpec{Project: project}})
	}
	m = dry()
	if m["project_exists"] != true || !reflect.DeepEqual(m["apps_in_project"], []any{"aa", "zz"}) {
		t.Errorf("plan = %v, want the project and its 2 Applications", m)
	}
	if got := h.argo.Projects()["addons-c1"]; !reflect.DeepEqual(got, p) {
		t.Errorf("the dry run changed the project: %+v", got)
	}
	h.nothingStored("c1")
	if ev := h.events("c1"); len(ev) != 0 {
		t.Errorf("events = %v", ev)
	}
	h.noClusterWrite()

	// The dry run refuses what the real call refuses.
	for path, code := range map[string]int{"c1:adopt?dry_run=maybe": 400, "nope:adopt?dry_run=true": 404} {
		if r := h.do("POST", "/v1/clusters/"+path, body); r.Code != code {
			t.Errorf("%s: %d %s, want %d", path, r.Code, r.Body, code)
		}
	}
	// dry_run=false is the real call.
	if r := h.do("POST", "/v1/clusters/c1:adopt?dry_run=false", body); r.Code != 201 {
		t.Errorf("dry_run=false: %d %s", r.Code, r.Body)
	}
}

// argoClient talks to ArgoCD instance a1 directly, not through the API.
func (h *harness) argoClient() *argocd.Client {
	h.t.Helper()
	inst, err := h.rdeps.Registry.Get(h.t.Context(), "a1")
	if err != nil {
		h.t.Fatal(err)
	}
	return h.rdeps.NewArgoCD(inst)
}

// putProject stores a project as if someone made it in ArgoCD.
func (h *harness) putProject(p argoapi.AppProject) {
	h.t.Helper()
	if _, err := h.argoClient().UpsertProject(h.t.Context(), p); err != nil {
		h.t.Fatal(err)
	}
}

func TestAdoptClusterIdempotent(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.seedArgoCD("a2")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod", "region": "a"}))
	first := h.adopt("c1", map[string]any{"argocd_instance": "a1", "provider": "p", "labels": map[string]string{"tier": "x"}})
	if first.Code != 201 {
		t.Fatalf("adopt: %d %s", first.Code, first.Body)
	}
	// The record changes after the adopt: labels were copied once, and a
	// repeat does not even ask ArgoCD.
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "other"}))
	cluster, get, post := len(h.argo.ClusterCalls()), h.argo.Calls("GET /api/v1/projects/addons-c1"), h.argo.Calls("POST /api/v1/projects")
	audits := h.count(`SELECT count(*) FROM audit_log`)
	for _, body := range []map[string]any{
		{"argocd_instance": "a1"},
		{"argocd_instance": "a1", "provider": "p", "labels": map[string]string{"tier": "x"}},
		{"argocd_instance": "a1", "env": "prod", "labels": map[string]string{"region": "a"}},
	} {
		r := h.adopt("c1", body)
		if r.Code != 200 || r.Body.String() != first.Body.String() || etag(r) != etag(first) {
			t.Errorf("repeat %v: %d %s, want 200 and the same cluster", body, r.Code, r.Body)
		}
	}
	for _, body := range []map[string]any{
		{"argocd_instance": "a2"},
		{"argocd_instance": "a1", "env": "stg"},
		{"argocd_instance": "a1", "provider": "q"},
		{"argocd_instance": "a1", "labels": map[string]string{"tier": "y"}},
		{"argocd_instance": "a1", "labels": map[string]string{"new": ""}},
	} {
		if r := h.adopt("c1", body); r.Code != 409 {
			t.Errorf("other spec %v: %d %s, want 409", body, r.Code, r.Body)
		}
	}
	if len(h.argo.ClusterCalls()) != cluster || h.argo.Calls("GET /api/v1/projects/addons-c1") != get || h.argo.Calls("POST /api/v1/projects") != post {
		t.Error("a repeat called ArgoCD")
	}
	if n := h.count(`SELECT count(*) FROM audit_log`); n != audits {
		t.Errorf("a repeat wrote %d audit rows", n-audits)
	}
	if ev := h.events("c1"); len(ev) != 1 {
		t.Errorf("events = %v, want one", ev)
	}
}

func TestAdoptClusterNotFound(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1", "env": "prod"}), 404, "c1")
	h.nothingStored("c1")
}

func TestAdoptClusterBadRequest(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("Bad_Name", ownerServer, nil))
	h.argo.PutCluster(owned("c1", "https://10.0.0.12:6443", nil))
	wantError(t, h.adopt("Bad_Name", map[string]any{"argocd_instance": "a1", "env": "prod"}), 422, "DNS label")
	wantError(t, h.adopt("c1", map[string]any{"env": "prod"}), 422, "argocd_instance")
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "nope", "env": "prod"}), 422, "nope")
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1", "server": "https://10.0.0.1"}), 400, "server")
	h.nothingStored("c1")
}

func TestAdoptClusterDuplicateName(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, nil))
	h.argo.PutCluster(owned("c1", "https://10.0.0.12:6443", nil))
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1", "env": "prod"}), 409, "2 records named c1")
	h.nothingStored("c1")
}

func TestAdoptClusterServerTaken(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.putRow("other", "a1", ownerServer, store.ClusterReady)
	h.argo.PutCluster(owned("c1", ownerServer, nil))
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1", "env": "prod"}), 409, "other", ownerServer)
	h.nothingStored("c1")
}

func TestAdoptClusterInactiveInstance409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	h.do("PATCH", "/v1/argocd-instances/a1", map[string]any{"status": "draining"}, "If-Match", etag(h.do("GET", "/v1/argocd-instances/a1", nil)))
	for _, q := range []string{"", "?dry_run=true"} {
		wantError(t, h.do("POST", "/v1/clusters/c1:adopt"+q, map[string]any{"argocd_instance": "a1"}), 409, "draining")
	}
	h.nothingStored("c1")
}

func TestAdoptClusterNeedsAdmin(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	for token, code := range map[string]int{"": 401, "viewer-token": 403, "ops-token": 403} {
		for _, q := range []string{"", "?dry_run=true"} {
			if r := h.as(token, "POST", "/v1/clusters/c1:adopt"+q, map[string]any{"argocd_instance": "a1"}); r.Code != code {
				t.Errorf("%q%s: %d, want %d", token, q, r.Code, code)
			}
		}
	}
	h.nothingStored("c1")
}

func TestOnboardAdoptedName409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	b := onboardBody("c1", "a1")
	b["argocd_endpoint"] = map[string]any{"server": ownerServer}
	for _, st := range []string{store.ClusterReady, store.ClusterOffboarding} {
		h.setState("c1", st)
		wantError(t, h.do("POST", "/v1/clusters", b), 409, "adopted")
	}
	h.noClusterWrite()
	h.recordKept("c1", ownerServer)
	if m := h.do("GET", "/v1/clusters/c1", nil).json(t); m["origin"] != "adopted" {
		t.Errorf("cluster = %v", m)
	}
}

func (h *harness) setState(name, state string) {
	h.t.Helper()
	if err := h.store.InTx(h.t.Context(), func(tx *store.Tx) error {
		_, err := tx.SetClusterState(name, state)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

func TestAdoptOnboardedName409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.seedArgoCD("a2")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	h.putRow("c1", "a1", ownerServer, store.ClusterOnboarding)
	for _, c := range [][2]string{{store.ClusterOnboarding, "onboarding of cluster c1"}, {store.ClusterReady, "onboarded"}, {store.ClusterOffboarding, "OFFBOARDED"}} {
		h.setState("c1", c[0])
		wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 409, c[1])
	}
	if m := h.do("GET", "/v1/clusters/c1", nil).json(t); m["origin"] != "onboarded" || m["state"] != "OFFBOARDING" {
		t.Errorf("cluster = %v", m)
	}
	// OFFBOARDED frees the name: the next adopt sets the origin.
	h.setState("c1", store.ClusterOffboarded)
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 || r.json(t)["origin"] != "adopted" {
		t.Errorf("adopt of an offboarded name: %d %s", r.Code, r.Body)
	}
	h.setState("c1", store.ClusterOffboarding)
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 409, "OFFBOARDING")
	h.setState("c1", store.ClusterOnboarding)
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a2"}), 409, "a1")
}

func TestAdoptForeignProject409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	p := argoapi.AppProject{Metadata: argoapi.ObjectMeta{Name: "addons-c1", Labels: map[string]string{"team": "x"}},
		Spec: argoapi.AppProjectSpec{Description: "someone else's", SourceRepos: []string{"*"}}}
	h.putProject(p)
	for _, q := range []string{"?dry_run=true", ""} {
		wantError(t, h.do("POST", "/v1/clusters/c1:adopt"+q, map[string]any{"argocd_instance": "a1"}), 409, "addons-c1")
	}
	h.nothingStored("c1")
	if got := h.argo.Projects()["addons-c1"]; !reflect.DeepEqual(got, p) {
		t.Errorf("project = %+v, want it unchanged", got)
	}
}

// A project lookup that failed is not a missing project.
func TestAdoptProjectLookupFails502(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	for _, code := range []int{403, 503} {
		h.argo.FailNext("GET /api/v1/projects/", code)
		wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 502, "project")
	}
	h.nothingStored("c1")
	if len(h.argo.Projects()) != 0 {
		t.Error("a project was made")
	}
}

// halfAdopt leaves c1 ONBOARDING with origin adopted.
func halfAdopt(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	h.argo.FailNext("POST /api/v1/projects", 500)
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 502, "project")
	if m := h.do("GET", "/v1/clusters/c1", nil).json(t); m["state"] != "ONBOARDING" || m["origin"] != "adopted" {
		t.Fatalf("after the failure: %v", m)
	}
	return h
}

func TestAdoptResumesOnboarding(t *testing.T) {
	h := halfAdopt(t)
	if r := h.do("POST", "/v1/clusters/c1:adopt?dry_run=true", map[string]any{"argocd_instance": "a1"}); r.Code != 200 || r.json(t)["project"] != "addons-c1" {
		t.Errorf("dry run over a half-done adopt: %d %s", r.Code, r.Body)
	}
	r := h.adopt("c1", map[string]any{"argocd_instance": "a1"})
	if r.Code != 201 || r.json(t)["state"] != "READY" {
		t.Fatalf("second call: %d %s", r.Code, r.Body)
	}
	if ev := h.events("c1"); !reflect.DeepEqual(ev, []string{"cluster.adopted"}) {
		t.Errorf("events = %v", ev)
	}
	h.noClusterWrite()
	h.recordKept("c1", ownerServer)
}

func TestOnboardOverHalfAdopted409(t *testing.T) {
	h := halfAdopt(t)
	b := onboardBody("c1", "a1")
	b["argocd_endpoint"] = map[string]any{"server": ownerServer}
	for i := 0; i < 2; i++ {
		wantError(t, h.do("POST", "/v1/clusters", b), 409, "adopt of cluster c1", ":adopt")
	}
	h.noClusterWrite()
	h.recordKept("c1", ownerServer)
	if m := h.do("GET", "/v1/clusters/c1", nil).json(t); m["state"] != "ONBOARDING" || m["origin"] != "adopted" {
		t.Errorf("cluster = %v", m)
	}
}

func TestOnboardSameServerForeignRecord409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", argoServer, nil))
	for i := 0; i < 2; i++ {
		wantError(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")), 409, ":adopt", argoServer)
		h.nothingStored("c1")
	}
	h.noClusterWrite()
	h.recordKept("c1", argoServer)
	if len(h.argo.Projects()) != 0 {
		t.Error("a project was made")
	}
}

// When the records cannot be read, onboarding does not know whose they are:
// it stops before it writes the row.
func TestOnboardRecordLookupFails502(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.FailNext("GET /api/v1/clusters", 503)
	wantError(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")), 502, "cluster record")
	h.nothingStored("c1")
	h.noClusterWrite()
}

// The other side: the record of a half-done onboard is ours, and a retry
// replaces the login in it.
func TestOnboardRetrySameServerUpserts(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.FailNext("/api/v1/projects", 500) // after the record was created
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 502 {
		t.Fatalf("first: %d %s", r.Code, r.Body)
	}
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("retry: %d %s", r.Code, r.Body)
	}
	if h.argo.ClusterCalls()[len(h.argo.ClusterCalls())-2] != "POST /api/v1/clusters?upsert=true" {
		t.Errorf("calls = %v, want an upsert on the retry", h.argo.ClusterCalls())
	}
}

// A record that someone makes while an onboard runs is refused by the push.
// The refused call must not count as proof later: the next call is refused too.
func TestOnboardRecordMadeDuringCall409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	*h.beforeLogin = func() { h.argo.PutCluster(owned("c1", argoServer, nil)) }
	for i := 0; i < 3; i++ {
		wantError(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")), 409, ":adopt")
	}
	h.noClusterWrite()
	h.recordKept("c1", argoServer)
}

// An attempt that never made a record proves nothing. When someone registers
// the cluster after it, the retry is refused.
func TestOnboardFailedAttemptIsNoProof(t *testing.T) {
	for name, first := range map[string]func(h *harness, b map[string]any){
		"login failed": func(h *harness, b map[string]any) {
			b["auth"] = map[string]any{"strategy": testMaterialStrategy} // no material
			wantError(h.t, h.do("POST", "/v1/clusters", b), 422, "material")
		},
		"ArgoCD refused the server": func(h *harness, b map[string]any) {
			h.argo.RejectServer(argoServer)
			wantError(h.t, h.do("POST", "/v1/clusters", b), 502, "server version")
			h.argo.AcceptServer(argoServer)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			first(h, onboardBody("c1", "a1"))
			h.argo.PutCluster(owned("c1", argoServer, nil))
			wantError(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")), 409, ":adopt")
			h.recordKept("c1", argoServer)
		})
	}
}

// Every path that builds a login says that the cluster is adopted.
func TestAdoptedClusterLoginErrors(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/v1/clusters/c1:rotate-token", map[string]any{}},
		{"PUT", "/v1/clusters/c1/argocd-auth", map[string]any{}},
		{"PUT", "/v1/clusters/c1/argocd-auth", map[string]any{"config": map[string]any{"a": "b"}}},
		{"PATCH", "/v1/clusters/c1/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{}}},
	} {
		r := h.do(c.method, c.path, c.body, "If-Match", etag(h.do("GET", "/v1/clusters/c1", nil)))
		if r.Code != 409 || !strings.Contains(r.Body.String(), "adopted") {
			t.Errorf("%s %s: %d %s, want 409 that says adopted", c.method, c.path, r.Code, r.Body)
		}
	}
	h.noClusterWrite()
	h.recordKept("c1", ownerServer)
}

func TestListClustersOriginQuery(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.putRow("on", "a1", "https://10.0.0.1:6443", store.ClusterReady)
	h.argo.PutCluster(owned("ad", ownerServer, map[string]string{"env": "prod"}))
	if r := h.adopt("ad", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	for q, want := range map[string][]string{"": {"ad", "on"}, "?origin=adopted": {"ad"}, "?origin=onboarded": {"on"}} {
		var got []string
		for _, it := range h.do("GET", "/v1/clusters"+q, nil).json(t)["items"].([]any) {
			got = append(got, it.(map[string]any)["name"].(string))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", q, got, want)
		}
	}
	if r := h.do("GET", "/v1/clusters?origin=other", nil); r.Code != 400 {
		t.Errorf("origin=other: %d, want 400", r.Code)
	}
}
