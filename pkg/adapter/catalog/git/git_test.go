package git

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

// entry is one tree entry the test repo writes.
type entry struct {
	mode filemode.FileMode
	data string
	hash plumbing.Hash // for a submodule only
}

func file(data string) entry { return entry{mode: filemode.Regular, data: data} }

// testRepo is a bare repository on disk. It writes commits through go-git
// and is read through a file:// URL. It is also a conformance.Publisher:
// Publish writes the files under prefix, keeps extra outside it, and commits
// to branch.
type testRepo struct {
	t      *testing.T
	dir    string
	repo   *gogit.Repository
	branch string
	prefix string
	extra  map[string]entry
	n      int
}

func newTestRepo(t *testing.T) *testRepo {
	t.Helper()
	dir := t.TempDir()
	r, err := gogit.PlainInit(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	return &testRepo{t: t, dir: dir, repo: r, branch: "main"}
}

func (r *testRepo) url() string { return "file://" + r.dir }

func (r *testRepo) store(enc interface {
	Encode(o plumbing.EncodedObject) error
}) plumbing.Hash {
	r.t.Helper()
	o := r.repo.Storer.NewEncodedObject()
	if err := enc.Encode(o); err != nil {
		r.t.Fatal(err)
	}
	h, err := r.repo.Storer.SetEncodedObject(o)
	if err != nil {
		r.t.Fatal(err)
	}
	return h
}

func (r *testRepo) blob(data string) plumbing.Hash {
	r.t.Helper()
	o := r.repo.Storer.NewEncodedObject()
	o.SetType(plumbing.BlobObject)
	w, err := o.Writer()
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := w.Write([]byte(data)); err != nil {
		r.t.Fatal(err)
	}
	_ = w.Close()
	h, err := r.repo.Storer.SetEncodedObject(o)
	if err != nil {
		r.t.Fatal(err)
	}
	return h
}

// tree writes files (path -> entry) as nested trees and returns the root.
func (r *testRepo) tree(files map[string]entry) plumbing.Hash {
	sub := map[string]map[string]entry{}
	var entries []object.TreeEntry
	for p, e := range files {
		if i := strings.IndexByte(p, '/'); i >= 0 {
			if sub[p[:i]] == nil {
				sub[p[:i]] = map[string]entry{}
			}
			sub[p[:i]][p[i+1:]] = e
			continue
		}
		h := e.hash
		if e.mode != filemode.Submodule {
			h = r.blob(e.data)
		}
		entries = append(entries, object.TreeEntry{Name: p, Mode: e.mode, Hash: h})
	}
	for d, fs := range sub {
		entries = append(entries, object.TreeEntry{Name: d, Mode: filemode.Dir, Hash: r.tree(fs)})
	}
	key := func(e object.TreeEntry) string {
		if e.Mode == filemode.Dir {
			return e.Name + "/"
		}
		return e.Name
	}
	sort.Slice(entries, func(i, j int) bool { return key(entries[i]) < key(entries[j]) })
	return r.store(&object.Tree{Entries: entries})
}

// commit commits files to branch. With keepHistory the commit's parent is
// the branch head; without it the commit has no parent, as after a force
// push.
func (r *testRepo) commit(branch string, files map[string]entry, keepHistory bool) string {
	r.t.Helper()
	r.n++
	sig := object.Signature{Name: "test", Email: "test@example.com", When: time.Unix(1700000000, 0)}
	c := &object.Commit{Author: sig, Committer: sig, Message: "commit " + strconv.Itoa(r.n), TreeHash: r.tree(files)}
	ref := plumbing.NewBranchReferenceName(branch)
	if keepHistory {
		if head, err := r.repo.Storer.Reference(ref); err == nil {
			c.ParentHashes = []plumbing.Hash{head.Hash()}
		}
	}
	h := r.store(c)
	if err := r.repo.Storer.SetReference(plumbing.NewHashReference(ref, h)); err != nil {
		r.t.Fatal(err)
	}
	return h.String()
}

func (r *testRepo) Publish(files map[string]string) string {
	all := map[string]entry{}
	for p, e := range r.extra {
		all[p] = e
	}
	for p, d := range files {
		if r.prefix != "" {
			p = r.prefix + "/" + p
		}
		all[p] = file(d)
	}
	return r.commit(r.branch, all, true)
}

func mustNew(t *testing.T, o Options) *Source {
	t.Helper()
	if o.Name == "" {
		o.Name = "git-test"
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func paths(files []adapter.CatalogFile) map[string]string {
	out := map[string]string{}
	for _, f := range files {
		out[f.Path] = string(f.Data)
	}
	return out
}

func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestGitConformance(t *testing.T) {
	conformance.CatalogSource(t, func(t *testing.T) (adapter.CatalogSource, conformance.Publisher) {
		r := newTestRepo(t)
		r.prefix = "catalog"
		r.extra = map[string]entry{"README.md": file("not in the catalog\n")}
		return mustNew(t, Options{URL: r.url(), Path: "catalog"}), r
	})
}

func TestGitPathPrefix(t *testing.T) {
	r := newTestRepo(t)
	rev := r.commit("main", map[string]entry{
		"catalog/addons/a/addon.yaml":             file("a"),
		"catalogue/x.yaml":                        file("x"),
		"catalog.yaml":                            file("c"),
		"other/catalog/y.yaml":                    file("y"),
		"deep/nested/catalog/addons/b/addon.yaml": file("b"),
	}, true)
	for path, want := range map[string]map[string]string{
		"catalog":               {"addons/a/addon.yaml": "a"},
		"/deep/nested/catalog/": {"addons/b/addon.yaml": "b"},
		"deep/nested":           {"catalog/addons/b/addon.yaml": "b"},
		"":                      {"catalog/addons/a/addon.yaml": "a", "catalogue/x.yaml": "x", "catalog.yaml": "c", "other/catalog/y.yaml": "y", "deep/nested/catalog/addons/b/addon.yaml": "b"},
	} {
		snap, changed, err := mustNew(t, Options{URL: r.url(), Path: path}).Fetch(context.Background(), "")
		if err != nil || !changed || snap.Revision != rev {
			t.Errorf("path %q: changed = %v, revision = %q, err = %v", path, changed, snap.Revision, err)
			continue
		}
		if got := paths(snap.Files); !sameMap(got, want) {
			t.Errorf("path %q: files = %v, want %v", path, got, want)
		}
	}
	for _, path := range []string{"missing", "catalog.yaml", "catalog/addons/a/addon.yaml"} {
		if _, _, err := mustNew(t, Options{URL: r.url(), Path: path}).Fetch(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "path") {
			t.Errorf("path %q that is not a folder: err = %v, want an error about the path", path, err)
		}
	}
}

func TestGitBranch(t *testing.T) {
	r := newTestRepo(t)
	mainRev := r.commit("main", map[string]entry{"a.yaml": file("main")}, true)
	relRev := r.commit("release", map[string]entry{"b.yaml": file("release")}, true)
	snap, _, err := mustNew(t, Options{URL: r.url(), Branch: "release"}).Fetch(context.Background(), "")
	if err != nil || snap.Revision != relRev || !sameMap(paths(snap.Files), map[string]string{"b.yaml": "release"}) {
		t.Errorf("branch release: %+v, %v", snap, err)
	}
	snap, _, err = mustNew(t, Options{URL: r.url()}).Fetch(context.Background(), "")
	if err != nil || snap.Revision != mainRev || !sameMap(paths(snap.Files), map[string]string{"a.yaml": "main"}) {
		t.Errorf("default branch: %+v, %v", snap, err)
	}
	if _, _, err := mustNew(t, Options{URL: r.url(), Branch: "nope"}).Fetch(context.Background(), ""); err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("missing branch: err = %v, want an error that names the branch", err)
	}
}

func TestGitEmptyRepo(t *testing.T) {
	r := newTestRepo(t)
	snap, _, err := mustNew(t, Options{URL: r.url()}).Fetch(context.Background(), "")
	if err == nil {
		t.Errorf("an empty repository gave %+v and no error", snap)
	}
}

func TestGitForcePush(t *testing.T) {
	r := newTestRepo(t)
	s := mustNew(t, Options{URL: r.url()})
	rev1 := r.commit("main", map[string]entry{"a.yaml": file("1")}, true)
	if _, _, err := s.Fetch(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	rev2 := r.commit("main", map[string]entry{"a.yaml": file("2")}, true)
	if snap, _, err := s.Fetch(context.Background(), rev1); err != nil || snap.Revision != rev2 {
		t.Fatalf("second fetch: %+v, %v", snap, err)
	}
	// A force push: a new history with no link to rev1 or rev2.
	rev3 := r.commit("main", map[string]entry{"b.yaml": file("3")}, false)
	snap, changed, err := s.Fetch(context.Background(), rev2)
	if err != nil || !changed || snap.Revision != rev3 || !sameMap(paths(snap.Files), map[string]string{"b.yaml": "3"}) {
		t.Fatalf("fetch after a force push: %+v, %v, %v", snap, changed, err)
	}
	if snap, changed, err := s.Fetch(context.Background(), rev3); err != nil || changed || snap.Files != nil || snap.Revision != rev3 {
		t.Errorf("unchanged after a force push: %+v, %v, %v", snap, changed, err)
	}
}

func TestGitSkipsSymlinksAndSubmodules(t *testing.T) {
	r := newTestRepo(t)
	r.commit("main", map[string]entry{
		"addons/a/addon.yaml": file("a"),
		"addons/a/link.yaml":  {mode: filemode.Symlink, data: "addon.yaml"},
		"addons/up":           {mode: filemode.Symlink, data: "../.."},
		"addons/sub":          {mode: filemode.Submodule, hash: plumbing.NewHash("0123456789abcdef0123456789abcdef01234567")},
		"addons/run.sh":       {mode: filemode.Executable, data: "x"},
	}, true)
	snap, _, err := mustNew(t, Options{URL: r.url()}).Fetch(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"addons/a/addon.yaml": "a", "addons/run.sh": "x"}
	if got := paths(snap.Files); !sameMap(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
}

func TestGitLimits(t *testing.T) {
	oldFiles, oldBytes := maxFiles, maxBytes
	t.Cleanup(func() { maxFiles, maxBytes = oldFiles, oldBytes })
	r := newTestRepo(t)
	r.commit("main", map[string]entry{"a": file("12345"), "b": file("12345"), "c": file("12345")}, true)

	maxFiles, maxBytes = 3, 15
	if _, _, err := mustNew(t, Options{URL: r.url()}).Fetch(context.Background(), ""); err != nil {
		t.Errorf("at the limits: %v", err)
	}
	maxFiles, maxBytes = 2, 1000
	if _, _, err := mustNew(t, Options{URL: r.url()}).Fetch(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "files") {
		t.Errorf("too many files: err = %v", err)
	}
	maxFiles, maxBytes = 1000, 14
	if _, _, err := mustNew(t, Options{URL: r.url()}).Fetch(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("too many bytes: err = %v", err)
	}
}

func TestGitDefaultLimits(t *testing.T) {
	if maxFiles != 10000 || maxBytes != 32<<20 {
		t.Errorf("limits = %d files, %d bytes; want 10000 and 32 MiB", maxFiles, maxBytes)
	}
}

func TestGitRejectsSSHURL(t *testing.T) {
	for _, u := range []string{
		"ssh://git@example.com/catalog.git",
		"git@example.com:org/catalog.git",
		"http://example.com/catalog.git",
		"ftp://example.com/catalog.git",
		"example.com/catalog.git",
		"https:///catalog.git",
		"file://",
		"",
	} {
		if _, err := New(Options{Name: "c", URL: u}); err == nil {
			t.Errorf("url %q was accepted", u)
		}
	}
	for _, u := range []string{"https://example.com/catalog.git", "file:///tmp/catalog"} {
		if _, err := New(Options{Name: "c", URL: u}); err != nil {
			t.Errorf("url %q: %v", u, err)
		}
	}
}

func TestGitNewErrors(t *testing.T) {
	ok := "https://example.com/catalog.git"
	for name, c := range map[string]struct {
		o    Options
		want string
	}{
		"no name":           {Options{URL: ok}, "name"},
		"password in url":   {Options{Name: "c", URL: "https://user:hunter2@example.com/c.git"}, "token"},
		"user in url":       {Options{Name: "c", URL: "https://user@example.com/c.git"}, "token"},
		"query in url":      {Options{Name: "c", URL: "https://example.com/c.git?private_token=hunter2"}, "query"},
		"fragment in url":   {Options{Name: "c", URL: "https://example.com/c.git#hunter2"}, "fragment"},
		"token on file url": {Options{Name: "c", URL: "file:///tmp/c", Token: "hunter2"}, "https"},
		"dot dot path":      {Options{Name: "c", URL: ok, Path: "a/../b"}, "path"},
		"dot path":          {Options{Name: "c", URL: ok, Path: "./a"}, "path"},
		"empty part path":   {Options{Name: "c", URL: ok, Path: "a//b"}, "path"},
		"bad branch":        {Options{Name: "c", URL: ok, Branch: "a..b"}, "branch"},
		"dash branch":       {Options{Name: "c", URL: ok, Branch: "-x"}, "branch"},
		"space branch":      {Options{Name: "c", URL: ok, Branch: "a b"}, "branch"},
	} {
		_, err := New(c.o)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the error holds the secret: %v", name, err)
		}
	}
	s, err := New(Options{Name: "c", URL: ok, Path: "/catalog/"})
	if err != nil || s.o.Path != "catalog" || s.o.Branch != "main" {
		t.Errorf("defaults: %+v, %v", s, err)
	}
}

func TestGitTokenNotInError(t *testing.T) {
	const token = "s3cr3t-t0ken-value"
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
		var mu sync.Mutex
		var users, passwords []string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, p, _ := r.BasicAuth()
			mu.Lock()
			users, passwords = append(users, u), append(passwords, p)
			mu.Unlock()
			w.WriteHeader(code)
			_, _ = w.Write([]byte("bad token " + token))
		}))
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		s := mustNew(t, Options{URL: srv.URL + "/org/catalog.git", Token: token, CABundle: ca})
		_, _, err := s.Fetch(context.Background(), "")
		srv.Close()
		if err == nil {
			t.Errorf("%d: no error", code)
			continue
		}
		if strings.Contains(err.Error(), token) {
			t.Errorf("%d: the error holds the token: %v", code, err)
		}
		if !strings.Contains(err.Error(), strconv.Itoa(code)) {
			t.Errorf("%d: the error does not name the status code: %v", code, err)
		}
		mu.Lock()
		if len(passwords) == 0 || passwords[0] != token || users[0] == "" {
			t.Errorf("%d: basic auth = %q / %d passwords, want the token as the password", code, users, len(passwords))
		}
		mu.Unlock()
	}
}

