package argocd_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// behind returns a client whose url answers every request with a redirect to
// target.
func behind(t *testing.T, code int, target string) (*argocd.Client, string) {
	t.Helper()
	srv := argocdfake.Redirect(code, target)
	t.Cleanup(srv.Close)
	return argocd.New(adapter.ArgoCDInstance{Name: "a1", URL: srv.URL, Namespace: "argocd", Token: "fake-token"}, http.DefaultClient), srv.URL
}

const c1Server = "https://10.0.0.10:6443"

// Go turns a POST or a DELETE into a GET after a 301, 302 or 303, and the answer
// of that GET looks like a success.
func TestRedirectIsAnError(t *testing.T) {
	calls := map[string]func(c *argocd.Client) error{
		"GET": func(c *argocd.Client) error { _, err := c.ListClusters(ctx, "", c1Server); return err },
		"POST": func(c *argocd.Client) error {
			_, err := c.CreateCluster(ctx, api.Cluster{Name: "c1", Server: c1Server}, false)
			return err
		},
		"DELETE": func(c *argocd.Client) error { return c.DeleteApplication(ctx, "c1-x", "argocd", "addons-c1", true) },
	}
	for _, code := range []int{300, 301, 302, 303} {
		for method, call := range calls {
			t.Run(fmt.Sprint(code, " ", method), func(t *testing.T) {
				_, f := client(t, "fake-token")
				f.PutApp(app())
				c, _ := behind(t, code, f.URL())
				err := call(c)
				if !errors.Is(err, argocd.ErrUnavailable) || errors.Is(err, argocd.ErrServer) || errors.Is(err, argocd.ErrTimeout) {
					t.Fatalf("err = %v, want ErrUnavailable", err)
				}
				want := "ArgoCD answered with a redirect to " + f.URL() + "/api/v1/"
				if !strings.Contains(err.Error(), want) || !strings.HasSuffix(err.Error(), ": set the url of the ArgoCD instance to the address that answers") {
					t.Errorf("err = %v, want %q and what to do", err, want)
				}
				if strings.Contains(err.Error(), "?") || strings.Contains(err.Error(), "10.0.0.10") {
					t.Errorf("err shows the query: %v", err)
				}
				if total, _ := f.Total(); total != 0 {
					t.Errorf("%d requests followed the redirect", total)
				}
			})
		}
	}
}

// argocd-server itself answers 307 from http to https. The method and the body
// stay the same.
func TestRedirectThatKeepsTheRequest(t *testing.T) {
	for _, code := range []int{307, 308} {
		_, f := client(t, "fake-token")
		c, _ := behind(t, code, f.URL())
		for name, c := range map[string]*argocd.Client{"plain": c, "with a target timeout": c.WithTargetTimeout(5 * time.Second)} {
			if _, err := c.CreateCluster(ctx, api.Cluster{Name: "c1", Server: c1Server, Config: api.ClusterConfig{BearerToken: "tok"}}, true); err != nil {
				t.Fatalf("%d %s: create: %v", code, name, err)
			}
			if got := f.Clusters()[c1Server]; got.Config.BearerToken != "tok" {
				t.Errorf("%d %s: the body did not arrive", code, name)
			}
			if _, err := c.CreateApplication(ctx, app()); err != nil {
				t.Fatalf("%d %s: application: %v", code, name, err)
			}
			if err := c.DeleteApplication(ctx, "c1-x", "argocd", "addons-c1", true); err != nil || len(f.Apps()) != 0 {
				t.Errorf("%d %s: delete: %v, %d applications", code, name, err, len(f.Apps()))
			}
			if err := c.DeleteClusterByServer(ctx, c1Server); err != nil || len(f.Clusters()) != 0 {
				t.Errorf("%d %s: delete of the record: %v, %d records", code, name, err, len(f.Clusters()))
			}
		}
	}
}

