// Package git is the built-in catalog source. It reads the files under one
// folder of one branch of a git repository.
//
// Nothing is kept between fetches and nothing is written to disk. Each Fetch
// first lists the refs of the remote. When the head of the branch equals
// since, it stops there and downloads nothing. Otherwise it downloads only
// the head commit of the branch (a single-branch, depth-1 fetch, like a
// shallow clone without a checkout) into new in-memory storage, reads the
// files and drops the storage. A force-pushed branch works like any other
// change. Each Fetch returns every regular file under the folder. Symlinks
// and submodules are skipped, not followed.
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
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/pktline"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/internal/limit"
)

// Timeout is the limit of one Fetch, the network part and the read together.
const Timeout = time.Minute

// The limits of one snapshot: the files Fetch returns. Over a limit, Fetch
// fails. They do not limit the download: the fetch gets the whole tree of
// the head commit, not only the path, into memory before the files are
// counted, and that memory is freed when Fetch returns. Tests change them.
var (
	maxFiles       = limit.Files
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

// Source reads catalog files from one branch of a git repository. It keeps
// no state between fetches, so Fetch is safe to call from more than one
// goroutine at a time.
type Source struct {
	o         Options
	https     bool
	url       string // safe to show: it has no user or password
	branchRef plumbing.ReferenceName
	remoteRef plumbing.ReferenceName
	auth      transport.AuthMethod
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
		branchRef: plumbing.NewBranchReferenceName(o.Branch),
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

// Fetch lists the refs of the remote. When the head of the branch equals
// since, it returns changed == false and no files, and downloads nothing.
// Otherwise it downloads the head commit and returns every regular file
// under the path.
func (s *Source) Fetch(ctx context.Context, since string) (adapter.CatalogSnapshot, bool, error) {
	if err := ctx.Err(); err != nil {
		return adapter.CatalogSnapshot{}, false, s.errorf("fetch: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()

	// 1. List the refs, into storage that is thrown away.
	remote := gogit.NewRemote(memory.NewStorage(), &gitconfig.RemoteConfig{Name: "origin", URLs: []string{s.o.URL}})
	refs, err := remote.ListContext(ctx, &gogit.ListOptions{Auth: s.auth, CABundle: s.o.CABundle})
	if err != nil {
		return adapter.CatalogSnapshot{}, false, s.remoteError(ctx, "list refs", err)
	}
	var head plumbing.Hash
	for _, r := range refs {
		if r.Name() == s.branchRef && r.Type() == plumbing.HashReference {
			head = r.Hash()
		}
	}
	if head.IsZero() {
		return adapter.CatalogSnapshot{}, false, s.errorf("branch %q not found", s.o.Branch)
	}
	if head.String() == since {
		return adapter.CatalogSnapshot{Revision: since}, false, nil
	}

	// 2. Download the head commit into new storage. The files come from the
	// ref this fetch got, not from the list, so a push between the 2 calls
	// does no harm.
	repo, err := gogit.Init(memory.NewStorage(), nil)
	if err != nil {
		return adapter.CatalogSnapshot{}, false, s.errorf("init: %v", err)
	}
	if _, err := repo.CreateRemote(&gitconfig.RemoteConfig{Name: "origin", URLs: []string{s.o.URL}}); err != nil {
		return adapter.CatalogSnapshot{}, false, s.errorf("init: %v", err)
	}
	spec := gitconfig.RefSpec(fmt.Sprintf("+%s:%s", s.branchRef, s.remoteRef))
	err = repo.FetchContext(ctx, &gogit.FetchOptions{
		RemoteName: "origin",
		RefSpecs:   []gitconfig.RefSpec{spec},
		Depth:      1,
		Force:      true,
		Tags:       gogit.NoTags,
		Auth:       s.auth,
		CABundle:   s.o.CABundle,
	})
	if err != nil {
		return adapter.CatalogSnapshot{}, false, s.remoteError(ctx, "fetch", err)
	}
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

// remoteError turns a go-git error from the list or fetch step into one
// with fixed text. It never holds text the server sent: go-git puts the body
// of a 401, 403 or 404, an ERR line, a sideband error message and lines it
// could not parse into its errors, and a server may echo the token, its
// base64 form or a session there. step is "list refs" or "fetch".
func (s *Source) remoteError(ctx context.Context, step string, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return s.errorf("%s %s: %w", step, s.url, cerr)
	}
	code := func(c int) string {
		if s.https {
			return fmt.Sprintf(" (%d)", c)
		}
		return ""
	}
	// plumbing.UnexpectedError has no Unwrap; look inside it by hand.
	for i := 0; i < 8; i++ {
		var unexpected *plumbing.UnexpectedError
		if !errors.As(err, &unexpected) {
			break
		}
		err = unexpected.Err
	}
	var (
		msg        string
		status     *githttp.Err
		errLine    *pktline.ErrorLine
		badData    *packp.ErrUnexpectedData
		opErr      *net.OpError
		dnsErr     *net.DNSError
		unknownCA  x509.UnknownAuthorityError
		badCert    x509.CertificateInvalidError
		badHost    x509.HostnameError
		verifyCert *tls.CertificateVerificationError
	)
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
	case errors.As(err, &errLine):
		msg = "the server sent an error"
	case errors.As(err, &badData):
		msg = "the server answer is not a git answer"
	case errors.As(err, &unknownCA), errors.As(err, &badCert), errors.As(err, &badHost), errors.As(err, &verifyCert):
		msg = "the TLS certificate of the server is not trusted"
	case errors.As(err, &dnsErr):
		msg = "cannot find the host"
	case errors.As(err, &opErr):
		msg = fmt.Sprintf("cannot reach the server (%s)", opErr.Op)
	default:
		msg = fmt.Sprintf("failed (%T)", innermost(err))
	}
	return s.errorf("%s %s: %s", step, s.url, msg)
}

// innermost is the last error in the Unwrap chain of err.
func innermost(err error) error {
	for i := 0; i < 32; i++ {
		next := errors.Unwrap(err)
		if next == nil {
			break
		}
		err = next
	}
	return err
}
