package argocd_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

var ctx = context.Background()

func client(t *testing.T, token string) (*argocd.Client, *argocdfake.Server) {
	t.Helper()
	f := argocdfake.New("fake-token")
	t.Cleanup(f.Close)
	return argocd.New(adapter.ArgoCDInstance{Name: "a1", URL: f.URL(), Namespace: "argocd", Token: token}, http.DefaultClient), f
}

func app() api.Application {
	return api.Application{
		Metadata: api.ObjectMeta{Name: "c1-x", Namespace: "argocd", Labels: map[string]string{"k": "v"}},
		Spec: api.ApplicationSpec{
			Project:     "addons-c1",
			Destination: api.Destination{Name: "c1", Namespace: "x"},
			Source:      api.Source{RepoURL: "https://charts.example.com", Chart: "x", TargetRevision: "1.0.0", Helm: &api.Helm{ReleaseName: "x", ValuesObject: map[string]any{"a": float64(1)}}},
			SyncPolicy:  &api.SyncPolicy{Automated: &api.Automated{Prune: true, SelfHeal: true}},
		},
	}
}

func TestUpsertApplicationRoundTrip(t *testing.T) {
	c, _ := client(t, "fake-token")
	if _, err := c.UpsertApplication(ctx, app()); err != nil {
		t.Fatal(err)
	}
	got, err := c.GetApplication(ctx, "c1-x", "argocd", "addons-c1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Spec, app().Spec) {
		t.Errorf("spec = %+v", got.Spec)
	}
}

