// Package argocdfake is an in-memory ArgoCD API for tests. It implements only
// the calls internal/argocd makes; the kind e2e test checks the real thing.
package argocdfake

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Delete records one application delete.
type Delete struct {
	Name    string
	Cascade bool
}

// Server is the fake.
type Server struct {
	srv   *httptest.Server
	token string

	mu   sync.Mutex
	apps map[string]api.Application
	// managed holds the managed-resources answer of each application.
	managed  map[string][]api.ResourceDiff
	clusters map[string]api.Cluster // by server, as in ArgoCD
	projects map[string]api.AppProject
	// afterRead holds projects that appear after the next read of their name.
	afterRead map[string]api.AppProject
	deletes   []Delete
	fail      map[string]failure
	proxy     []string // prefixes a proxy answers with its own 404
	reject    map[string]int
	queries   map[string]url.Values
	calls     map[string]int
	// Cluster record behaviour.
	rejectServer     map[string]bool
	unreachable      map[string]bool
	failDelete       map[string]int
	clusterCalls     []string
	ignoreNameFilter bool
	hideClusters     bool
	forbidMissing    bool
	goneBeforeDelete map[string]bool
	holdCreate       *hold
	lostCreate       *lost
	// broken holds the objects that ArgoCD itself cannot work on, by name.
	broken map[string]broken
	// hang holds the objects on which a request gets no answer, with the
	// method ("" is every one), and hung counts these requests.
	hang map[string]string
	hung int
	// keepFailing makes an entry of failDelete stay after a delete.
	keepFailing bool
	onHang      func()
	// hidden holds the applications that a list leaves out.
	hidden map[string]bool
	// afterList holds applications that change right after the next list.
	afterList []api.Application
	// delay is how long every request takes. running and most count the
	// requests at the same time, and total counts all of them.
	delay                time.Duration
	running, most, total int
	// gather holds requests until enough of them are there. nil holds none.
	gather *gather
	// slowDelete makes a cascade delete keep the application with a
	// deletionTimestamp, like ArgoCD while its finalizer runs.
	slowDelete bool
	// keepFinalizer makes a delete without cascade keep an application that is
	// being deleted: another finalizer than the cascade one holds it.
	keepFinalizer bool
}

// hold is a held cluster create: in is closed when it arrived, out releases
// it, done is closed when it was handled.
type hold struct{ in, out, done chan struct{} }

// lost is the answer a proxy gives instead of ArgoCD's.
type lost struct {
	code     int
	body     string
	thenDown bool // the next cluster list fails too
	request  bool // the request got lost, so nothing is saved
}

// broken is what Break injects: the answer, for one method or for all ("").
type broken struct {
	method     string
	code, grpc int
}

// failure is one injected answer. grpc is the gRPC code in its body, 0 for
// none.
type failure struct{ code, grpc int }

