// Package git is the built-in catalog source. It reads the files under one
// folder of one branch of a git repository.
//
// The repository is kept in memory, never on disk. The first Fetch gets only
// the head commit of the branch (a single-branch, depth-1 fetch, like a
// shallow clone without a checkout). A later Fetch gets the new head the same
// way, so a force-pushed branch works too. Each Fetch returns every regular
// file under the folder. Symlinks and submodules are skipped, not followed.
//
// URLs are https:// or file:// only. An https token is sent as the basic-auth
// password; it is never put in the URL, and a URL with a user or password in
// it is refused. ssh and plain http are not supported.
//
// file:// is for tests and local use: go-git runs the git binary
// (git-upload-pack) for it, so it needs git installed. The container image
// has no git binary and needs https.
//
// The source only returns files. The core parses, checks and applies them.
package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"

	gogit "github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Timeout is the limit of one Fetch, the network part and the read together.
const Timeout = time.Minute

// The limits of one snapshot. Over a limit, Fetch fails: a very large
// repository must not use up the memory. Tests change them.
var (
	maxFiles       = 10000
	maxBytes int64 = 32 << 20
)

// maxDepth is the deepest folder Fetch reads.
const maxDepth = 64

// Options configures a Source.
type Options struct {
	Name string
	// URL is https://host/... or file:///path. It may not hold a user, a
	// password, a query or a fragment.
	URL string
	// Branch is the branch to read. The default is "main".
	Branch string
	// Path is the folder in the repository to read; "" is the root. A
	// leading or trailing "/" is removed. "." and ".." parts are refused.
	Path string
	// Token is sent as the basic-auth password, for https only.
	Token string
	// CABundle is extra PEM CA certificates to trust for https, next to the
	// system ones. The config file does not set it; tests and private builds
	// may.
	CABundle []byte
}

// Source reads catalog files from one branch of a git repository.
type Source struct {
	o         Options
	https     bool
	url       string // safe to show: it has no user or password
	remoteRef plumbing.ReferenceName
	auth      transport.AuthMethod

	mu   sync.Mutex
	repo *gogit.Repository
}

// New checks the options and makes a source. It does not reach the
// repository. Its errors never hold the token or the URL.
func New(o Options) (*Source, error) {
	if o.Name == "" {
		return nil, errors.New("catalog git: a source needs a name")
	}
	fail := func(format string, a ...any) (*Source, error) {
		return nil, fmt.Errorf("catalog git %q: %s", o.Name, fmt.Sprintf(format, a...))
	}
	u, err := url.Parse(o.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "file") {
		return fail("url must start with https:// or file:// (ssh and http are not supported)")
	}
	if u.User != nil {
		return fail("url must not hold a user or password; give the token with token_env")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fail("url must not hold a query or a fragment")
	}
	if u.Scheme == "https" && u.Host == "" {
		return fail("an https url needs a host")
	}
	if u.Scheme == "file" && (u.Host != "" || u.Path == "") {
		return fail("a file url needs a path, as in file:///srv/catalog")
	}
	if u.Scheme == "file" && o.Token != "" {
		return fail("a token is only for https urls")
	}
	if o.Path, err = CleanPath(o.Path); err != nil {
		return fail("%v", err)
	}
	if o.Branch == "" {
		o.Branch = "main"
	}
	if plumbing.NewBranchReferenceName(o.Branch).Validate() != nil {
		return fail("branch %q is not a valid branch name", o.Branch)
	}
	s := &Source{
		o:         o,
		https:     u.Scheme == "https",
		url:       u.String(),
		remoteRef: plumbing.NewRemoteReferenceName("origin", o.Branch),
	}
	if o.Token != "" {
		s.auth = &githttp.BasicAuth{Username: "x-access-token", Password: o.Token}
	}
	return s, nil
}