func TestGetMissingIsNotFound(t *testing.T) {
	c, _ := client(t, "fake-token")
	_, err := c.GetApplication(ctx, "nope", "argocd", "addons-c1")
	if !errors.Is(err, argocd.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	// A missing cluster is an empty list, not an error.
	if recs, err := c.ListClusters(ctx, "nope", ""); err != nil || len(recs) != 0 {
		t.Fatalf("clusters %+v err = %v", recs, err)
	}
}

func TestDeleteCascadeFlag(t *testing.T) {
	c, f := client(t, "fake-token")
	_, _ = c.UpsertApplication(ctx, app())
	if err := c.DeleteApplication(ctx, "c1-x", "argocd", "addons-c1", false); err != nil {
		t.Fatal(err)
	}
	if d := f.Deletes(); len(d) != 1 || d[0] != (argocdfake.Delete{Name: "c1-x", Cascade: false}) {
		t.Errorf("deletes = %+v", d)
	}
	if _, err := c.GetApplication(ctx, "c1-x", "argocd", "addons-c1"); !errors.Is(err, argocd.ErrNotFound) {
		t.Errorf("after delete: %v", err)
	}
}

func TestBearerTokenSent(t *testing.T) {
	c, _ := client(t, "wrong")
	if _, err := c.Version(ctx); !errors.Is(err, argocd.ErrUnauthorized) {
		t.Fatalf("err = %v", err)
	}
}

func TestUnavailableOn503(t *testing.T) {
	c, f := client(t, "fake-token")
	f.FailNext("/api/v1/applications", 503)
	_, err := c.UpsertApplication(ctx, app())
	if !errors.Is(err, argocd.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if _, err := c.UpsertApplication(ctx, app()); err != nil {
		t.Fatalf("second call: %v", err)
	}
}

func TestClusterListCreateDelete(t *testing.T) {
	c, f := client(t, "fake-token")
	cl := api.Cluster{Name: "c1", Server: "https://10.0.0.10:6443", Config: api.ClusterConfig{BearerToken: "tok", TLSClientConfig: api.TLSClientConfig{CAData: []byte("ca")}}}
	if _, err := c.CreateCluster(ctx, cl, false); err != nil {
		t.Fatal(err)
	}
	f.SetClusterInfo("c1", api.ClusterInfo{ServerVersion: "1.31", ConnectionState: api.ConnectionState{Status: "Successful"}})
	got, err := c.ListClusters(ctx, "c1", "")
	if err != nil || len(got) != 1 {
		t.Fatalf("clusters %+v err %v", got, err)
	}
	if got[0].Server != cl.Server || got[0].Info.ServerVersion != "1.31" {
		t.Errorf("cluster = %+v", got[0])
	}
	if got[0].Config.BearerToken != "" || got[0].Config.TLSClientConfig.CAData != nil {
		t.Errorf("list did not redact the login: %+v", got[0].Config)
	}
	if f.Clusters()[cl.Server].Config.BearerToken != "tok" {
		t.Error("fake did not keep the token")
	}
	// ArgoCD's name filter stops at the first match, so the name is
	// filtered here, not sent.
	if q := f.LastQuery("/api/v1/clusters"); q.Has("name") || q.Has("server") {
		t.Errorf("list query = %v", q)
	}
	if got, _ := c.ListClusters(ctx, "", cl.Server); len(got) != 1 || got[0].Name != "c1" {
		t.Errorf("by server = %+v", got)
	}
	// A create over an existing server with another spec needs upsert.
	cl2 := cl
	cl2.Config.BearerToken = "tok-2"
	if _, err := c.CreateCluster(ctx, cl2, false); err == nil {
		t.Error("create without upsert replaced a different record")
	}
	if _, err := c.CreateCluster(ctx, cl2, true); err != nil || f.Clusters()[cl.Server].Config.BearerToken != "tok-2" {
		t.Errorf("upsert: err %v record %+v", err, f.Clusters()[cl.Server])
	}
	if err := c.DeleteClusterByServer(ctx, cl.Server); err != nil {
		t.Fatal(err)
	}
	calls := f.ClusterCalls()
	if last := calls[len(calls)-1]; last != "DELETE /api/v1/clusters/https%3A%2F%2F10.0.0.10%3A6443" {
		t.Errorf("delete call = %q", last)
	}
	if got, _ := c.ListClusters(ctx, "c1", ""); len(got) != 0 {
		t.Errorf("after delete: %+v", got)
	}
}

func TestProjectsAndList(t *testing.T) {
	c, _ := client(t, "fake-token")
	p := api.AppProject{Metadata: api.ObjectMeta{Name: "addons-c1"}, Spec: api.AppProjectSpec{SourceRepos: []string{"https://charts.example.com"}, Destinations: []api.Destination{{Name: "c1", Namespace: "*"}}}}
	if _, err := c.UpsertProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, err := c.GetProject(ctx, "addons-c1")
	if err != nil || got.Spec.Destinations[0].Name != "c1" {
		t.Fatalf("project = %+v err %v", got, err)
	}
	_, _ = c.UpsertApplication(ctx, app())
	apps, err := c.ListApplications(ctx, "addons-c1")
	if err != nil || len(apps) != 1 {
		t.Fatalf("apps = %d err %v", len(apps), err)
	}
	if err := c.DeleteProject(ctx, "addons-c1"); err != nil {
		t.Fatal(err)
	}
}

// Real ArgoCD returns only the first record for ?name=, so ListClusters must
// filter names itself to see every record with one name.
func TestListClustersByNameFindsAll(t *testing.T) {
	c, f := client(t, "fake-token")
	for _, cl := range []api.Cluster{
		{Name: "c1", Server: "https://10.0.0.10:6443"},
		{Name: "c1", Server: "https://10.0.0.11:6443"},
		{Name: "c2", Server: "https://10.0.0.12:6443"},
	} {
		f.PutCluster(cl)
	}
	got, err := c.ListClusters(ctx, "c1", "")
	if err != nil || len(got) != 2 || got[0].Name != "c1" || got[1].Name != "c1" {
		t.Fatalf("records named c1 = %+v err %v, want 2", got, err)
	}
	// The server filter stays on the ArgoCD side: one record per server.
	if got, err := c.ListClusters(ctx, "", "https://10.0.0.11:6443"); err != nil || len(got) != 1 {
		t.Fatalf("by server = %+v err %v", got, err)
	}
	if q := f.LastQuery("/api/v1/clusters"); q.Get("server") != "https://10.0.0.11:6443" {
		t.Errorf("server query = %v", q)
	}
}

// ArgoCD's gateway reads a raw ':' in the id as a custom verb and answers a
// plain 404 without deleting. The client must escape ':' too.
func TestDeleteClusterEscapesColon(t *testing.T) {
	c, f := client(t, "fake-token")
	server := "https://10.0.0.10:6443"
	f.PutCluster(api.Cluster{Name: "c1", Server: server})
	req, _ := http.NewRequest(http.MethodDelete, f.URL()+"/api/v1/clusters/https:%2F%2F10.0.0.10:6443", nil)
	req.Header.Set("Authorization", "Bearer fake-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || len(f.Clusters()) != 1 {
		t.Fatalf("raw-colon delete = %d, records %v; want 404 and the record kept", resp.StatusCode, f.Clusters())
	}
	if err := c.DeleteClusterByServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	if len(f.Clusters()) != 0 {
		t.Fatalf("record not deleted: %v", f.Clusters())
	}
}

// A 504 with ArgoCD's JSON body on a cluster create means ArgoCD could not
// reach the target, not that ArgoCD is down.
func TestCreateClusterUnreachableTarget(t *testing.T) {
	c, f := client(t, "fake-token")
	f.UnreachableServer("https://10.255.255.1:6443")
	_, err := c.CreateCluster(ctx, api.Cluster{Name: "c1", Server: "https://10.255.255.1:6443"}, false)
	if !errors.Is(err, argocd.ErrTargetUnreachable) || errors.Is(err, argocd.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrTargetUnreachable and not ErrUnavailable", err)
	}
	if len(f.Clusters()) != 0 {
		t.Fatalf("a record was saved: %v", f.Clusters())
	}
	// A 504 without ArgoCD's body comes from a proxy: ArgoCD itself is not
	// reachable.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream request timeout", http.StatusGatewayTimeout)
	}))
	t.Cleanup(proxy.Close)
	pc := argocd.New(adapter.ArgoCDInstance{Name: "a1", URL: proxy.URL, Token: "fake-token"}, http.DefaultClient)
	_, err = pc.CreateCluster(ctx, api.Cluster{Name: "c1", Server: "https://10.0.0.10:6443"}, false)
	if !errors.Is(err, argocd.ErrUnavailable) || errors.Is(err, argocd.ErrTargetUnreachable) {
		t.Fatalf("proxy 504: err = %v, want ErrUnavailable", err)
	}
}