// New starts a fake that accepts only token.
func New(token string) *Server {
	s := &Server{token: token, apps: map[string]api.Application{}, managed: map[string][]api.ResourceDiff{}, clusters: map[string]api.Cluster{},
		projects: map[string]api.AppProject{}, afterRead: map[string]api.AppProject{}, fail: map[string]failure{}, reject: map[string]int{}, queries: map[string]url.Values{}, calls: map[string]int{},
		rejectServer: map[string]bool{}, unreachable: map[string]bool{}, failDelete: map[string]int{}, goneBeforeDelete: map[string]bool{},
		broken: map[string]broken{}, hang: map[string]string{}, hidden: map[string]bool{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

func (s *Server) URL() string { return s.srv.URL }
func (s *Server) Close()      { s.srv.Close() }

// FailNext makes the next request whose path starts with prefix return code.
// A prefix with a method ("POST /api/v1/projects") fails only that method.
// The body is JSON without a gRPC code, as a gateway in front of ArgoCD may
// answer.
func (s *Server) FailNext(prefix string, code int) { s.FailNextWith(prefix, code, 0) }

// FailNextWith is FailNext with the gRPC code that ArgoCD puts in its own
// errors: 5 not found (404), 7 permission denied (403), 13 internal (500).
func (s *Server) FailNextWith(prefix string, code, grpc int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[prefix] = failure{code: code, grpc: grpc}
}

// Break makes every request about one object fail with code, until Mend, as
// ArgoCD does when it cannot work on that object: its own error body with the
// gRPC code grpc. method "" is every method. The name is the one in the path or
// in the body of a create. Some calls have their own: "list:<project>" is the
// application list, "managed-resources:<application>" that call, and
// "record:<server>" the cluster list of one server. The text of the error is
// different each time, like one that has a source port in it.
func (s *Server) Break(method, name string, code, grpc int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broken[name] = broken{method: method, code: code, grpc: grpc}
}

// Hang makes every request about one object get no answer until the client goes
// away, as ArgoCD does while it waits for a cluster that drops packets. Nothing
// is saved. The names are those of Break, and "*" is every request.
func (s *Server) Hang(method, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hang[name] = method
}

// OnHang makes every request that Hang holds call f when it arrives.
func (s *Server) OnHang(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onHang = f
}

// Hung returns how many requests Hang held.
func (s *Server) Hung() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hung
}

// Mend undoes Break and Hang.
func (s *Server) Mend(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.broken, name)
	delete(s.hang, name)
}

// about returns the name that Break uses for a request. It leaves the body as
// it was.
func about(r *http.Request) string {
	if r.Method == http.MethodPost {
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var b struct {
			Name     string `json:"name"` // a cluster record
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Project api.AppProject `json:"project"`
		}
		_ = json.Unmarshal(raw, &b)
		return b.Name + b.Metadata.Name + b.Project.Metadata.Name
	}
	if p := r.URL.Query().Get("projects"); p != "" {
		return "list:" + p
	}
	if server := r.URL.Query().Get("server"); server != "" {
		return "record:" + server
	}
	seg := strings.Split(r.URL.Path, "/") // /api/v1/<kind>/<name>
	if len(seg) == 6 && seg[5] == "managed-resources" {
		return seg[5] + ":" + seg[4]
	}
	if len(seg) > 4 {
		return seg[4]
	}
	return ""
}

// Hide makes every application list leave the named application out, as
// ArgoCD does for a token that may not see it. A read by name still finds it.
func (s *Server) Hide(app string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hidden[app] = true
}

// PutAppAfterList stores a right after the next application list, as if someone
// changed it between 2 calls of the client.
func (s *Server) PutAppAfterList(a api.Application) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.afterList = append(s.afterList, a)
}

// Delay makes every request take d. Requests at the same time do not wait for
// each other.
func (s *Server) Delay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delay = d
}

// gather is one Gather: full is called at the request number n, and open is
// closed when the requests may go on.
type gather struct {
	n    int
	full func()
	open chan struct{}
}

// Gather holds every request until n of them are there at the same time. Then it
// waits a moment more, so that a request too many can arrive, and lets all go on,
// also the later ones. After limit it lets them go on in any case. The count of
// Total for the most requests at the same time starts again. So a test sees how
// many calls a client makes in parallel, on a machine of any speed.
func (s *Server) Gather(n int, limit time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	open := make(chan struct{})
	release := sync.OnceFunc(func() { close(open) })
	time.AfterFunc(limit, release)
	s.most = s.running
	s.gather = &gather{n: n, open: open, full: sync.OnceFunc(func() { time.AfterFunc(100*time.Millisecond, release) })}
}

// Total returns how many requests came, and the most of them at the same time.
func (s *Server) Total() (total, most int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total, s.most
}

// ProxyNotFound makes every request whose path starts with prefix answer an
// HTML 404, as an ingress does that lost its route to ArgoCD. "/" is every
// request. Nothing reaches ArgoCD until EndProxyNotFound. A prefix with a
// method works as in FailNext.
func (s *Server) ProxyNotFound(prefix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.proxy = append(s.proxy, prefix)
}

// EndProxyNotFound ends every ProxyNotFound.
func (s *Server) EndProxyNotFound() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.proxy = nil
}

// Redirect starts a server that answers every request with code and the same path
// and query at target, as argocd-server does from http to https: it writes the
// decoded path in the Location, so %2F and %3A become / and :. With a path at the
// end of target it is one with a root path. Close it after use.
func Redirect(code int, target string) *httptest.Server {
	return redirect(code, func(u *url.URL) string {
		to := target + u.Path
		if u.RawQuery != "" {
			to += "?" + u.RawQuery
		}
		return to
	})
}