// TestGitRedirectDropsTheToken checks that a redirect to another host does not
// get the token: neither the redirected request nor a later one of the fetch.
func TestGitRedirectDropsTheToken(t *testing.T) {
	const token = "s3cr3t-t0ken-value"
	var mu sync.Mutex
	var first, other []string // the Authorization header of each request
	note := func(to *[]string, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		*to = append(*to, r.Header.Get("Authorization"))
	}
	r := newTestRepo(t)
	r.Publish(map[string]string{"addons/a/addon.yaml": "x"})
	target, _, _ := newGitHTTPServer(t, filepath.Dir(r.dir))
	b := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		note(&other, req)
		target.Config.Handler.ServeHTTP(w, req)
	}))
	defer b.Close()
	a := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		note(&first, req)
		http.Redirect(w, req, b.URL+req.URL.RequestURI(), http.StatusFound)
	}))
	defer a.Close()
	var ca []byte
	for _, s := range []*httptest.Server{a, b} {
		ca = append(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})...)
	}
	s := mustNew(t, Options{URL: a.URL + "/" + filepath.Base(r.dir), Token: token, CABundle: ca})
	_, _, err := s.Fetch(context.Background(), "")
	mu.Lock()
	defer mu.Unlock()
	if len(first) == 0 || first[0] == "" {
		t.Fatalf("the first host got no token (%d requests), so this test proves nothing: %v", len(first), err)
	}
	if len(other) == 0 {
		t.Fatalf("the redirect was not followed, so this test proves nothing: %v", err)
	}
	for i, h := range other {
		if h != "" {
			t.Errorf("request %d to the other host has an Authorization header", i)
		}
	}
}