func TestManagedResourcesDecode(t *testing.T) {
	c, f := client(t, "fake-token")
	if _, err := c.UpsertApplication(ctx, app()); err != nil {
		t.Fatal(err)
	}
	items := []api.ResourceDiff{
		{Group: "apps", Kind: "Deployment", Namespace: "x", Name: "x",
			NormalizedLiveState: `{"spec":{"replicas":1}}`, PredictedLiveState: `{"spec":{"replicas":2}}`,
			TargetState: `{"spec":{"replicas":2}}`, LiveState: `{"spec":{"replicas":1}}`, Modified: true},
		// A missing live object has the JSON text "null" as its live state.
		{Kind: "ConfigMap", Namespace: "x", Name: "x-config", TargetState: `{"data":{}}`, LiveState: "null", NormalizedLiveState: "null", PredictedLiveState: `{"data":{}}`, Modified: true},
	}
	f.SetManagedResources("c1-x", items)
	got, err := c.ManagedResources(ctx, "c1-x", "argocd", "addons-c1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, items) {
		t.Errorf("items = %+v", got)
	}
	q := f.LastQuery("/api/v1/applications/c1-x/managed-resources")
	if q.Get("appNamespace") != "argocd" || q.Get("project") != "addons-c1" {
		t.Errorf("query = %v", q)
	}
	// Empty appNamespace and project are left out.
	if _, err := c.ManagedResources(ctx, "c1-x", "", ""); err != nil {
		t.Fatal(err)
	}
	if q := f.LastQuery("/api/v1/applications/c1-x/managed-resources"); q.Has("appNamespace") || q.Has("project") {
		t.Errorf("empty params sent: %v", q)
	}
	if _, err := c.ManagedResources(ctx, "nope", "argocd", "addons-c1"); !errors.Is(err, argocd.ErrNotFound) {
		t.Errorf("missing app: err = %v, want ErrNotFound", err)
	}
	// An app in another project is not found, as with GetApplication.
	if _, err := c.ManagedResources(ctx, "c1-x", "argocd", "addons-c2"); !errors.Is(err, argocd.ErrNotFound) {
		t.Errorf("other project: err = %v, want ErrNotFound", err)
	}
}