// RedirectEncoded is Redirect by a proxy that keeps the encoding of the path.
func RedirectEncoded(code int, target string) *httptest.Server {
	return redirect(code, func(u *url.URL) string { return target + u.RequestURI() })
}

func redirect(code int, to func(*url.URL) string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", to(r.URL))
		w.WriteHeader(code)
	}))
}

func matches(r *http.Request, prefix string) bool {
	return strings.HasPrefix(r.URL.Path, prefix) || strings.HasPrefix(r.Method+" "+r.URL.Path, prefix)
}

// RejectApp makes every create or update of the named application return
// code, like ArgoCD refusing a bad source or a forbidden project.
func (s *Server) RejectApp(name string, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reject[name] = code
}

// AcceptApp undoes RejectApp.
func (s *Server) AcceptApp(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.reject, name)
}

// SetStatus sets an application's status. The conditions SetConditions set
// stay.
func (s *Server) SetStatus(app string, st api.ApplicationStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.apps[app]
	st.Conditions = a.Status.Conditions
	a.Status = st
	s.apps[app] = a
}

// SetConditions sets an application's status.conditions.
func (s *Server) SetConditions(app string, cs []api.Condition) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.apps[app]
	a.Status.Conditions = append([]api.Condition(nil), cs...)
	s.apps[app] = a
}

// SetManagedResources sets what the managed-resources call returns for an
// application.
func (s *Server) SetManagedResources(app string, items []api.ResourceDiff) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.managed[app] = append([]api.ResourceDiff(nil), items...)
}

// SetClusterInfo sets what ArgoCD reports about every record named name.
func (s *Server) SetClusterInfo(name string, i api.ClusterInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for server, c := range s.clusters {
		if c.Name == name {
			c.Info = i
			s.clusters[server] = c
		}
	}
}

// PutCluster stores a cluster record as if someone else created it.
func (s *Server) PutCluster(c api.Cluster) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clusters[c.Server] = c
}

// RejectServer makes every create or upsert of a record at server fail with
// 400, as ArgoCD does when it cannot read the server's version.
func (s *Server) RejectServer(server string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejectServer[server] = true
}

// AcceptServer undoes RejectServer.
func (s *Server) AcceptServer(server string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rejectServer, server)
	delete(s.unreachable, server)
}

// UnreachableServer makes every create or upsert of a record at server fail
// the way real ArgoCD does when its version call times out: 504 with
// ArgoCD's JSON error body. AcceptServer undoes it.
func (s *Server) UnreachableServer(server string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unreachable[server] = true
}

// FailClusterDelete makes the next delete of the record at server fail with
// 500.
func (s *Server) FailClusterDelete(server string) {
	s.FailClusterDeleteWith(server, http.StatusInternalServerError)
}

// FailClusterDeleteWith makes the next delete of the record at server answer
// code and keep the record.
func (s *Server) FailClusterDeleteWith(server string, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failDelete[server] = code
}

// KeepFailingClusterDelete makes every delete of the record at server answer 500. A
// test that waits for the error needs it: a reconciler tries again at once.
func (s *Server) KeepFailingClusterDelete(server string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failDelete[server] = http.StatusInternalServerError
	s.keepFailing = true
}

// ForbidMissingClusterDelete makes a delete of a record that does not exist
// answer 403, as real ArgoCD does. Without it the fake answers 404.
func (s *Server) ForbidMissingClusterDelete() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forbidMissing = true
}

// RemoveBeforeDelete makes the next delete of the record at server find it
// already gone, as if someone else deleted it after our list.
func (s *Server) RemoveBeforeDelete(server string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.goneBeforeDelete[server] = true
}

// IgnoreNameFilter makes the cluster list ignore its name filter, like a
// proxy that drops the query would. Callers must check names themselves.
func (s *Server) IgnoreNameFilter() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ignoreNameFilter = true
}

// HideClusters makes every cluster list answer 200 without any record while
// hide is true. ArgoCD does that for a token that may not read them.
func (s *Server) HideClusters(hide bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hideClusters = hide
}

