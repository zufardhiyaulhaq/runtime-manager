// Package argocd is a small REST client for the ArgoCD API.
package argocd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

var (
	ErrNotFound     = errors.New("argocd: not found")
	ErrUnauthorized = errors.New("argocd: unauthorized")
	ErrUnavailable  = errors.New("argocd: unavailable")
)

// Error carries ArgoCD's status and message.
type Error struct {
	Status  int
	Message string
	kind    error
}

func (e *Error) Error() string { return fmt.Sprintf("argocd: %d: %s", e.Status, e.Message) }
func (e *Error) Unwrap() error { return e.kind }

// Client talks to one ArgoCD instance with its token.
type Client struct {
	inst adapter.ArgoCDInstance
	hc   *http.Client
}

// New returns a client.
func New(inst adapter.ArgoCDInstance, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	inst.URL = strings.TrimRight(inst.URL, "/")
	return &Client{inst: inst, hc: hc}
}

// Instance returns the instance this client talks to.
func (c *Client) Instance() adapter.ArgoCDInstance { return c.inst }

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
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.inst.Token)
	// ArgoCD 3.x refuses a state-changing request without a JSON content
	// type, even when it has no body.
	if in != nil || method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		e := &Error{Status: resp.StatusCode, Message: message(raw)}
		switch {
		case resp.StatusCode == http.StatusNotFound:
			e.kind = ErrNotFound
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			e.kind = ErrUnauthorized
		case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
			e.kind = ErrUnavailable
		}
		return e
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func message(raw []byte) string {
	var m struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &m) == nil {
		if m.Message != "" {
			return m.Message
		}
		if m.Error != "" {
			return m.Error
		}
	}
	return strings.TrimSpace(string(raw))
}

// Version returns ArgoCD's version string; it also proves the token works.
func (c *Client) Version(ctx context.Context) (string, error) {
	var v struct {
		Version string `json:"Version"`
	}
	err := c.do(ctx, http.MethodGet, "/api/version", nil, nil, &v)
	if err == nil {
		// /api/version is public; prove the token with an authenticated call.
		err = c.do(ctx, http.MethodGet, "/api/v1/session/userinfo", nil, nil, nil)
	}
	return v.Version, err
}

// UpsertCluster creates or replaces a cluster record.
func (c *Client) UpsertCluster(ctx context.Context, cl api.Cluster) (api.Cluster, error) {
	var out api.Cluster
	err := c.do(ctx, http.MethodPost, "/api/v1/clusters", url.Values{"upsert": {"true"}}, cl, &out)
	return out, err
}

// GetCluster reads a cluster record by name.
func (c *Client) GetCluster(ctx context.Context, name string) (api.Cluster, error) {
	var out api.Cluster
	err := c.do(ctx, http.MethodGet, "/api/v1/clusters/"+url.PathEscape(name), url.Values{"id.type": {"name"}}, nil, &out)
	return out, err
}

// DeleteCluster removes a cluster record by name.
func (c *Client) DeleteCluster(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/clusters/"+url.PathEscape(name), url.Values{"id.type": {"name"}}, nil, nil)
}

// UpsertProject creates or replaces an AppProject.
func (c *Client) UpsertProject(ctx context.Context, p api.AppProject) (api.AppProject, error) {
	var out api.AppProject
	err := c.do(ctx, http.MethodPost, "/api/v1/projects", nil, map[string]any{"project": p, "upsert": true}, &out)
	return out, err
}

// GetProject reads an AppProject.
func (c *Client) GetProject(ctx context.Context, name string) (api.AppProject, error) {
	var out api.AppProject
	err := c.do(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(name), nil, nil, &out)
	return out, err
}

// DeleteProject removes an AppProject.
func (c *Client) DeleteProject(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/projects/"+url.PathEscape(name), nil, nil, nil)
}

// CreateApplication creates an Application. ArgoCD refuses it (400) when an
// Application of that name already exists with another spec, in any project.
func (c *Client) CreateApplication(ctx context.Context, a api.Application) (api.Application, error) {
	var out api.Application
	a.Status = api.ApplicationStatus{}
	err := c.do(ctx, http.MethodPost, "/api/v1/applications", nil, a, &out)
	return out, err
}

// UpsertApplication creates or replaces an Application. Use it only for an
// Application just read from our own project.
func (c *Client) UpsertApplication(ctx context.Context, a api.Application) (api.Application, error) {
	var out api.Application
	a.Status = api.ApplicationStatus{}
	err := c.do(ctx, http.MethodPost, "/api/v1/applications", url.Values{"upsert": {"true"}}, a, &out)
	return out, err
}

// GetApplication reads an Application. project lets ArgoCD answer 404 (not
// 403) for a missing app under a token scoped to that project.
func (c *Client) GetApplication(ctx context.Context, name, appNamespace, project string) (api.Application, error) {
	var out api.Application
	err := c.do(ctx, http.MethodGet, "/api/v1/applications/"+url.PathEscape(name), appQuery(appNamespace, project), nil, &out)
	return out, err
}

// ListApplications lists the Applications of a project.
func (c *Client) ListApplications(ctx context.Context, project string) ([]api.Application, error) {
	var out struct {
		Items []api.Application `json:"items"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/applications", url.Values{"projects": {project}}, nil, &out)
	return out.Items, err
}

// DeleteApplication deletes an Application; cascade=false keeps its objects.
func (c *Client) DeleteApplication(ctx context.Context, name, appNamespace, project string, cascade bool) error {
	q := appQuery(appNamespace, project)
	q.Set("cascade", fmt.Sprint(cascade))
	return c.do(ctx, http.MethodDelete, "/api/v1/applications/"+url.PathEscape(name), q, nil, nil)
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