func TestConditionsDecode(t *testing.T) {
	c, f := client(t, "fake-token")
	if _, err := c.UpsertApplication(ctx, app()); err != nil {
		t.Fatal(err)
	}
	cs := []api.Condition{{Type: "SharedResourceWarning", Message: "Deployment/x is part of applications argocd/c1-x and other"}}
	f.SetConditions("c1-x", cs)
	// SetStatus keeps the conditions.
	f.SetStatus("c1-x", api.ApplicationStatus{Sync: api.SyncStatus{Status: "OutOfSync"}})
	got, err := c.GetApplication(ctx, "c1-x", "argocd", "addons-c1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Status.Conditions, cs) || got.Status.Sync.Status != "OutOfSync" {
		t.Errorf("status = %+v", got.Status)
	}
}

// Only ArgoCD's own 404 means that the project does not exist.
func TestFindProject(t *testing.T) {
	c, _ := client(t, "fake-token")
	if _, found, err := c.FindProject(ctx, "addons-c1"); found || err != nil {
		t.Errorf("missing: found %v err %v", found, err)
	}
	if _, err := c.UpsertProject(ctx, api.AppProject{Metadata: api.ObjectMeta{Name: "addons-c1"}}); err != nil {
		t.Fatal(err)
	}
	if p, found, err := c.FindProject(ctx, "addons-c1"); !found || err != nil || p.Metadata.Name != "addons-c1" {
		t.Errorf("there: %+v found %v err %v", p, found, err)
	}
	for _, body := range []string{"404 page not found", `{"message":"no route"}`, `{"message":"no route","code":404}`} {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, body, http.StatusNotFound) }))
		if _, found, err := argocd.New(adapter.ArgoCDInstance{URL: proxy.URL}, nil).FindProject(ctx, "addons-c1"); found || err == nil {
			t.Errorf("a proxy's 404 %s: found %v err %v, want an error", body, found, err)
		}
		proxy.Close()
	}
}

// answering returns a client of a server that gives every request the same
// answer. length, when set, is the Content-Length it claims.
func answering(t *testing.T, code int, body string, length int) *argocd.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if length > 0 {
			w.Header().Set("Content-Length", strconv.Itoa(length))
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return argocd.New(adapter.ArgoCDInstance{URL: srv.URL}, nil)
}

// Which answers say "not found", "ArgoCD failed" and "ArgoCD is not there".
func TestErrorKinds(t *testing.T) {
	const front = "argocd: 404 from something in front of ArgoCD: "
	for _, tc := range []struct {
		name                          string
		code                          int
		body                          string
		notFound, unavailable, server bool
		msg                           string
	}{
		{"404 HTML", 404, "<html>no route</html>\n", false, true, false, front + "<html>no route</html>"},
		{"404 empty", 404, "", false, true, false, front},
		{"404 JSON without a code", 404, `{"message":"no route"}`, false, true, false, front + "no route"},
		{"404 JSON with the HTTP code", 404, `{"message":"no route","code":404}`, false, true, false, front + "no route"},
		{"404 with another gRPC code", 404, `{"message":"no route","code":12}`, false, true, false, front + "no route"},
		{"404 long text", 404, strings.Repeat("é", 300), false, true, false, front + strings.Repeat("é", 200)},
		{"404 from ArgoCD", 404, `{"error":"gone","message":"gone","code":5}`, true, false, false, "argocd: 404: gone"},
		{"code 5 without a 404", 400, `{"message":"odd","code":5}`, false, false, false, "argocd: 400: odd"},
		{"500 from ArgoCD", 500, `{"message":"boom","code":13}`, false, true, true, "argocd: 500: boom"},
		{"429 from ArgoCD", 429, `{"message":"slow down","code":8}`, false, true, true, "argocd: 429: slow down"},
		{"500 HTML", 500, "<html>oops</html>", false, true, false, "argocd: 500: <html>oops</html>"},
		{"502 JSON without a code", 502, `{"message":"bad gateway"}`, false, true, false, "argocd: 502: bad gateway"},
		{"429 from a proxy", 429, "slow down", false, true, false, "argocd: 429: slow down"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := answering(t, tc.code, tc.body, 0).GetApplication(ctx, "c1-x", "argocd", "addons-c1")
			if err == nil {
				t.Fatal("no error")
			}
			if got := errors.Is(err, argocd.ErrNotFound); got != tc.notFound {
				t.Errorf("ErrNotFound = %v, want %v", got, tc.notFound)
			}
			if got := errors.Is(err, argocd.ErrUnavailable); got != tc.unavailable {
				t.Errorf("ErrUnavailable = %v, want %v", got, tc.unavailable)
			}
			if got := errors.Is(err, argocd.ErrServer); got != tc.server {
				t.Errorf("ErrServer = %v, want %v", got, tc.server)
			}
			if err.Error() != tc.msg {
				t.Errorf("message = %q, want %q", err, tc.msg)
			}
		})
	}
}