// HoldNextClusterCreate makes the next cluster create wait, after it arrived
// and before it is saved, until release is called. entered is closed when it
// arrived. The create is saved after release even if the caller went away,
// as ArgoCD does once it has the request; release returns when it was handled.
func (s *Server) HoldNextClusterCreate() (entered <-chan struct{}, release func()) {
	h := &hold{in: make(chan struct{}), out: make(chan struct{}), done: make(chan struct{})}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holdCreate = h
	var once sync.Once
	return h.in, func() {
		once.Do(func() {
			close(h.out)
			select {
			case <-h.in: // it arrived: wait until it was handled
				<-h.done
			default:
			}
		})
	}
}

// LoseNextClusterCreateAnswer makes the next cluster create save the record
// and then answer code and body, as a proxy does that lost ArgoCD's answer.
func (s *Server) LoseNextClusterCreateAnswer(code int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lostCreate = &lost{code: code, body: body}
}

// LoseNextClusterCreateAnswerAndList is LoseNextClusterCreateAnswer, and the
// next cluster list after that create fails with 503.
func (s *Server) LoseNextClusterCreateAnswerAndList(code int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lostCreate = &lost{code: code, body: body, thenDown: true}
}

// LoseNextClusterCreateAndList makes a proxy answer the next cluster create with
// code before it reaches ArgoCD, and fails the next cluster list after it with 503.
func (s *Server) LoseNextClusterCreateAndList(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lostCreate = &lost{code: code, body: "bad gateway", thenDown: true, request: true}
}

// ClusterCalls lists every cluster request in order, as "METHOD path" with
// "?query" when there is one. The path is the escaped path as sent.
func (s *Server) ClusterCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.clusterCalls...)
}

// ClustersNamed returns the records named name, sorted by server.
func (s *Server) ClustersNamed(name string) []api.Cluster {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []api.Cluster
	for _, c := range s.clusters {
		if c.Name == name {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Server < out[j].Server })
	return out
}

// PutApp stores an application as if someone else created or edited it.
func (s *Server) PutApp(a api.Application) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apps[a.Metadata.Name] = a
}

// PutProject stores a project as if someone else created or edited it.
func (s *Server) PutProject(p api.AppProject) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projects[p.Metadata.Name] = p
}

// PutProjectAfterRead stores p right after the next read of a project with its
// name, as if someone else made it between 2 calls of the client.
func (s *Server) PutProjectAfterRead(p api.AppProject) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.afterRead[p.Metadata.Name] = p
}

// RemoveProject removes a project as if someone else deleted it.
func (s *Server) RemoveProject(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.projects, name)
}

// RemoveApp removes an application as if someone else deleted it. It is not
// a delete sent by the client, so Deletes() does not show it.
func (s *Server) RemoveApp(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.apps, name)
}

// SlowCascadeDelete makes every cascade delete that follows keep the
// application with a deletionTimestamp, as ArgoCD does while its finalizer
// deletes the objects. A delete is still recorded in Deletes(). The test ends
// the delete with FinishDeletes or RemoveApp.
func (s *Server) SlowCascadeDelete() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slowDelete = true
}

// KeepFinalizer makes a delete without cascade keep an application that is being
// deleted, as ArgoCD does when a PostDelete hook has its own finalizer on it.
func (s *Server) KeepFinalizer() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keepFinalizer = true
}

// FinishDeletes removes every application that has a deletionTimestamp, as
// ArgoCD does when the finalizer is done. It returns their names.
func (s *Server) FinishDeletes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for name, a := range s.apps {
		if a.Metadata.DeletionTimestamp != nil {
			delete(s.apps, name)
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Server) Apps() map[string]api.Application {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]api.Application{}
	for k, v := range s.apps {
		out[k] = v
	}
	return out
}

// Clusters returns every record by server, with its login (not redacted).
func (s *Server) Clusters() map[string]api.Cluster {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]api.Cluster{}
	for k, v := range s.clusters {
		out[k] = v
	}
	return out
}

func (s *Server) Projects() map[string]api.AppProject {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]api.AppProject{}
	for k, v := range s.projects {
		out[k] = v
	}
	return out
}

func (s *Server) Deletes() []Delete {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Delete(nil), s.deletes...)
}

// LastQuery returns the query of the last request to path.
func (s *Server) LastQuery(path string) url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queries[path]
}

