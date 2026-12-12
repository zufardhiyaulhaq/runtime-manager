// Package http is the built-in cluster access provider for any system that
// speaks a small HTTP protocol.
//
//	POST <url>/kubeconfig  {"cluster": {name, env, provider, labels,
//	                         endpoint, access_config}}
//	                   ->  {"kubeconfig": "<base64>"}
//	                       404 means there is no kubeconfig for this cluster
//
// When a token is set, each call sends "Authorization: Bearer <token>".
//
// The request holds the cluster's own data only. It never holds the
// bootstrap kubeconfig of the request, the auth config or any login
// material. The answer is kept in memory and is never logged.
package http

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	nethttp "net/http"
	"net/url"
	"strings"
	"time"

	rmotel "github.com/zufardhiyaulhaq/runtime-manager/internal/otel"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/internal/safeurl"
)

// Timeout is the limit of one call when Options.Client is nil.
const Timeout = 10 * time.Second

// ErrNoKubeconfig is returned, wrapped, when the system answers 404: it has
// no kubeconfig for this cluster.
var ErrNoKubeconfig = errors.New("no kubeconfig for this cluster")

// Options configures a Provider.
type Options struct {
	Name string
	// URL must be http or https. A trailing "/" is trimmed.
	URL string
	// Token is sent as a bearer token when it is not empty.
	Token string
	// Client is optional. The default has a 10 second timeout and does not
	// follow redirects, so the token never goes to another URL.
	Client *nethttp.Client
}

// Provider asks one URL for admin kubeconfigs.
type Provider struct {
	o   Options
	url string // scheme://host/path only, for errors
}

// New checks the options and makes a provider. Its errors never hold the
// token or the URL.
func New(o Options) (*Provider, error) {
	if o.Name == "" {
		return nil, errors.New("access http: a provider needs a name")
	}
	o.URL = strings.TrimRight(o.URL, "/")
	u, err := url.Parse(o.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("access http %q: url must be an http or https URL with a host", o.Name)
	}
	if o.Client == nil {
		o.Client = &nethttp.Client{
			Transport:     rmotel.Transport(nil),
			Timeout:       Timeout,
			CheckRedirect: func(*nethttp.Request, []*nethttp.Request) error { return nethttp.ErrUseLastResponse },
		}
	}
	return &Provider{o: o, url: safeurl.Shown(u)}, nil
}

// Name is the configured name.
func (p *Provider) Name() string { return p.o.Name }

// requestCluster is the JSON of the cluster in the request. It has no field
// for the bootstrap kubeconfig or the auth config, so they cannot be sent.
type requestCluster struct {
	Name         string            `json:"name"`
	Env          string            `json:"env"`
	Provider     string            `json:"provider"`
	Labels       map[string]string `json:"labels"`
	Endpoint     adapter.Endpoint  `json:"endpoint"`
	AccessConfig json.RawMessage   `json:"access_config,omitempty"`
}

// AdminKubeconfig asks the system for the admin kubeconfig of c. An error
// names the adapter, the method, the URL (scheme://host/path only) and the status code, never
// the body.
func (p *Provider) AdminKubeconfig(ctx context.Context, c adapter.ClusterInfo) ([]byte, error) {
	shown := p.url + "/kubeconfig"
	body, err := json.Marshal(map[string]requestCluster{"cluster": {
		Name: c.Name, Env: c.Env, Provider: c.Provider, Labels: c.Labels, Endpoint: c.Endpoint, AccessConfig: c.AccessConfig}})
	if err != nil {
		return nil, fmt.Errorf("access http %q: POST %s: the access_config is not valid JSON", p.o.Name, shown)
	}
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodPost, p.o.URL+"/kubeconfig", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("access http %q: POST %s: %w", p.o.Name, shown, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if p.o.Token != "" {
		req.Header.Set("Authorization", "Bearer "+p.o.Token)
	}
	resp, err := p.o.Client.Do(req)
	if err != nil {
		// A *url.Error repeats the URL; keep only its cause, after ours.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("access http %q: POST %s: %w", p.o.Name, shown, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == nethttp.StatusNotFound:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, fmt.Errorf("access http %q: POST %s answered 404: %w", p.o.Name, shown, ErrNoKubeconfig)
	case resp.StatusCode/100 != 2:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, fmt.Errorf("access http %q: POST %s answered %d", p.o.Name, shown, resp.StatusCode)
	}
	var out struct {
		Kubeconfig string `json:"kubeconfig"`
	}
	// A decode error can quote the body; say only that it is bad.
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("access http %q: POST %s: the answer is not the expected JSON", p.o.Name, shown)
	}
	kc, err := base64.StdEncoding.DecodeString(out.Kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("access http %q: POST %s: the kubeconfig is not base64", p.o.Name, shown)
	}
	if len(kc) == 0 {
		return nil, fmt.Errorf("access http %q: POST %s: the answer has no kubeconfig", p.o.Name, shown)
	}
	return kc, nil
}