// pkt encodes one git pkt-line.
func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

// TestGitServerTextNotInError checks that text a server sends in a 200
// answer (an ERR line, a sideband error, lines that are not git) never
// reaches the error: it may echo the token, its base64 form or a session.
func TestGitServerTextNotInError(t *testing.T) {
	const token = "s3cr3t-t0ken-value"
	const session = "SESSIONSECRET"
	const hash = "0123456789abcdef0123456789abcdef01234567"
	advert := func(caps string) string {
		return pkt("# service=git-upload-pack\n") + "0000" + pkt(hash+" refs/heads/main\x00"+caps+"\n") + "0000"
	}
	for name, c := range map[string]struct {
		refs func(echo string) string // the body of GET info/refs
		pack func(echo string) string // the body of POST git-upload-pack
	}{
		"ERR line": {refs: func(e string) string { return pkt("ERR denied, " + e + "\n") }},
		"ERR line after the service line": {refs: func(e string) string {
			return pkt("# service=git-upload-pack\n") + "0000" + pkt("ERR denied, "+e+"\n")
		}},
		"garbage pkt-line": {refs: func(e string) string {
			return pkt("# service=git-upload-pack\n") + "0000" + pkt("garbage line "+e+"\n")
		}},
		"not git at all": {refs: func(e string) string { return "<html>" + e + "</html>" }},
		"sideband error": {
			refs: func(string) string { return advert("side-band-64k shallow") },
			pack: func(e string) string {
				return pkt("shallow "+hash+"\n") + "0000" + pkt("NAK\n") + pkt("\x03error "+e+"\n")
			},
		},
		"garbage pack answer": {
			refs: func(string) string { return advert("side-band-64k shallow") },
			pack: func(e string) string { return "garbage " + e },
		},
	} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			echo := "header was " + r.Header.Get("Authorization") + " session=" + session + " token=" + token
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
				_, _ = io.WriteString(w, c.refs(echo))
				return
			}
			w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
			if c.pack == nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, c.pack(echo))
		}))
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		s := mustNew(t, Options{URL: srv.URL + "/org/catalog.git", Token: token, CABundle: ca})
		_, _, err := s.Fetch(context.Background(), "")
		srv.Close()
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		t.Logf("%s: %v", name, err)
		for _, secret := range []string{token, session, base64.StdEncoding.EncodeToString([]byte(token)),
			base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token)), "header was"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error holds %q: %v", name, secret, err)
			}
		}
	}
}