// argocd-server writes the decoded path in its Location, a proxy can keep the
// encoding, and an argocd-server with a root path puts it in front. After each of
// them, and after 2 in a row, every call must arrive as it does with no redirect.
func TestRedirectKeepsThePathAndQuery(t *testing.T) {
	var got []string
	end := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.RequestURI)
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer end.Close()
	const name = "a b/c:d" // not a name that runtime-manager makes: it needs an encoding
	calls := map[string]func(c *argocd.Client){
		"delete record":      func(c *argocd.Client) { _ = c.DeleteClusterByServer(ctx, c1Server) },
		"delete record IPv6": func(c *argocd.Client) { _ = c.DeleteClusterByServer(ctx, "https://[2001:db8::1]:6443") },
		"list records":       func(c *argocd.Client) { _, _ = c.ListClusters(ctx, "", c1Server) },
		"upsert record":      func(c *argocd.Client) { _, _ = c.CreateCluster(ctx, api.Cluster{Name: "c1"}, true) },
		"get project":        func(c *argocd.Client) { _, _ = c.GetProject(ctx, name) },
		"delete project":     func(c *argocd.Client) { _ = c.DeleteProject(ctx, name) },
		"get application":    func(c *argocd.Client) { _, _ = c.GetApplication(ctx, name, name, name) },
		"list applications":  func(c *argocd.Client) { _, _ = c.ListApplications(ctx, name) },
		"upsert application": func(c *argocd.Client) { _, _ = c.UpsertApplication(ctx, app()) },
		"managed resources":  func(c *argocd.Client) { _, _ = c.ManagedResources(ctx, name, name, name) },
		"delete application": func(c *argocd.Client) { _ = c.DeleteApplication(ctx, name, name, name, false) },
	}
	start := func(srv *httptest.Server) string { t.Cleanup(srv.Close); return srv.URL }
	for kind, tc := range map[string]struct{ url, root string }{
		"decoded":            {start(argocdfake.Redirect(307, end.URL)), ""},
		"encoded":            {start(argocdfake.RedirectEncoded(307, end.URL)), ""},
		"308":                {start(argocdfake.Redirect(308, end.URL)), ""},
		"2 in a row":         {start(argocdfake.Redirect(307, start(argocdfake.Redirect(307, end.URL)))), ""},
		"encoded, decoded":   {start(argocdfake.RedirectEncoded(307, start(argocdfake.Redirect(307, end.URL)))), ""},
		"root path":          {start(argocdfake.Redirect(307, end.URL+"/argocd")), "/argocd"},
		"root path, encoded": {start(argocdfake.RedirectEncoded(307, end.URL+"/argocd")), "/argocd"},
		"root path, then 1":  {start(argocdfake.Redirect(307, start(argocdfake.Redirect(307, end.URL))+"/argocd")), "/argocd"},
	} {
		for call, do := range calls {
			got = nil
			do(argocd.New(adapter.ArgoCDInstance{URL: end.URL + tc.root}, nil))
			want := got
			c := argocd.New(adapter.ArgoCDInstance{URL: tc.url}, nil)
			for client, c := range map[string]*argocd.Client{"plain": c, "with a target timeout": c.WithTargetTimeout(5 * time.Second)} {
				got = nil
				do(c)
				if len(want) != 1 || !slices.Equal(got, want) {
					t.Errorf("%s, %s, %s: ArgoCD got %q, want %q", kind, call, client, got, want)
				}
			}
		}
	}
}