// CleanPath removes a leading and trailing "/" from a folder path and
// refuses empty, "." and ".." parts. "" is the root.
func CleanPath(p string) (string, error) {
	p = strings.Trim(p, "/")
	if p == "" {
		return "", nil
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || strings.Contains(part, `\`) {
			return "", errors.New(`path must be a folder inside the repository, with no empty, "." or ".." parts`)
		}
	}
	return p, nil
}

// Name is the configured name.
func (s *Source) Name() string { return s.o.Name }

// Fetch gets the head of the branch. When it equals since, it returns
// changed == false and no files. Otherwise it returns every regular file
// under the path.
func (s *Source) Fetch(ctx context.Context, since string) (adapter.CatalogSnapshot, bool, error) {
	if err := ctx.Err(); err != nil {
		return adapter.CatalogSnapshot{}, false, s.errorf("fetch: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()

	repo := s.repo
	if repo == nil {
		var err error
		if repo, err = s.newRepo(); err != nil {
			return adapter.CatalogSnapshot{}, false, err
		}
	}
	spec := gitconfig.RefSpec(fmt.Sprintf("+%s:%s", plumbing.NewBranchReferenceName(s.o.Branch), s.remoteRef))
	err := repo.FetchContext(ctx, &gogit.FetchOptions{
		RemoteName: "origin",
		RefSpecs:   []gitconfig.RefSpec{spec},
		Depth:      1,
		Force:      true,
		Tags:       gogit.NoTags,
		Auth:       s.auth,
		CABundle:   s.o.CABundle,
	})
	if err != nil && !errors.Is(err, gogit.NoErrAlreadyUpToDate) {
		return adapter.CatalogSnapshot{}, false, s.fetchError(ctx, err)
	}
	// Keep the repository only after a good fetch, so a failed first fetch
	// leaves nothing half done.
	s.repo = repo
	ref, err := repo.Storer.Reference(s.remoteRef)
	if err != nil {
		return adapter.CatalogSnapshot{}, false, s.errorf("branch %q not found", s.o.Branch)
	}
	rev := ref.Hash().String()
	if rev == since {
		return adapter.CatalogSnapshot{Revision: rev}, false, nil
	}
	files, err := s.read(ctx, repo, ref.Hash())
	if err != nil {
		return adapter.CatalogSnapshot{}, false, err
	}
	return adapter.CatalogSnapshot{Revision: rev, Files: files}, true, nil
}

// newRepo makes an empty in-memory repository with the remote "origin".
func (s *Source) newRepo() (*gogit.Repository, error) {
	repo, err := gogit.Init(memory.NewStorage(), nil)
	if err != nil {
		return nil, s.errorf("init: %v", err)
	}
	if _, err := repo.CreateRemote(&gitconfig.RemoteConfig{Name: "origin", URLs: []string{s.o.URL}}); err != nil {
		return nil, s.errorf("init: %v", err)
	}
	return repo, nil
}

// read returns the regular files under the path of commit h.
func (s *Source) read(ctx context.Context, repo *gogit.Repository, h plumbing.Hash) ([]adapter.CatalogFile, error) {
	commit, err := repo.CommitObject(h)
	if err != nil {
		return nil, s.errorf("read commit %s: %v", h, err)
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, s.errorf("read commit %s: %v", h, err)
	}
	if s.o.Path != "" {
		e, err := tree.FindEntry(s.o.Path)
		if err != nil || e.Mode != filemode.Dir {
			return nil, s.errorf("path %q is not a folder in revision %s", s.o.Path, h)
		}
		if tree, err = object.GetTree(repo.Storer, e.Hash); err != nil {
			return nil, s.errorf("path %q: %v", s.o.Path, err)
		}
	}
	w := walker{ctx: ctx, repo: repo, files: []adapter.CatalogFile{}}
	if err := w.walk(tree, "", 0); err != nil {
		return nil, s.errorf("revision %s: %w", h, err)
	}
	if len(w.files) == 0 {
		return nil, s.errorf("no files under path %q in revision %s", s.o.Path, h)
	}
	return w.files, nil
}

// walker collects the regular files of a tree. Unlike go-git's TreeWalker,
// it fails on a missing tree instead of stopping early.
type walker struct {
	ctx   context.Context
	repo  *gogit.Repository
	files []adapter.CatalogFile
	bytes int64
}

func (w *walker) walk(tree *object.Tree, dir string, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("folders are deeper than %d", maxDepth)
	}
	for _, e := range tree.Entries {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		if e.Name == "" || e.Name == "." || e.Name == ".." || strings.ContainsAny(e.Name, `/\`) {
			return fmt.Errorf("bad file name %q in folder %q", e.Name, dir)
		}
		name := e.Name
		if dir != "" {
			name = dir + "/" + e.Name
		}
		switch e.Mode {
		case filemode.Dir:
			sub, err := object.GetTree(w.repo.Storer, e.Hash)
			if err != nil {
				return fmt.Errorf("folder %q: %v", name, err)
			}
			if err := w.walk(sub, name, depth+1); err != nil {
				return err
			}
		case filemode.Regular, filemode.Executable, filemode.Deprecated:
			if err := w.add(name, e.Hash); err != nil {
				return err
			}
		default:
			// A symlink or a submodule: skipped, not followed.
		}
	}
	return nil
}

func (w *walker) add(name string, h plumbing.Hash) error {
	if len(w.files) >= maxFiles {
		return fmt.Errorf("more than %d files; the limit is %d files", maxFiles, maxFiles)
	}
	blob, err := object.GetBlob(w.repo.Storer, h)
	if err != nil {
		return fmt.Errorf("file %q: %v", name, err)
	}
	w.bytes += blob.Size
	if w.bytes > maxBytes {
		return fmt.Errorf("more than %d bytes; the limit is %d bytes", maxBytes, maxBytes)
	}
	r, err := blob.Reader()
	if err != nil {
		return fmt.Errorf("file %q: %v", name, err)
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, blob.Size))
	if err != nil {
		return fmt.Errorf("file %q: %v", name, err)
	}
	w.files = append(w.files, adapter.CatalogFile{Path: name, Data: data})
	return nil
}

// errorf makes an error with the source name in front. The text has no
// token: callers never pass it one.
func (s *Source) errorf(format string, a ...any) error {
	return fmt.Errorf("catalog git %q: %w", s.o.Name, fmt.Errorf(format, a...))
}

// fetchError turns a go-git fetch error into one that holds no token and no
// body of an answer: go-git puts the body of a 401, 403 or 404 in its error,
// and a server may echo the token there.
func (s *Source) fetchError(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return s.errorf("fetch %s: %w", s.url, cerr)
	}
	code := func(c int) string {
		if s.https {
			return fmt.Sprintf(" (%d)", c)
		}
		return ""
	}
	var msg string
	var unexpected *plumbing.UnexpectedError
	var status *githttp.Err
	switch {
	case errors.Is(err, transport.ErrAuthenticationRequired):
		msg = "authentication required" + code(401)
	case errors.Is(err, transport.ErrAuthorizationFailed):
		msg = "authorization failed" + code(403)
	case errors.Is(err, transport.ErrRepositoryNotFound):
		msg = "repository not found" + code(404)
	case errors.Is(err, transport.ErrEmptyRemoteRepository):
		msg = "the repository is empty"
	case errors.Is(err, gogit.NoMatchingRefSpecError{}):
		msg = fmt.Sprintf("branch %q not found", s.o.Branch)
	case errors.As(err, &status):
		msg = fmt.Sprintf("the server answered %d", status.StatusCode())
	case errors.As(err, &unexpected) && errors.As(unexpected.Err, &status):
		msg = fmt.Sprintf("the server answered %d", status.StatusCode())
	default:
		msg = err.Error()
		if s.o.Token != "" {
			msg = strings.ReplaceAll(msg, s.o.Token, "<redacted>")
		}
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
	}
	return s.errorf("fetch %s: %s", s.url, msg)
}
