// Package argocd is a small REST client for the ArgoCD API.
package argocd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

var (
	// ErrNotFound means ArgoCD itself said that the object does not exist: a
	// 404 with gRPC code NotFound. A 404 from a proxy or an ingress in front
	// of it is ErrUnavailable. A list never answers it.
	ErrNotFound     = errors.New("argocd: not found")
	ErrUnauthorized = errors.New("argocd: unauthorized")
	// ErrUnavailable means there is no answer from ArgoCD that can be used:
	// the network failed, something in front of ArgoCD answered (a redirect,
	// for example), the answer was cut or is not JSON, or ArgoCD failed
	// (ErrServer).
	ErrUnavailable = errors.New("argocd: unavailable")
	// ErrServer means ArgoCD itself answered that it failed or is too busy: a
	// 5xx or 429 with a gRPC code. It is an ErrUnavailable too.
	ErrServer = fmt.Errorf("argocd: server error: %w", ErrUnavailable)
	// ErrTimeout means there was no answer in time: our client stopped waiting
	// while its caller still did, or a proxy answered 504. ArgoCD can be fine
	// and wait for a cluster. It is an ErrUnavailable too.
	ErrTimeout = fmt.Errorf("argocd: no answer in time: %w", ErrUnavailable)
	// ErrTargetUnreachable means ArgoCD answered, but could not reach the
	// target cluster's API server (a cluster create or update). It is a
	// problem of that one cluster, not of ArgoCD.
	ErrTargetUnreachable = errors.New("argocd: target cluster unreachable")
)

// Error carries ArgoCD's status and message.
type Error struct {
	Status  int
	Message string
	kind    error
	// argoBody is true when the body was ArgoCD's JSON error, not the text
	// of a proxy in front of it.
	argoBody bool
	// code is the gRPC code in ArgoCD's JSON error, or 0 when the body has
	// none. A gateway in front of ArgoCD may answer JSON too, but without it.
	code int
}

func (e *Error) Error() string {
	if e.Status == http.StatusNotFound && e.code != codeNotFound {
		return "argocd: 404 from something in front of ArgoCD: " + e.Message
	}
	return fmt.Sprintf("argocd: %d: %s", e.Status, e.Message)
}

func (e *Error) Unwrap() error { return e.kind }

// gRPC codes in ArgoCD's errors.
const (
	codeNotFound         = 5
	codePermissionDenied = 7
)

const (
	// maxAnswerMiB is the largest answer the client reads.
	maxAnswerMiB = 64
	// maxProxyText is how many characters of a proxy's 404 an error keeps.
	maxProxyText = 200
)

// Own reports whether ArgoCD itself gave this error, and not something in front of
// it.
func (e *Error) Own() bool { return e.code != 0 }

// Refused reports whether ArgoCD itself refused the request, so it changed
// nothing: its own error with a 4xx status. A 408 is a timeout, not an answer.
func (e *Error) Refused() bool {
	return e.code != 0 && e.Status >= 400 && e.Status < 500 && e.Status != http.StatusRequestTimeout
}

// Denied reports whether ArgoCD itself said that the token may not do this
// (403 with gRPC code PermissionDenied). ArgoCD also answers it for an object
// that does not exist and that the token may not see.
func (e *Error) Denied() bool {
	return e.Status == http.StatusForbidden && e.code == codePermissionDenied
}

// NoAccess reports whether the request failed because of the token: it may not
// do this (Denied), or it is not valid (401). It tells nothing about objects:
// with such a token a list can be 200 and leave them out.
func (e *Error) NoAccess() bool { return e.Denied() || e.Status == http.StatusUnauthorized }

// TargetTimeout is how long a call in which ArgoCD can wait for a target cluster
// may take (see WithTargetTimeout). ArgoCD itself stops after about 30 s, and its
// error tells what is wrong. The reconciler holds the row of the cluster during
// such a write, so a limit on a write of that row must be longer: see
// clusterlogin.RowTimeout.
const TargetTimeout = 45 * time.Second

// Client talks to one ArgoCD instance with its token.
type Client struct {
	inst adapter.ArgoCDInstance
	hc   *http.Client
	// target is hc for the calls in which ArgoCD can wait for the target
	// cluster (see WithTargetTimeout).
	target *http.Client
}