// Only ArgoCD's own 403 says that the token may not do this.
func TestDenied(t *testing.T) {
	for _, tc := range []struct {
		code int
		body string
		want bool
	}{
		{403, `{"message":"permission denied","code":7}`, true},
		{403, `{"message":"blocked"}`, false},
		{403, "<html>blocked</html>", false},
		{401, `{"message":"no session","code":16}`, false},
	} {
		_, err := answering(t, tc.code, tc.body, 0).GetApplication(ctx, "c1-x", "argocd", "addons-c1")
		var ae *argocd.Error
		if !errors.As(err, &ae) || ae.Denied() != tc.want {
			t.Errorf("%d %s: %v, want Denied %v", tc.code, tc.body, err, tc.want)
		}
	}
}

// A 200 that is not ArgoCD's whole JSON answer is never read as "nothing
// there" or as "done".
func TestAnswerMustBeWholeJSON(t *testing.T) {
	const list = `{"items":[{"name":"c1","server":"https://10.0.0.10:6443"}]}`
	for _, tc := range []struct {
		name, body string
		length     int
	}{
		{"empty", "", 0},
		{"HTML", "<html>sign in</html>", 0},
		{"lost before the first byte", "", len(list)},
		{"cut halfway", list[:20], len(list)},
		{"whole JSON, more announced", list, 2 * len(list)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := answering(t, 200, tc.body, tc.length)
			_, lerr := c.ListClusters(ctx, "", "")
			_, aerr := c.ListApplications(ctx, "addons-c1")
			_, cerr := c.CreateApplication(ctx, app())
			_, verr := c.Version(ctx)
			for call, err := range map[string]error{
				"list clusters": lerr, "list applications": aerr, "create application": cerr, "version": verr,
				"delete application": c.DeleteApplication(ctx, "c1-x", "argocd", "addons-c1", true),
				"delete project":     c.DeleteProject(ctx, "addons-c1"),
				"delete cluster":     c.DeleteClusterByServer(ctx, "https://10.0.0.10:6443"),
			} {
				if !errors.Is(err, argocd.ErrUnavailable) || errors.Is(err, argocd.ErrNotFound) {
					t.Errorf("%s: err = %v, want ErrUnavailable", call, err)
				}
			}
		})
	}
}