// ArgoCD deletes the objects of an Application too when the delete has no cascade. So
// a redirect that drops or changes the query is refused, at every hop.
func TestRedirectThatChangesTheQuery(t *testing.T) {
	for name, tc := range map[string]struct {
		query string // of the Location
		ok    bool
	}{
		"dropped":                {"", false},
		"cascade dropped":        {"?appNamespace=argocd&project=addons-c1", false},
		"cascade changed":        {"?appNamespace=argocd&cascade=true&project=addons-c1", false},
		"cascade a second time":  {"?appNamespace=argocd&cascade=true&cascade=false&project=addons-c1", false},
		"project changed":        {"?appNamespace=argocd&cascade=false&project=CANARY", false},
		"more":                   {"?appNamespace=argocd&cascade=false&project=addons-c1&token=CANARY", false},
		"not valid":              {"?appNamespace=argocd&cascade=false&project=addons-c1&x=%zz", false},
		"as argocd-server":       {"?appNamespace=argocd&cascade=false&project=addons-c1", true},
		"another order and form": {"?project=addons%2Dc1&cascade=%66alse&appNamespace=argocd", true},
	} {
		for hops, before := range map[string]int{"first hop": 0, "second hop": 1} {
			t.Run(name+", "+hops, func(t *testing.T) {
				_, f := client(t, "fake-token")
				f.PutApp(app())
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Location", f.URL()+r.URL.Path+tc.query)
					w.WriteHeader(http.StatusTemporaryRedirect)
				}))
				defer srv.Close()
				at := srv.URL
				if before == 1 {
					first := argocdfake.Redirect(307, srv.URL)
					defer first.Close()
					at = first.URL
				}
				c := argocd.New(adapter.ArgoCDInstance{URL: at, Token: "fake-token"}, nil)
				for client, c := range map[string]*argocd.Client{"plain": c, "with a target timeout": c.WithTargetTimeout(5 * time.Second)} {
					f.PutApp(app())
					n, _ := f.Total()
					err := c.DeleteApplication(ctx, "c1-x", "argocd", "addons-c1", false)
					after, _ := f.Total()
					if tc.ok {
						if d := f.Deletes(); err != nil || len(f.Apps()) != 0 || len(d) == 0 || d[len(d)-1].Cascade {
							t.Errorf("%s: %v, deletes %+v, want one without cascade", client, err, d)
						}
						continue
					}
					if after != n || len(f.Apps()) != 1 {
						t.Errorf("%s: ArgoCD got %d requests and has %d Applications, want 0 and 1", client, after-n, len(f.Apps()))
					}
					want := "ArgoCD answered with a redirect to " + f.URL() + "/api/v1/applications/c1-x: set the url of the ArgoCD instance to the address that answers"
					if !errors.Is(err, argocd.ErrUnavailable) || !strings.HasSuffix(err.Error(), want) || strings.Contains(err.Error(), "CANARY") || strings.Contains(err.Error(), "cascade") {
						t.Errorf("%s: err = %v, want %q", client, err, want)
					}
				}
			})
		}
	}
}