// New returns a client. It works with a copy of hc that has the redirect rule of
// followRedirect.
func New(inst adapter.ArgoCDInstance, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	own := *hc
	own.CheckRedirect = followRedirect
	if own.Transport == nil {
		own.Transport = http.DefaultTransport
	}
	own.Transport = checkedLocation{own.Transport}
	inst.URL = strings.TrimRight(inst.URL, "/")
	return &Client{inst: inst, hc: &own, target: &own}
}

// maxRedirects is how many redirects one call follows.
const maxRedirects = 3

// followRedirect follows a 307 or a 308 to the same host name, as argocd-server
// sends from http to https: these keep the method and the body. After every other
// redirect Go sends a GET in place of a POST or a DELETE, and its answer looks like
// a success. Another host, or http after https, must not get the token. The query
// must stay the one of the first request: without cascade=false, the delete of an
// Application also deletes its objects on the cluster. do makes an error of a
// redirect that is not followed.
//
// argocd-server writes the decoded path in its Location. The server of a cluster
// record is in a path as https%3A%2F%2F..., and ArgoCD cannot route it without the
// encoding. So when the new path is the old one, or the old one after a root path,
// it gets the encoding of the old one again.
func followRedirect(req *http.Request, via []*http.Request) error {
	from, code := via[len(via)-1].URL, req.Response.StatusCode
	if (code == http.StatusTemporaryRedirect || code == http.StatusPermanentRedirect) && len(via) <= maxRedirects &&
		strings.EqualFold(req.URL.Hostname(), from.Hostname()) && (req.URL.Scheme == "https" || req.URL.Scheme == from.Scheme) &&
		sameQuery(req.URL, via[0].URL) {
		if root, same := strings.CutSuffix(req.URL.Path, from.Path); same {
			req.URL.RawPath = (&url.URL{Path: root}).EscapedPath() + from.EscapedPath()
		}
		return nil
	}
	return http.ErrUseLastResponse
}

// sameQuery reports whether a and b have the same query values. The order of the keys
// and the encoding can differ. A query that is not valid is never the same.
func sameQuery(a, b *url.URL) bool {
	qa, erra := url.ParseQuery(a.RawQuery)
	qb, errb := url.ParseQuery(b.RawQuery)
	return erra == nil && errb == nil && maps.EqualFunc(qa, qb, slices.Equal)
}

// checkedLocation takes a Location that is not a valid URL out of an answer. The
// error of http.Client has the whole text of such a one, which can hold a secret.
type checkedLocation struct{ http.RoundTripper }

func (t checkedLocation) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err == nil {
		if _, perr := req.URL.Parse(resp.Header.Get("Location")); perr != nil {
			resp.Header.Del("Location")
		}
	}
	return resp, err
}

// redirectError is the error for a redirect that was not followed. The address may
// hold a secret in its user or query, and the path of a delete has the server of a
// cluster (see callName), so it leaves these out.
func redirectError(resp *http.Response) error {
	to := "an address that is missing or not valid"
	if u, err := resp.Location(); err == nil && u.Host != "" {
		path := u.EscapedPath()
		if i := strings.Index(path, clustersPath+"/"); i >= 0 {
			path = path[:i+len(clustersPath)]
		}
		to = u.Scheme + "://" + u.Host + path
	}
	return fmt.Errorf("%w: ArgoCD answered with a redirect to %s: set the url of the ArgoCD instance to the address that answers", ErrUnavailable, to)
}

// WithTargetTimeout returns a client that waits up to d for the calls in which
// ArgoCD can wait for the target cluster: create and upsert of an Application,
// and ManagedResources. With more time than ArgoCD itself takes, its own error
// about the cluster arrives. Every other call keeps the time of New.
func (c *Client) WithTargetTimeout(d time.Duration) *Client {
	out, hc := *c, *c.hc
	hc.Timeout = d
	out.target = &hc
	return &out
}

// forTarget returns the client for a call in which ArgoCD can wait for the
// target cluster.
func (c *Client) forTarget() *Client {
	out := *c
	out.hc = c.target
	return &out
}