// Calls counts requests by "METHOD path".
func (s *Server) Calls(methodPath string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[methodPath]
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func notFound(w http.ResponseWriter, what string) {
	writeJSON(w, http.StatusNotFound, map[string]any{"message": what + " not found", "code": 5})
}

// redact removes what ArgoCD never returns on read.
func redact(c api.Cluster) api.Cluster {
	c.Config.BearerToken = ""
	c.Config.TLSClientConfig.CAData = nil
	c.Config.TLSClientConfig.CertData = nil
	c.Config.TLSClientConfig.KeyData = nil
	c.Config.ExecProviderConfig = nil
	return c
}

// sameRecord compares what a caller sends, as ArgoCD does before it refuses
// a create without upsert.
func sameRecord(a, b api.Cluster) bool {
	a.Info, b.Info = api.ClusterInfo{}, api.ClusterInfo{}
	return reflect.DeepEqual(a, b)
}

func (s *Server) serveClusters(w http.ResponseWriter, r *http.Request) {
	const prefix = "/api/v1/clusters/"
	switch {
	case r.URL.Path == "/api/v1/clusters" && r.Method == http.MethodGet:
		name, server := r.URL.Query().Get("name"), r.URL.Query().Get("server")
		if s.ignoreNameFilter {
			name = ""
		}
		items := []api.Cluster{}
		for _, c := range s.clusters {
			if !s.hideClusters && (name == "" || c.Name == name) && (server == "" || c.Server == server) {
				items = append(items, redact(c))
			}
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Server < items[j].Server })
		// Like ArgoCD: the name filter stops at the first match.
		if name != "" && len(items) > 1 {
			items = items[:1]
		}
		writeJSON(w, 200, map[string]any{"items": items})
	case r.URL.Path == "/api/v1/clusters" && r.Method == http.MethodPost:
		var c api.Cluster
		_ = json.NewDecoder(r.Body).Decode(&c)
		// Like ArgoCD (clusterToSecret): the server is stored without a
		// trailing '/'.
		c.Server = strings.TrimRight(c.Server, "/")
		// Like ArgoCD: a create or update first reads the server's version.
		if s.unreachable[c.Server] {
			msg := "error getting server version: failed to get server version: Get \"" + c.Server + "/version?timeout=32s\": dial tcp: i/o timeout (fake)"
			writeJSON(w, http.StatusGatewayTimeout, map[string]any{"error": msg, "code": 4, "message": msg})
			return
		}
		if s.rejectServer[c.Server] {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "failed to get server version: dial tcp: connect: connection refused (fake)", "code": 3})
			return
		}
		old, ok := s.clusters[c.Server]
		if ok && r.URL.Query().Get("upsert") != "true" {
			if !sameRecord(old, c) {
				writeJSON(w, http.StatusBadRequest, map[string]any{"message": "existing cluster spec is different; use upsert flag to force update", "code": 3})
				return
			}
			writeJSON(w, 200, redact(old))
			return
		}
		c.Info = old.Info
		if l := s.lostCreate; l == nil || !l.request {
			s.clusters[c.Server] = c
		}
		if l := s.lostCreate; l != nil {
			s.lostCreate = nil
			if l.thenDown {
				s.fail["GET /api/v1/clusters"] = failure{code: http.StatusServiceUnavailable}
			}
			w.WriteHeader(l.code)
			_, _ = io.WriteString(w, l.body)
			return
		}
		writeJSON(w, 200, redact(c))
	case strings.HasPrefix(r.URL.EscapedPath(), prefix) && r.Method == http.MethodDelete:
		// The id is the server URL, escaped; ArgoCD's default id type. Like
		// ArgoCD's gateway, a raw ':' in the id reads as a custom verb, so no
		// route matches: a plain-text 404 that never reaches the handler.
		id := strings.TrimPrefix(r.URL.EscapedPath(), prefix)
		if strings.Contains(id, ":") {
			http.Error(w, "Not Found", http.StatusNotFound)
			return
		}
		server, err := url.PathUnescape(id)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "bad cluster id"})
			return
		}
		if code := s.failDelete[server]; code != 0 {
			if !s.keepFailing {
				delete(s.failDelete, server)
			}
			writeJSON(w, code, map[string]any{"message": "injected delete failure"})
			return
		}
		if s.goneBeforeDelete[server] {
			delete(s.goneBeforeDelete, server)
			delete(s.clusters, server)
		}
		if _, ok := s.clusters[server]; !ok {
			if s.forbidMissing {
				writeJSON(w, http.StatusForbidden, map[string]any{"message": "permission denied", "code": 7})
				return
			}
			notFound(w, "cluster")
			return
		}
		delete(s.clusters, server)
		writeJSON(w, 200, map[string]any{})
	default:
		writeJSON(w, http.StatusNotImplemented, map[string]any{"message": "fake: " + r.Method + " " + r.URL.Path})
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.total++
	s.running++
	s.most = max(s.most, s.running)
	delay := s.delay
	gather := s.gather
	if gather != nil && s.running >= gather.n {
		gather.full()
	}
	held := false
	for _, name := range []string{about(r), "*"} {
		if method, ok := s.hang[name]; ok && (method == "" || method == r.Method) {
			held = true
		}
	}
	if held {
		s.hung++
		s.calls[r.Method+" "+r.URL.Path]++
	}
	onHang := s.onHang
	s.mu.Unlock()
	if held {
		if onHang != nil {
			onHang()
		}
		<-r.Context().Done()
		s.mu.Lock()
		s.running--
		s.mu.Unlock()
		return
	}
	if gather != nil {
		<-gather.open
	}
	time.Sleep(delay)
	defer func() { // runs after the unlock below
		s.mu.Lock()
		s.running--
		s.mu.Unlock()
	}()
	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/clusters" {
		s.mu.Lock()
		h := s.holdCreate
		s.holdCreate = nil
		s.mu.Unlock()
		if h != nil {
			// ArgoCD has the whole request before it works on it.
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			close(h.in)
			<-h.out
			defer close(h.done)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries[r.URL.Path] = r.URL.Query()
	s.calls[r.Method+" "+r.URL.Path]++
	if r.URL.Path == "/api/v1/clusters" || strings.HasPrefix(r.URL.Path, "/api/v1/clusters/") {
		call := r.Method + " " + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			call += "?" + r.URL.RawQuery
		}
		s.clusterCalls = append(s.clusterCalls, call)
	}
	for _, prefix := range s.proxy {
		if matches(r, prefix) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "<html><body><h1>404 Not Found</h1></body></html>")
			return
		}
	}
	for prefix, f := range s.fail {
		if matches(r, prefix) {
			delete(s.fail, prefix)
			body := map[string]any{"message": "injected failure"}
			if f.grpc != 0 {
				body["code"] = f.grpc
			}
			writeJSON(w, f.code, body)
			return
		}
	}
	if name := about(r); name != "" {
		if b, ok := s.broken[name]; ok && (b.method == "" || b.method == r.Method) {
			msg := fmt.Sprintf("cannot work on %s: read tcp 10.0.0.9:%d->10.0.0.10:6443: i/o timeout (fake)", name, 40000+s.total)
			writeJSON(w, b.code, map[string]any{"error": msg, "message": msg, "code": b.grpc})
			return
		}
	}
	if r.URL.Path == "/api/version" {
		writeJSON(w, 200, map[string]any{"Version": "v3.0.0+fake"})
		return
	}
	// Like ArgoCD 3.x: a request that may change state must say it is JSON,
	// even with no body (a CSRF guard).
	if r.Method != http.MethodGet && r.Header.Get("Content-Type") != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"message": "Invalid content type"})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+s.token {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "invalid session"})
		return
	}
	path := r.URL.Path
	switch {
	case path == "/api/v1/session/userinfo":
		writeJSON(w, 200, map[string]any{"loggedIn": true})
	case path == "/api/v1/clusters" || strings.HasPrefix(path, "/api/v1/clusters/"):
		s.serveClusters(w, r)
	case path == "/api/v1/projects" && r.Method == http.MethodPost:
		var body struct {
			Project api.AppProject `json:"project"`
			Upsert  bool           `json:"upsert"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		p := body.Project
		if old, ok := s.projects[p.Metadata.Name]; ok {
			if !body.Upsert && !reflect.DeepEqual(old.Spec, p.Spec) {
				writeJSON(w, http.StatusBadRequest, map[string]any{"message": "existing project spec is different, use upsert flag to force update", "code": 3})
				return
			}
			// Like ArgoCD: an upsert replaces the spec and keeps the
			// metadata, so it never adds a label.
			old.Spec = p.Spec
			p = old
		}
		s.projects[p.Metadata.Name] = p
		writeJSON(w, 200, p)
	case strings.HasPrefix(path, "/api/v1/projects/"):
		name := strings.TrimPrefix(path, "/api/v1/projects/")
		p, ok := s.projects[name]
		if later, found := s.afterRead[name]; found && r.Method == http.MethodGet {
			delete(s.afterRead, name)
			s.projects[name] = later
		}
		if !ok {
			notFound(w, "project")
			return
		}
		if r.Method == http.MethodDelete {
			delete(s.projects, name)
			writeJSON(w, 200, map[string]any{})
			return
		}
		writeJSON(w, 200, p)
	case path == "/api/v1/applications" && r.Method == http.MethodPost:
		var a api.Application
		_ = json.NewDecoder(r.Body).Decode(&a)
		if code, ok := s.reject[a.Metadata.Name]; ok {
			writeJSON(w, code, map[string]any{"message": "application spec is invalid: rejected by the fake"})
			return
		}
		// Like ArgoCD: without upsert=true, a create over an existing app
		// with another spec is refused.
		if old, ok := s.apps[a.Metadata.Name]; ok && r.URL.Query().Get("upsert") != "true" {
			ob, _ := json.Marshal(old.Spec)
			nb, _ := json.Marshal(a.Spec)
			if string(ob) != string(nb) {
				writeJSON(w, http.StatusBadRequest, map[string]any{"message": "existing application spec is different, use upsert flag to force update"})
				return
			}
		}
		a.Status = s.apps[a.Metadata.Name].Status
		s.apps[a.Metadata.Name] = a
		writeJSON(w, 200, a)
	case path == "/api/v1/applications" && r.Method == http.MethodGet:
		proj := r.URL.Query().Get("projects")
		var items []api.Application
		for _, a := range s.apps {
			if !s.hidden[a.Metadata.Name] && (proj == "" || a.Spec.Project == proj) {
				items = append(items, a)
			}
		}
		for _, a := range s.afterList {
			s.apps[a.Metadata.Name] = a
		}
		s.afterList = nil
		writeJSON(w, 200, map[string]any{"items": items})
	case strings.HasPrefix(path, "/api/v1/applications/") && strings.HasSuffix(path, "/managed-resources") && r.Method == http.MethodGet:
		name := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/applications/"), "/managed-resources")
		a, ok := s.apps[name]
		if p := r.URL.Query().Get("project"); ok && p != "" && a.Spec.Project != p {
			ok = false
		}
		if !ok {
			notFound(w, "application")
			return
		}
		items := s.managed[name]
		if items == nil {
			items = []api.ResourceDiff{}
		}
		writeJSON(w, 200, map[string]any{"items": items})
	case strings.HasPrefix(path, "/api/v1/applications/"):
		name := strings.TrimPrefix(path, "/api/v1/applications/")
		a, ok := s.apps[name]
		// Like ArgoCD: with ?project=, an app in another project is not found.
		if p := r.URL.Query().Get("project"); ok && p != "" && a.Spec.Project != p {
			ok = false
		}
		if !ok {
			notFound(w, "application")
			return
		}
		if r.Method == http.MethodDelete {
			cascade := r.URL.Query().Get("cascade") != "false"
			s.deletes = append(s.deletes, Delete{Name: name, Cascade: cascade})
			if !cascade && a.Metadata.DeletionTimestamp != nil {
				// Like ArgoCD: a delete without cascade first takes the cascade
				// finalizer away. Kubernetes then removes the application at
				// once, so the delete that follows does not find it.
				if s.keepFinalizer {
					writeJSON(w, 200, map[string]any{})
					return
				}
				delete(s.apps, name)
				notFound(w, "application")
				return
			}
			if s.slowDelete && cascade {
				if a.Metadata.DeletionTimestamp == nil {
					now := time.Now().UTC().Truncate(time.Second)
					a.Metadata.DeletionTimestamp = &now
					s.apps[name] = a
				}
			} else {
				delete(s.apps, name)
			}
			writeJSON(w, 200, map[string]any{})
			return
		}
		writeJSON(w, 200, a)
	default:
		writeJSON(w, http.StatusNotImplemented, map[string]any{"message": "fake: " + r.Method + " " + path})
	}
}