// A redirect to another path goes there, as its Location says.
func TestRedirectToAnotherPath(t *testing.T) {
	for _, to := range []string{"/other", "/other%2Fpath", "/api/v1/clusters/https:%2F%2F10.0.0.99:6443", "/api/v1/clusters/https://10.0.0.10:6443/more"} {
		var got []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = append(got, r.RequestURI)
			if len(got) == 1 {
				w.Header().Set("Location", to)
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		err := argocd.New(adapter.ArgoCDInstance{URL: srv.URL}, nil).DeleteClusterByServer(ctx, c1Server)
		srv.Close()
		if err != nil || len(got) != 2 || got[1] != to {
			t.Errorf("requests %q, %v, want the second one at %s", got, err, to)
		}
	}
}

// Another host never sees the request or the token, also with a 307.
func TestRedirectToAnotherHost(t *testing.T) {
	var got []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer other.Close()
	target := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	for _, code := range []int{301, 302, 307, 308} {
		c, _ := behind(t, code, target)
		for name, c := range map[string]*argocd.Client{"plain": c, "with a target timeout": c.WithTargetTimeout(5 * time.Second)} {
			_, lerr := c.ListClusters(ctx, "", "")
			_, aerr := c.UpsertApplication(ctx, app())
			for _, err := range []error{lerr, aerr} {
				if !errors.Is(err, argocd.ErrUnavailable) || !strings.Contains(err.Error(), "a redirect to "+target+"/api/v1/") {
					t.Errorf("%d %s: err = %v, want one that names %s", code, name, err, target)
				}
			}
		}
	}
	if len(got) != 0 {
		t.Errorf("the other host got %d requests", len(got))
	}
}

// A 307 to the same host that takes the token from https to http is refused.
func TestRedirectFromHTTPSToHTTP(t *testing.T) {
	_, f := client(t, "fake-token")
	srv := httptest.NewTLSServer(http.RedirectHandler(f.URL()+"/api/v1/clusters", http.StatusTemporaryRedirect))
	defer srv.Close()
	_, err := argocd.New(adapter.ArgoCDInstance{URL: srv.URL, Token: "fake-token"}, srv.Client()).ListClusters(ctx, "", "")
	if !errors.Is(err, argocd.ErrUnavailable) || !strings.Contains(err.Error(), "a redirect to "+f.URL()) {
		t.Errorf("err = %v", err)
	}
	if total, _ := f.Total(); total != 0 {
		t.Errorf("%d requests sent without TLS", total)
	}
}

func TestRedirectLoopEnds(t *testing.T) {
	n := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		http.Redirect(w, r, srv.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	_, err := argocd.New(adapter.ArgoCDInstance{URL: srv.URL}, nil).ListClusters(ctx, "", "")
	if !errors.Is(err, argocd.ErrUnavailable) || !strings.Contains(err.Error(), "a redirect to ") || n != 4 {
		t.Errorf("err = %v after %d requests, want the redirect error after 4", err, n)
	}
}

// What a redirect points to can hold a secret, and a delete has the server of a
// cluster in its path.
func TestRedirectTextShowsNoSecret(t *testing.T) {
	for name, tc := range map[string]struct{ location, want string }{
		"login page":  {"https://svc:CANARY@login.example.com/auth?return=CANARY#CANARY", "a redirect to https://login.example.com/auth: set the url"},
		"record":      {"https://argocd.example.com/api/v1/clusters/https%3A%2F%2Fu%3ACANARY%4010.0.0.10", "a redirect to https://argocd.example.com/api/v1/clusters: set the url"},
		"no location": {"", "a redirect to an address that is missing or not valid: set the url"},
		"bad port":    {"https://svc:CANARY@login.example.com:x/auth?t=CANARY", "a redirect to an address that is missing or not valid: set the url"},
		"bad escape":  {"https://login.example.com/%zzCANARY?t=CANARY", "a redirect to an address that is missing or not valid: set the url"},
		"bad header":  {"https://CANARY\x7f@login.example.com", "the answer has a header that is not valid"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.location != "" {
					w.Header().Set("Location", tc.location)
				}
				w.WriteHeader(http.StatusFound)
			}))
			defer srv.Close()
			err := argocd.New(adapter.ArgoCDInstance{URL: srv.URL}, nil).DeleteClusterByServer(ctx, c1Server)
			if !errors.Is(err, argocd.ErrUnavailable) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "CANARY") {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// New does not change the http.Client of its caller.
func TestNewKeepsTheHTTPClient(t *testing.T) {
	hc := &http.Client{}
	argocd.New(adapter.ArgoCDInstance{URL: "http://127.0.0.1:1"}, hc).WithTargetTimeout(time.Second)
	argocd.New(adapter.ArgoCDInstance{URL: "http://127.0.0.1:1"}, nil)
	if hc.CheckRedirect != nil || hc.Timeout != 0 || http.DefaultClient.CheckRedirect != nil {
		t.Error("New changed the client that it got")
	}
}

// A write whose answer is JSON but not about what was sent did not come from
// ArgoCD.
func TestWriteAnswerMustNameTheObject(t *testing.T) {
	calls := map[string]func(c *argocd.Client) error{
		"cluster": func(c *argocd.Client) error {
			_, err := c.CreateCluster(ctx, api.Cluster{Name: "c1", Server: c1Server + "/"}, false)
			return err
		},
		"project": func(c *argocd.Client) error {
			_, err := c.UpsertProject(ctx, api.AppProject{Metadata: api.ObjectMeta{Name: "addons-c1"}})
			return err
		},
		"create application": func(c *argocd.Client) error { _, err := c.CreateApplication(ctx, app()); return err },
		"upsert application": func(c *argocd.Client) error { _, err := c.UpsertApplication(ctx, app()); return err },
	}
	right := map[string]string{
		"cluster": `{"name":"c1","server":"` + c1Server + `"}`,
		"project": `{"metadata":{"name":"addons-c1"}}`,
	}
	for name, call := range calls {
		for _, body := range []string{`{}`, `{"items":[]}`, `{"name":"c2","server":"` + c1Server + `","metadata":{"name":"other"}}`, `{"name":"c1","server":"https://10.0.0.99:6443"}`} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
			err := call(argocd.New(adapter.ArgoCDInstance{URL: srv.URL}, nil))
			srv.Close()
			if !errors.Is(err, argocd.ErrUnavailable) || !strings.Contains(err.Error(), "something in front of ArgoCD answered") {
				t.Errorf("%s, answer %s: err = %v", name, body, err)
			}
		}
		ok := right[name]
		if ok == "" {
			ok = `{"metadata":{"name":"c1-x"}}`
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(ok)) }))
		if err := call(argocd.New(adapter.ArgoCDInstance{URL: srv.URL}, nil)); err != nil {
			t.Errorf("%s, the right answer: %v", name, err)
		}
		srv.Close()
	}
}