// timedOut reports an error that only says that no answer came in time. A name
// that cannot be looked up is not one, and not when ctx ended: the caller did
// not wait any longer.
func timedOut(ctx context.Context, err error) bool {
	var dns *net.DNSError
	var t net.Error
	return ctx.Err() == nil && !errors.As(err, &dns) && errors.As(err, &t) && t.Timeout()
}

// Instance returns the instance this client talks to.
func (c *Client) Instance() adapter.ArgoCDInstance { return c.inst }

// do sends one request. out, when set, gets the answer, which must then be
// JSON: a 200 with a login page or with no body is an error. Every call sets
// out, also a delete, because ArgoCD always answers JSON.
func (c *Client) do(ctx context.Context, method, path string, q url.Values, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	u := c.inst.URL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		// Only the url of the instance can be wrong here. An older build did not
		// check it, and it may hold a password.
		return fmt.Errorf("argocd: the url of ArgoCD instance %s is not valid", c.inst.Name)
	}
	req.Header.Set("Authorization", "Bearer "+c.inst.Token)
	// ArgoCD 3.x refuses a state-changing request without a JSON content
	// type, even when it has no body.
	if in != nil || method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		// A url.Error has the whole URL, and the server of a cluster can be a
		// part of it: callName leaves that out.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		// This one has the whole line of a header, a Location for example.
		var header textproto.ProtocolError
		if errors.As(err, &header) {
			err = errors.New("the answer has a header that is not valid")
		}
		kind := ErrUnavailable
		if timedOut(ctx, err) {
			kind = ErrTimeout
		}
		return fmt.Errorf("%w: %s: %v", kind, c.callName(method, path, q), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return redirectError(resp)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerMiB<<20+1))
	if err != nil {
		kind := ErrUnavailable
		if timedOut(ctx, err) {
			kind = ErrTimeout
		}
		return fmt.Errorf("%w: read the answer: %v", kind, err)
	}
	if len(raw) > maxAnswerMiB<<20 {
		// Not ErrUnavailable: ArgoCD is there, only this answer is too big.
		return fmt.Errorf("argocd: the answer is larger than %d MiB", maxAnswerMiB)
	}
	if resp.StatusCode >= 300 {
		msg, code, argoBody := message(raw)
		e := &Error{Status: resp.StatusCode, Message: msg, argoBody: argoBody, code: code}
		switch {
		case resp.StatusCode == http.StatusNotFound && code == codeNotFound:
			e.kind = ErrNotFound
		case resp.StatusCode == http.StatusNotFound:
			e.kind = ErrUnavailable
			if r := []rune(msg); len(r) > maxProxyText {
				e.Message = string(r[:maxProxyText])
			}
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			e.kind = ErrUnauthorized
		case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
			e.kind = ErrUnavailable
			switch {
			case code != 0:
				e.kind = ErrServer
			case resp.StatusCode == http.StatusGatewayTimeout:
				e.kind = ErrTimeout
			}
		}
		return e
	}
	if out == nil {
		return nil
	}
	err = json.Unmarshal(raw, out)
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return fmt.Errorf("%w: the answer (%d) is empty or not JSON: %v", ErrUnavailable, resp.StatusCode, err)
	}
	return err
}

const clustersPath = "/api/v1/clusters"

// callName names a call for an error. The server of a cluster can be in the path
// or in the query, and an older build may have stored one with a password, so
// those calls get a fixed text. No other query is shown.
func (c *Client) callName(method, path string, q url.Values) string {
	if q.Has("server") || strings.HasPrefix(path, clustersPath+"/") {
		path = clustersPath + " (the record of one server)"
	}
	return method + " " + validate.ShownURL(c.inst.URL) + path
}

// message reads ArgoCD's JSON error. ok is false when the body is not one.
// code is its gRPC code (1 to 16), or 0.
func message(raw []byte) (msg string, code int, ok bool) {
	var m struct {
		Message string          `json:"message"`
		Error   string          `json:"error"`
		Code    json.RawMessage `json:"code"`
	}
	if json.Unmarshal(raw, &m) == nil {
		if n, err := strconv.Atoi(string(m.Code)); err == nil && n >= 1 && n <= 16 {
			code = n
		}
		if m.Message != "" {
			return m.Message, code, true
		}
		if m.Error != "" {
			return m.Error, code, true
		}
	}
	return strings.TrimSpace(string(raw)), 0, false
}