// The token check needs ArgoCD's answer too: a login page is no proof.
func TestVersionTokenProofMustBeJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/version" {
			_, _ = w.Write([]byte(`{"Version":"v3"}`))
			return
		}
		_, _ = w.Write([]byte("<html>sign in</html>"))
	}))
	t.Cleanup(srv.Close)
	if _, err := argocd.New(adapter.ArgoCDInstance{URL: srv.URL}, nil).Version(ctx); !errors.Is(err, argocd.ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

// JSON of another shape is a problem of that one answer, not of ArgoCD.
func TestAnswerOfAnotherShape(t *testing.T) {
	_, err := answering(t, 200, `{"items":"x"}`, 0).ListClusters(ctx, "", "")
	if err == nil || errors.Is(err, argocd.ErrUnavailable) {
		t.Errorf("err = %v, want an error that is not ErrUnavailable", err)
	}
}

// A list without the items key is not ArgoCD's: a proxy may answer {} to
// everything. ArgoCD sends null for an empty list.
func TestListNeedsItems(t *testing.T) {
	for _, tc := range []struct {
		body  string
		empty bool
	}{
		{`{}`, false}, {`{"message":"ok"}`, false}, {`{"metadata":{}}`, false}, {`null`, false},
		{`{"items":null}`, true}, {`{"items":[]}`, true},
	} {
		c := answering(t, 200, tc.body, 0)
		recs, cerr := c.ListClusters(ctx, "", "")
		apps, aerr := c.ListApplications(ctx, "addons-c1")
		for call, err := range map[string]error{"list clusters": cerr, "list applications": aerr} {
			if tc.empty && err != nil {
				t.Errorf("%s %s: err = %v, want an empty list", call, tc.body, err)
			}
			if !tc.empty && (!errors.Is(err, argocd.ErrUnavailable) || errors.Is(err, argocd.ErrServer)) {
				t.Errorf("%s %s: err = %v, want ErrUnavailable and not ErrServer", call, tc.body, err)
			}
		}
		if len(recs) != 0 || len(apps) != 0 {
			t.Errorf("%s: %d records, %d Applications", tc.body, len(recs), len(apps))
		}
		if _, err := c.ManagedResources(ctx, "c1-x", "argocd", "addons-c1"); err != nil {
			t.Errorf("managed resources %s: %v", tc.body, err)
		}
	}
}

func TestAnswerSize(t *testing.T) {
	const mib = 1 << 20
	const list = `{"items":[{"name":"c1","server":"https://10.0.0.10:6443"}]}`
	got, err := answering(t, 200, strings.Repeat(" ", 17*mib)+list, 0).ListClusters(ctx, "", "")
	if err != nil || len(got) != 1 {
		t.Errorf("17 MiB: %d records, err %v", len(got), err)
	}
	// The answer is valid JSON up to the limit: it must not be cut there.
	_, err = answering(t, 200, list+strings.Repeat(" ", 64*mib), 0).ListClusters(ctx, "", "")
	if err == nil || !strings.Contains(err.Error(), "larger than 64 MiB") {
		t.Errorf("over the limit: err = %v", err)
	}
}

// A server can be a part of the URL of a call. One from an older build may hold
// a password, so an error of the connection names only the instance.
func TestConnectionErrorHidesServer(t *testing.T) {
	c := argocd.New(adapter.ArgoCDInstance{URL: "http://svc:CANARY@127.0.0.1:1/argo"}, nil)
	const server = "https://svc:CANARY@10.0.0.10:6443"
	_, lerr := c.ListClusters(t.Context(), "", server)
	for what, err := range map[string]error{"list": lerr, "delete": c.DeleteClusterByServer(t.Context(), server)} {
		if !errors.Is(err, argocd.ErrUnavailable) || strings.Contains(err.Error(), "CANARY") || !strings.Contains(err.Error(), "http://127.0.0.1:1/argo") {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// A connection error names the call, so the reader knows what failed. The 2 calls
// with the server of a cluster in their URL have a fixed text in its place.
func TestConnectionErrorNamesCall(t *testing.T) {
	c := argocd.New(adapter.ArgoCDInstance{URL: "http://svc:CANARY@127.0.0.1:1/argo"}, nil)
	const base, server = " http://127.0.0.1:1/argo/api/v1/", "https://svc:CANARY@10.0.0.10:6443"
	_, named := c.ListClusters(t.Context(), "c1", "")
	_, at := c.ListClusters(t.Context(), "", server)
	_, create := c.CreateCluster(t.Context(), api.Cluster{Name: "c1", Server: server}, true)
	_, project := c.GetProject(t.Context(), "addons-c1")
	_, apps := c.ListApplications(t.Context(), "addons-c1")
	_, objects := c.ManagedResources(t.Context(), "c1-x", "argocd", "addons-c1")
	for call, err := range map[string]error{
		"GET" + base + "clusters: ":                               named,
		"GET" + base + "clusters (the record of one server): ":    at,
		"DELETE" + base + "clusters (the record of one server): ": c.DeleteClusterByServer(t.Context(), server),
		"POST" + base + "clusters: ":                              create,
		"GET" + base + "projects/addons-c1: ":                     project,
		"GET" + base + "applications: ":                           apps,
		"GET" + base + "applications/c1-x/managed-resources: ":    objects,
	} {
		if !errors.Is(err, argocd.ErrUnavailable) || !strings.Contains(err.Error(), ": "+call) || strings.Contains(err.Error(), "CANARY") {
			t.Errorf("err = %v, want %q", err, call)
		}
	}
}

// An instance from before the url was checked can have one that does not parse.
// Its error names the instance and not the url, which can hold a password.
func TestBrokenInstanceURL(t *testing.T) {
	for _, u := range []string{"http://svc:CANARY@argocd.example.com:port", "http://svc:CAN ARY@argocd.example.com", "http://argocd.example.com/%zz?x=CANARY"} {
		_, err := argocd.New(adapter.ArgoCDInstance{Name: "a1", URL: u}, nil).Version(t.Context())
		if err == nil || errors.Is(err, argocd.ErrUnavailable) || err.Error() != "argocd: the url of ArgoCD instance a1 is not valid" {
			t.Errorf("err = %v", err)
		}
	}
}

// No answer in time is its own kind, because ArgoCD may wait for a cluster. It
// is not one when the caller stopped, or when nothing took the request.
func TestTimeoutKind(t *testing.T) {
	hc := &http.Client{Timeout: 50 * time.Millisecond}
	get := func(ctx context.Context, url string) error {
		_, err := argocd.New(adapter.ArgoCDInstance{URL: url}, hc).GetApplication(ctx, "c1-x", "argocd", "addons-c1")
		return err
	}
	serve := func(h http.HandlerFunc) string {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv.URL
	}
	silent := serve(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	half := serve(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"metadata":`))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	answer := func(code int, body string) string {
		return serve(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code); _, _ = w.Write([]byte(body)) })
	}
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	for name, tc := range map[string]struct {
		err             error
		timeout, server bool
	}{
		"no answer":               {get(ctx, silent), true, false},
		"half an answer":          {get(ctx, half), true, false},
		"504 from a proxy":        {get(ctx, answer(504, "<html>upstream timed out</html>")), true, false},
		"504 JSON without a code": {get(ctx, answer(504, `{"message":"timeout"}`)), true, false},
		"504 from ArgoCD":         {get(ctx, answer(504, `{"message":"timeout","code":4}`)), false, true},
		"502 from a proxy":        {get(ctx, answer(502, "bad gateway")), false, false},
		"the caller stopped":      {get(short, silent), false, false},
		"refused":                 {get(ctx, "http://127.0.0.1:1"), false, false},
	} {
		if !errors.Is(tc.err, argocd.ErrUnavailable) {
			t.Errorf("%s: err = %v, want ErrUnavailable", name, tc.err)
		}
		if got := errors.Is(tc.err, argocd.ErrTimeout); got != tc.timeout {
			t.Errorf("%s: ErrTimeout = %v, want %v (%v)", name, got, tc.timeout, tc.err)
		}
		if got := errors.Is(tc.err, argocd.ErrServer); got != tc.server {
			t.Errorf("%s: ErrServer = %v, want %v", name, got, tc.server)
		}
	}
}

// Only the calls in which ArgoCD can wait for the cluster get the longer time.
func TestTargetTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"items":[],"metadata":{"name":"c1-x"}}`))
	}))
	t.Cleanup(srv.Close)
	c := argocd.New(adapter.ArgoCDInstance{URL: srv.URL}, &http.Client{Timeout: 50 * time.Millisecond}).WithTargetTimeout(5 * time.Second)
	_, create := c.CreateApplication(ctx, app())
	_, upsert := c.UpsertApplication(ctx, app())
	_, managed := c.ManagedResources(ctx, "c1-x", "argocd", "addons-c1")
	for call, err := range map[string]error{"create": create, "upsert": upsert, "managed resources": managed} {
		if err != nil {
			t.Errorf("%s: %v", call, err)
		}
	}
	_, get := c.GetApplication(ctx, "c1-x", "argocd", "addons-c1")
	_, lists := c.ListApplications(ctx, "addons-c1")
	_, records := c.ListClusters(ctx, "", "")
	_, project := c.GetProject(ctx, "addons-c1")
	_, put := c.UpsertProject(ctx, api.AppProject{})
	for call, err := range map[string]error{"get": get, "list": lists, "records": records, "project": project, "upsert project": put,
		"delete": c.DeleteApplication(ctx, "c1-x", "argocd", "addons-c1", true)} {
		if !errors.Is(err, argocd.ErrTimeout) {
			t.Errorf("%s: err = %v, want ErrTimeout", call, err)
		}
	}
}
