// Package oidc holds the OpenID Connect provider (lazy discovery), the
// bearer JWT Authenticator, and the function that turns token claims into a
// principal. The browser login uses the same Provider and Principal.
package oidc

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"

	rmotel "github.com/zufardhiyaulhaq/runtime-manager/internal/otel"
)

// ProviderOptions configure a Provider.
type ProviderOptions struct {
	// Issuer is the provider's issuer URL, exactly as tokens carry it.
	Issuer string
	// HTTPClient makes every call to the provider. Nil means a client with
	// a 10 s timeout that follows no redirect to another host.
	HTTPClient *http.Client
	// RetryEvery is the wait between failed discovery attempts. Default 30 s.
	RetryEvery time.Duration
	// Logger gets discovery failures. Default slog.Default().
	Logger *slog.Logger
	// OnReady, if set, is called with false after each failed attempt and
	// with true once, after discovery works.
	OnReady func(bool)
}

// Provider is the identity provider, found by discovery in the background.
// Until discovery works it is not ready, and the service still runs.
type Provider struct {
	o  ProviderOptions
	gp atomic.Pointer[gooidc.Provider]
}

// NewProvider returns a Provider that is not ready yet. Call Run.
func NewProvider(o ProviderOptions) *Provider {
	if o.HTTPClient == nil {
		o.HTTPClient = newHTTPClient()
	}
	if o.RetryEvery <= 0 {
		o.RetryEvery = 30 * time.Second
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Provider{o: o}
}

// Run does discovery now, then again every RetryEvery until it works. It
// returns after the first success or when ctx ends. ctx must live as long
// as the Provider is used: go-oidc fetches signing keys later with it.
func (p *Provider) Run(ctx context.Context) {
	cctx := gooidc.ClientContext(ctx, p.o.HTTPClient)
	for {
		gp, err := gooidc.NewProvider(cctx, p.o.Issuer)
		if err == nil {
			p.gp.Store(gp)
			p.o.Logger.Info("oidc discovery worked", "issuer", p.o.Issuer)
			p.ready(true)
			return
		}
		p.ready(false)
		p.o.Logger.Warn("oidc discovery failed", "issuer", p.o.Issuer, "error", discoveryError(err), "retry_in", p.o.RetryEvery)
		t := time.NewTimer(p.o.RetryEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (p *Provider) ready(v bool) {
	if p.o.OnReady != nil {
		p.o.OnReady(v)
	}
}

// Ready reports whether discovery has worked.
func (p *Provider) Ready() bool { return p.gp.Load() != nil }

// Get returns the discovered provider. ok is false until Ready.
func (p *Provider) Get() (*gooidc.Provider, bool) {
	gp := p.gp.Load()
	return gp, gp != nil
}

// HTTPClient is the client for every call to the provider. The login uses
// it for the token exchange.
func (p *Provider) HTTPClient() *http.Client { return p.o.HTTPClient }

// newHTTPClient: a 10 s limit on each call, and no redirect to another host
// or from https to http.
func newHTTPClient() *http.Client {
	return &http.Client{
		Transport: rmotel.Transport(nil),
		Timeout:   10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if !strings.EqualFold(req.URL.Host, via[0].URL.Host) || req.URL.Scheme != via[0].URL.Scheme {
				return errors.New("redirect to another host refused")
			}
			return nil
		},
	}
}

// discoveryError is the text of a discovery error for the log. go-oidc puts
// the answer body in some errors; this text never holds it.
func discoveryError(err error) string {
	var ue *url.Error
	var im *gooidc.IssuerMismatchError
	switch {
	case errors.As(err, &ue), errors.As(err, &im):
		return err.Error()
	}
	// go-oidc writes a bad status as "<code> <text>: <body>".
	msg := err.Error()
	if status, _, ok := strings.Cut(msg, ": "); ok && len(status) >= 4 && status[3] == ' ' &&
		strings.Trim(status[:3], "0123456789") == "" {
		return "discovery answered " + status
	}
	return "the discovery document is not valid"
}