// items is the list in an answer. seen is false when the answer has no items
// key at all.
type items[T any] struct {
	list []T
	seen bool
}

func (i *items[T]) UnmarshalJSON(b []byte) error {
	i.seen = true
	return json.Unmarshal(b, &i.list)
}

// list reads a list. ArgoCD always sends the items key, as null when the list
// is empty. Without the key the answer is not ArgoCD's (a proxy may answer {}
// to everything), and it must not read as "there is nothing".
func list[T any](ctx context.Context, c *Client, path string, q url.Values) ([]T, error) {
	var out struct {
		Items items[T] `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, path, q, nil, &out); err != nil {
		return nil, err
	}
	if !out.Items.seen {
		return nil, fmt.Errorf("%w: %s: the answer has no items", ErrUnavailable, c.callName(http.MethodGet, path, q))
	}
	return out.Items.list, nil
}

// Version returns ArgoCD's version string; it also proves the token works.
func (c *Client) Version(ctx context.Context) (string, error) {
	var v struct {
		Version string `json:"Version"`
	}
	err := c.do(ctx, http.MethodGet, "/api/version", nil, nil, &v)
	if err == nil {
		// /api/version is public; prove the token with an authenticated call.
		err = c.do(ctx, http.MethodGet, "/api/v1/session/userinfo", nil, nil, &struct{}{})
	}
	return v.Version, err
}

// ListClusters lists cluster records, filtered by name and server. An empty
// filter is left out. ArgoCD keys records by server, so one name can have
// several records. Always look a record up with this list: a GET by name
// answers 403 for a name ArgoCD does not have.
//
// The server filter is sent to ArgoCD (there is at most one record per
// server). The name filter is applied here: ArgoCD's stops at the first
// match, so it would hide the other records with that name.
func (c *Client) ListClusters(ctx context.Context, name, server string) ([]api.Cluster, error) {
	q := url.Values{}
	if server != "" {
		q.Set("server", server)
	}
	recs, err := list[api.Cluster](ctx, c, clustersPath, q)
	if err != nil || name == "" {
		return recs, err
	}
	var named []api.Cluster
	for _, r := range recs {
		if r.Name == name {
			named = append(named, r)
		}
	}
	return named, nil
}

// CreateCluster creates a cluster record. With upsert it replaces the record
// at the same server, whatever its name; without it, ArgoCD refuses (400) a
// record at that server with another spec. ArgoCD reads the server's version
// first and saves nothing when it cannot.
func (c *Client) CreateCluster(ctx context.Context, cl api.Cluster, upsert bool) (api.Cluster, error) {
	var q url.Values
	if upsert {
		q = url.Values{"upsert": {"true"}}
	}
	var out api.Cluster
	err := c.do(ctx, http.MethodPost, clustersPath, q, cl, &out)
	// ArgoCD answers 504 with its own error body when the target's version
	// call times out. That is this cluster's problem, not ArgoCD's.
	var ae *Error
	if errors.As(err, &ae) && ae.Status == http.StatusGatewayTimeout && ae.argoBody {
		ae.kind = ErrTargetUnreachable
	}
	if err == nil && (out.Name != cl.Name || strings.TrimRight(out.Server, "/") != strings.TrimRight(cl.Server, "/")) {
		err = wrongAnswer("cluster record " + cl.Name)
	}
	return out, err
}

// wrongAnswer is the error for a write whose answer is not about the object that
// was sent. ArgoCD always answers with that object.
func wrongAnswer(object string) error {
	return fmt.Errorf("%w: the answer to the write of %s is not about it: something in front of ArgoCD answered", ErrUnavailable, object)
}

// DeleteClusterByServer removes the record at server. A delete by name would
// remove every record with that name. The server is escaped, ':' included:
// ArgoCD's gateway reads a raw ':' as a custom verb and answers 404 without
// deleting. A missing record answers 403, so callers decide "gone" by listing
// the server again, never from the delete's status.
func (c *Client) DeleteClusterByServer(ctx context.Context, server string) error {
	id := strings.ReplaceAll(url.PathEscape(server), ":", "%3A")
	return c.do(ctx, http.MethodDelete, clustersPath+"/"+id, nil, nil, &struct{}{})
}

// UpsertProject creates or replaces an AppProject.
func (c *Client) UpsertProject(ctx context.Context, p api.AppProject) (api.AppProject, error) {
	var out api.AppProject
	err := c.do(ctx, http.MethodPost, "/api/v1/projects", nil, map[string]any{"project": p, "upsert": true}, &out)
	if err == nil && out.Metadata.Name != p.Metadata.Name {
		err = wrongAnswer("project " + p.Metadata.Name)
	}
	return out, err
}

// GetProject reads an AppProject.
func (c *Client) GetProject(ctx context.Context, name string) (api.AppProject, error) {
	var out api.AppProject
	err := c.do(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(name), nil, nil, &out)
	return out, err
}

// FindProject reads an AppProject that may not exist. found is false only when
// ArgoCD itself says so (ErrNotFound).
func (c *Client) FindProject(ctx context.Context, name string) (p api.AppProject, found bool, err error) {
	p, err = c.GetProject(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return api.AppProject{}, false, nil
	}
	return p, err == nil, err
}

// DeleteProject removes an AppProject.
func (c *Client) DeleteProject(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/projects/"+url.PathEscape(name), nil, nil, &struct{}{})
}

// CreateApplication creates an Application. ArgoCD refuses it (400) when an
// Application of that name already exists with another spec, in any project.
func (c *Client) CreateApplication(ctx context.Context, a api.Application) (api.Application, error) {
	var out api.Application
	a.Status = api.ApplicationStatus{}
	err := c.forTarget().do(ctx, http.MethodPost, "/api/v1/applications", nil, a, &out)
	if err == nil && out.Metadata.Name != a.Metadata.Name {
		err = wrongAnswer("Application " + a.Metadata.Name)
	}
	return out, err
}

// UpsertApplication creates or replaces an Application. Use it only for an
// Application just read from our own project.
func (c *Client) UpsertApplication(ctx context.Context, a api.Application) (api.Application, error) {
	var out api.Application
	a.Status = api.ApplicationStatus{}
	err := c.forTarget().do(ctx, http.MethodPost, "/api/v1/applications", url.Values{"upsert": {"true"}}, a, &out)
	if err == nil && out.Metadata.Name != a.Metadata.Name {
		err = wrongAnswer("Application " + a.Metadata.Name)
	}
	return out, err
}

// GetApplication reads an Application. project lets ArgoCD answer 404 (not
// 403) for a missing app under a token scoped to that project.
func (c *Client) GetApplication(ctx context.Context, name, appNamespace, project string) (api.Application, error) {
	var out api.Application
	err := c.do(ctx, http.MethodGet, "/api/v1/applications/"+url.PathEscape(name), appQuery(appNamespace, project), nil, &out)
	return out, err
}

// ManagedResources reads the objects of an Application with their live,
// target and predicted states. project lets ArgoCD answer 404 (not 403) for
// a missing app under a token scoped to that project.
func (c *Client) ManagedResources(ctx context.Context, name, appNamespace, project string) ([]api.ResourceDiff, error) {
	var out struct {
		Items []api.ResourceDiff `json:"items"`
	}
	err := c.forTarget().do(ctx, http.MethodGet, "/api/v1/applications/"+url.PathEscape(name)+"/managed-resources", appQuery(appNamespace, project), nil, &out)
	return out.Items, err
}

// ListApplications lists the Applications of a project.
func (c *Client) ListApplications(ctx context.Context, project string) ([]api.Application, error) {
	return list[api.Application](ctx, c, "/api/v1/applications", url.Values{"projects": {project}})
}

// DeleteApplication deletes an Application; cascade=false keeps its objects.
func (c *Client) DeleteApplication(ctx context.Context, name, appNamespace, project string, cascade bool) error {
	q := appQuery(appNamespace, project)
	q.Set("cascade", fmt.Sprint(cascade))
	return c.do(ctx, http.MethodDelete, "/api/v1/applications/"+url.PathEscape(name), q, nil, &struct{}{})
}

func appQuery(appNamespace, project string) url.Values {
	q := url.Values{}
	if appNamespace != "" {
		q.Set("appNamespace", appNamespace)
	}
	if project != "" {
		q.Set("project", project)
	}
	return q
}
