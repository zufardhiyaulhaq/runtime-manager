// Package http is the built-in cluster inventory for any system that speaks
// a small HTTP protocol.
//
//	GET <url>/clusters/<name>  ->  {name, labels,
//	                                endpoint: {server, ca_data?, server_name?, proxy_url?},
//	                                has_kubeconfig?}
//	                               404 means the cluster is not known
//	GET <url>/clusters         ->  {clusters: [<the same object>, ...]}
//	GET <url>/clusters/<name>/kubeconfig  ->  {kubeconfig: <base64>}
//	                               404 means there is none for the cluster
//
// When a token is set, each call sends "Authorization: Bearer <token>".
// The endpoint fields are the ones of adapter.Endpoint that an inventory may
// give. Other fields are not read. There is no insecure flag: the core always
// checks TLS.
//
// The inventory only returns data. The core checks it: a Get answer must
// have the name asked for, and a List with an empty or repeated name is
// refused.
package http

import (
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

// Options configures an Inventory.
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

// Inventory reads clusters from one URL.
type Inventory struct {
	o   Options
	url string // scheme://host/path only, for errors
}

// New checks the options and makes an inventory. Its errors never hold the
// token or the URL.
func New(o Options) (*Inventory, error) {
	if o.Name == "" {
		return nil, errors.New("inventory http: an inventory needs a name")
	}
	o.URL = strings.TrimRight(o.URL, "/")
	u, err := url.Parse(o.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("inventory http %q: url must be an http or https URL with a host", o.Name)
	}
	if o.Client == nil {
		o.Client = &nethttp.Client{
			Transport:     rmotel.Transport(nil),
			Timeout:       Timeout,
			CheckRedirect: func(*nethttp.Request, []*nethttp.Request) error { return nethttp.ErrUseLastResponse },
		}
	}
	return &Inventory{o: o, url: safeurl.Shown(u)}, nil
}

// Name is the configured name.
func (i *Inventory) Name() string { return i.o.Name }

// wire is the JSON of one cluster.
type wire struct {
	Name     string            `json:"name"`
	Labels   map[string]string `json:"labels"`
	Endpoint struct {
		Server     string `json:"server"`
		CAData     string `json:"ca_data"`
		ServerName string `json:"server_name"`
		ProxyURL   string `json:"proxy_url"`
	} `json:"endpoint"`
	HasKubeconfig bool `json:"has_kubeconfig"`
}

func (w wire) cluster() adapter.InventoryCluster {
	return adapter.InventoryCluster{Name: w.Name, Labels: w.Labels, HasKubeconfig: w.HasKubeconfig,
		Endpoint: adapter.Endpoint{Server: w.Endpoint.Server, CAData: w.Endpoint.CAData,
			ServerName: w.Endpoint.ServerName, ProxyURL: w.Endpoint.ProxyURL}}
}

// Get reads one cluster. A 404 is adapter.ErrNotFound.
func (i *Inventory) Get(ctx context.Context, name string) (adapter.InventoryCluster, error) {
	var w wire
	if err := i.do(ctx, "/clusters/"+url.PathEscape(name), &w); err != nil {
		return adapter.InventoryCluster{}, err
	}
	return w.cluster(), nil
}

// Kubeconfig reads the admin kubeconfig of one cluster. A 404, and an answer
// with an empty kubeconfig, is adapter.ErrNotFound.
func (i *Inventory) Kubeconfig(ctx context.Context, name string) ([]byte, error) {
	var body struct {
		Kubeconfig string `json:"kubeconfig"`
	}
	if err := i.do(ctx, "/clusters/"+url.PathEscape(name)+"/kubeconfig", &body); err != nil {
		return nil, err
	}
	shown := i.url + "/clusters/<name>/kubeconfig"
	kc, err := base64.StdEncoding.DecodeString(body.Kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("inventory http %q: GET %s: the kubeconfig is not base64", i.o.Name, shown)
	}
	if len(kc) == 0 {
		return nil, fmt.Errorf("inventory http %q: GET %s: the answer has no kubeconfig: %w", i.o.Name, shown, adapter.ErrNotFound)
	}
	return kc, nil
}

// List reads every cluster. An answer without a "clusters" list (for example
// {} from a wrong URL) is an error, not an empty list: an empty list would
// mark every cluster of the inventory missing.
func (i *Inventory) List(ctx context.Context) ([]adapter.InventoryCluster, error) {
	var body struct {
		Clusters *[]wire `json:"clusters"`
	}
	if err := i.do(ctx, "/clusters", &body); err != nil {
		return nil, err
	}
	if body.Clusters == nil {
		return nil, fmt.Errorf("inventory http %q: GET %s/clusters: the answer has no \"clusters\" list", i.o.Name, i.url)
	}
	out := make([]adapter.InventoryCluster, 0, len(*body.Clusters))
	for _, w := range *body.Clusters {
		out = append(out, w.cluster())
	}
	return out, nil
}

// do sends a GET and decodes the JSON answer into v. An error names the
// adapter, the method, the URL (scheme://host/path only) and the status code, never the body.
func (i *Inventory) do(ctx context.Context, path string, v any) error {
	shown := i.url + "/clusters"
	if strings.HasPrefix(path, "/clusters/") {
		shown += "/<name>"
		if strings.HasSuffix(path, "/kubeconfig") {
			shown += "/kubeconfig"
		}
	}
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, i.o.URL+path, nil)
	if err != nil {
		return fmt.Errorf("inventory http %q: GET %s: %w", i.o.Name, shown, err)
	}
	req.Header.Set("Accept", "application/json")
	if i.o.Token != "" {
		req.Header.Set("Authorization", "Bearer "+i.o.Token)
	}
	resp, err := i.o.Client.Do(req)
	if err != nil {
		// A *url.Error repeats the URL; keep only its cause, after ours.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("inventory http %q: GET %s: %w", i.o.Name, shown, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == nethttp.StatusNotFound:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return fmt.Errorf("inventory http %q: GET %s answered 404: %w", i.o.Name, shown, adapter.ErrNotFound)
	case resp.StatusCode/100 != 2:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return fmt.Errorf("inventory http %q: GET %s answered %d", i.o.Name, shown, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(v); err != nil {
		// A decode error can quote the body; say only that it is bad.
		return fmt.Errorf("inventory http %q: GET %s: the answer is not the expected JSON", i.o.Name, shown)
	}
	return nil
}
