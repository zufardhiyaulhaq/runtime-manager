// Package server runs runtime-manager. A private build imports it and adds its
// own adapters with the With... options:
//
//	server.Run(ctx, "/etc/runtime-manager/config.yaml", server.WithAuthStrategy(myStrategy))
package server

import (
	"log/slog"
	"net"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Option adds an adapter or changes how Run starts.
type Option func(*options)

type options struct {
	creds       []adapter.CredentialStore
	access      []adapter.ClusterAccessProvider
	strategies  []adapter.ClusterAuthStrategy
	authn       []adapter.Authenticator
	authz       adapter.Authorizer
	drivers     []adapter.Driver
	gates       []adapter.ApprovalGate
	sinks       []adapter.EventSink
	inventories []adapter.ClusterInventory
	catalogs    []adapter.CatalogSource
	apiL, opsL  net.Listener
	logger      *slog.Logger
	version     string
	// oidcRetry is the wait between failed discovery attempts; 0 is the
	// provider's default. Only tests set it.
	oidcRetry time.Duration
	// timeouts are the connection limits of both listeners; nil is
	// defaultTimeouts. Only tests set it.
	timeouts *timeouts
}

// WithCredentialStore adds a store for its ref scheme. Same scheme as the
// built-in "db" replaces it.
func WithCredentialStore(s adapter.CredentialStore) Option {
	return func(o *options) { o.creds = append(o.creds, s) }
}

// WithAccessProvider adds a ClusterAccessProvider (by Name).
func WithAccessProvider(p adapter.ClusterAccessProvider) Option {
	return func(o *options) { o.access = append(o.access, p) }
}

// WithAuthStrategy adds a ClusterAuthStrategy (by Name).
func WithAuthStrategy(s adapter.ClusterAuthStrategy) Option {
	return func(o *options) { o.strategies = append(o.strategies, s) }
}

// WithAuthenticator adds an Authenticator. Added ones run first, in the order
// given, before the built-in ones: oidc bearer tokens (when auth.oidc is
// set), static tokens, then the session cookie (when auth.oidc is set).
func WithAuthenticator(a adapter.Authenticator) Option {
	return func(o *options) { o.authn = append(o.authn, a) }
}

// WithAuthorizer replaces the built-in role mapping.
func WithAuthorizer(a adapter.Authorizer) Option {
	return func(o *options) { o.authz = a }
}

// WithDriver adds a Driver (by Type).
func WithDriver(d adapter.Driver) Option {
	return func(o *options) { o.drivers = append(o.drivers, d) }
}

// WithApprovalGate adds an ApprovalGate (by Name). A gate with the name of a
// built-in or configured gate replaces it.
func WithApprovalGate(g adapter.ApprovalGate) Option {
	return func(o *options) { o.gates = append(o.gates, g) }
}

// WithEventSink adds an EventSink (by Name). It gets events only when an
// events.sinks entry in the config names it as its type; the entry gives the
// sink name and the event types. The name "webhook" is taken by the built-in
// type.
func WithEventSink(s adapter.EventSink) Option {
	return func(o *options) { o.sinks = append(o.sinks, s) }
}

// WithClusterInventory adds a ClusterInventory (by Name). It is used only
// when an inventories entry in the config names it as its type; the entry
// gives the inventory name. The name "http" is taken by the built-in type.
func WithClusterInventory(i adapter.ClusterInventory) Option {
	return func(o *options) { o.inventories = append(o.inventories, i) }
}

// WithCatalogSource adds a CatalogSource (by Name). It is used only when a
// catalog_sources entry in the config names it as its type; the entry gives
// the source name and the interval. The names "git" and "http" are taken by
// the built-in types.
func WithCatalogSource(s adapter.CatalogSource) Option {
	return func(o *options) { o.catalogs = append(o.catalogs, s) }
}

// WithListeners serves on the given listeners instead of the config addresses.
func WithListeners(api, ops net.Listener) Option {
	return func(o *options) { o.apiL, o.opsL = api, ops }
}

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}

// WithVersion sets the build version that the UI shows in its footer.
func WithVersion(v string) Option {
	return func(o *options) { o.version = v }
}

// byName merges built-ins with added adapters. An added adapter replaces a
// built-in of the same name; two added adapters with one name are an error.
func byName[T any](kind string, builtins, added []T, name func(T) string) (map[string]T, error) {
	out := map[string]T{}
	for _, b := range builtins {
		out[name(b)] = b
	}
	seen := map[string]bool{}
	for _, a := range added {
		n := name(a)
		if seen[n] {
			return nil, &dupError{kind: kind, name: n}
		}
		seen[n] = true
		out[n] = a
	}
	return out, nil
}

type dupError struct{ kind, name string }

func (e *dupError) Error() string { return "server: two " + e.kind + " adapters named " + e.name }