// countingServer serves a repository over https with git http-backend and
// counts the requests by kind.
type countingServer struct {
	mu          sync.Mutex
	lists, pack int
}

func newGitHTTPServer(t *testing.T, root string) (*httptest.Server, *countingServer, []byte) {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skipf("git is not installed: %v", err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	cs := &countingServer{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cs.mu.Lock()
		if strings.HasSuffix(r.URL.Path, "/info/refs") {
			cs.lists++
		} else if strings.HasSuffix(r.URL.Path, "/git-upload-pack") {
			cs.pack++
		}
		cs.mu.Unlock()
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, cs, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

func (c *countingServer) counts() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lists, c.pack
}

// TestGitKeepsNoState checks that a Fetch keeps nothing: each changed Fetch
// downloads again into new storage, and a Fetch with the current revision
// only lists the refs.
func TestGitKeepsNoState(t *testing.T) {
	r := newTestRepo(t)
	rev := r.commit("main", map[string]entry{"a.yaml": file("1")}, true)
	srv, cs, ca := newGitHTTPServer(t, filepath.Dir(r.dir))
	s := mustNew(t, Options{URL: srv.URL + "/" + filepath.Base(r.dir), CABundle: ca})

	for i := 1; i <= 2; i++ {
		snap, changed, err := s.Fetch(context.Background(), "")
		if err != nil || !changed || snap.Revision != rev || !sameMap(paths(snap.Files), map[string]string{"a.yaml": "1"}) {
			t.Fatalf("fetch %d: %+v, %v, %v", i, snap, changed, err)
		}
		if _, pack := cs.counts(); pack != i {
			t.Errorf("after fetch %d: %d pack downloads, want %d (nothing may be kept between fetches)", i, pack, i)
		}
	}
	lists, pack := cs.counts()
	snap, changed, err := s.Fetch(context.Background(), rev)
	if err != nil || changed || snap.Files != nil || snap.Revision != rev {
		t.Fatalf("unchanged fetch: %+v, %v, %v", snap, changed, err)
	}
	if l, p := cs.counts(); l != lists+1 || p != pack {
		t.Errorf("unchanged fetch made %d ref lists and %d pack downloads, want 1 and 0", l-lists, p-pack)
	}
	// A force push is read like any other change.
	rev2 := r.commit("main", map[string]entry{"b.yaml": file("2")}, false)
	snap, changed, err = s.Fetch(context.Background(), rev)
	if err != nil || !changed || snap.Revision != rev2 || !sameMap(paths(snap.Files), map[string]string{"b.yaml": "2"}) {
		t.Errorf("fetch after a force push: %+v, %v, %v", snap, changed, err)
	}
}
