// Package config loads the runtime-manager configuration file. Secrets never
// live in the file: it names environment variables, and Load reads them.
package config

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/nschart"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	catgit "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/git"
	cathttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/http"
)

// Config is the loaded configuration with defaults applied and secrets resolved.
type Config struct {
	Listen    string `yaml:"listen"`
	OpsListen string `yaml:"ops_listen"`
	// ExternalURL is how users reach the server: scheme://host[:port], no
	// path. It builds the login callback and decides the cookie flags.
	ExternalURL string      `yaml:"external_url"`
	DatabaseURL string      `yaml:"-"`
	Reconcile   Reconcile   `yaml:"reconcile"`
	Credentials Credentials `yaml:"-"`
	// CredentialStores enables extra credential stores. A store is on only
	// when its section is present.
	CredentialStores CredentialStores `yaml:"credential_stores"`
	Auth             Auth             `yaml:"auth"`
	Approval         Approval         `yaml:"approval"`
	Events           Events           `yaml:"events"`
	Inventories      []Inventory      `yaml:"inventories"`
	AccessProviders  []AccessProvider `yaml:"access_providers"`
	CatalogSources   []CatalogSource  `yaml:"catalog_sources"`
	// Namespaces changes the built-in chart of the namespaces Application.
	// Leave it out to use the public chart.
	Namespaces Namespaces `yaml:"namespaces"`
}

// Namespaces configures how the server keeps the namespaces of a cluster.
type Namespaces struct {
	Chart NamespacesChart `yaml:"chart"`
}

// NamespacesChart replaces the built-in system-namespaces chart, for an
// install that cannot reach the public repo. When the block is set, repo_url
// is required. Chart and target_revision default to the built-in values.
type NamespacesChart struct {
	RepoURL        string `yaml:"repo_url"`
	Chart          string `yaml:"chart"`
	TargetRevision string `yaml:"target_revision"`
}

// NamespaceChart returns the chart of the namespaces Application: the
// built-in one when namespaces.chart.repo_url is empty, else the block from
// the config with its defaults filled by Load.
func (c Config) NamespaceChart() nschart.Chart {
	n := c.Namespaces.Chart
	if n.RepoURL == "" {
		return nschart.Default()
	}
	return nschart.Chart{RepoURL: n.RepoURL, Chart: n.Chart, TargetRevision: n.TargetRevision}
}

// Reconcile tunes the reconciler.
type Reconcile struct {
	Interval         time.Duration `yaml:"interval"`
	OperationTimeout time.Duration `yaml:"operation_timeout"`
	MaxBackoff       time.Duration `yaml:"max_backoff"`
	// CredentialRefresh is how often the reconciler checks whether the refs of a cluster login changed.
	CredentialRefresh time.Duration `yaml:"credential_refresh"`
	// MaxCascadeDeletesPerMinute is the breaker: the most Applications the
	// reconciler may delete in one minute because a cluster or instance went.
	MaxCascadeDeletesPerMinute int `yaml:"max_cascade_deletes_per_minute"`
	// OrphanScanInterval is how often the reconciler looks for Applications
	// that no instance owns.
	OrphanScanInterval time.Duration `yaml:"orphan_scan_interval"`
	// ClusterConcurrency is how many clusters of one ArgoCD instance the
	// reconciler works on at the same time. A small database pool lowers it.
	ClusterConcurrency int `yaml:"cluster_concurrency"`
}

// Approval configures the approval gates and which changes need one.
type Approval struct {
	// PollInterval is how often a waiting Operation asks its gate for a decision.
	PollInterval time.Duration `yaml:"poll_interval"`
	// CallbackBaseURL builds the callback_url sent to a gate. Empty means no
	// callback_url is sent.
	CallbackBaseURL string         `yaml:"callback_base_url"`
	Gates           []ApprovalGate `yaml:"gates"`
	Rules           []ApprovalRule `yaml:"rules"`
}

// ApprovalGate is one outside approval system. Type "http" is the only
// built-in type. Secrets come from the named env vars, never from the file.
type ApprovalGate struct {
	Name      string `yaml:"name"`
	Type      string `yaml:"type"`
	URL       string `yaml:"url"`
	SecretEnv string `yaml:"secret_env"`
	TokenEnv  string `yaml:"token_env"`
	Secret    []byte `yaml:"-"`
	Token     string `yaml:"-"`
}

// ApprovalRule says which changes go to which gate. An empty list matches all.
// The first rule that matches wins. Gate "none" means "not gated".
type ApprovalRule struct {
	Kinds           []string          `yaml:"kinds"`
	Env             []string          `yaml:"env"`
	ClusterSelector map[string]string `yaml:"cluster_selector"`
	Addons          []string          `yaml:"addons"`
	Categories      []string          `yaml:"categories"`
	Gate            string            `yaml:"gate"`
}

// Events configures where events are sent.
type Events struct {
	// Interval is how often the leader sends due events (default 5s).
	Interval time.Duration `yaml:"interval"`
	Sinks    []EventSink   `yaml:"sinks"`
}

// EventSink is one place events go. Type "webhook" is built in; any other
// type names a sink added with server.WithEventSink. URL and SecretEnv are
// for webhook only. Types lists prefixes of the event types the sink wants;
// empty means every event.
type EventSink struct {
	Name      string   `yaml:"name"`
	Type      string   `yaml:"type"`
	URL       string   `yaml:"url"`
	SecretEnv string   `yaml:"secret_env"`
	Types     []string `yaml:"types"`
	Secret    []byte   `yaml:"-"`
}

// Inventory is one outside cluster inventory. Type "http" is built in; any
// other type names an inventory added with server.WithClusterInventory. URL
// and TokenEnv are for http only. Interval is how often the leader reads the
// inventory again; the default is 1 hour.
type Inventory struct {
	Name     string `yaml:"name"`
	Type     string `yaml:"type"`
	URL      string `yaml:"url"`
	TokenEnv string `yaml:"token_env"`
	// IntervalSet is the interval as written; nil means "use the default".
	IntervalSet *time.Duration `yaml:"interval"`
	Interval    time.Duration  `yaml:"-"`
	Token       string         `yaml:"-"`
}

// AccessProvider is one outside cluster access provider. Type "http" is built
// in; any other type names a provider added with server.WithAccessProvider.
// URL and TokenEnv are for http only. A cluster picks a provider by this name
// in access.provider; "inline" is the built-in default and is reserved.
type AccessProvider struct {
	Name     string `yaml:"name"`
	Type     string `yaml:"type"`
	URL      string `yaml:"url"`
	TokenEnv string `yaml:"token_env"`
	Token    string `yaml:"-"`
}

// CatalogSource is one outside source of the addon catalog. Types "git" and
// "http" are built in; any other type names a source added with
// server.WithCatalogSource. URL and TokenEnv are for git and http only,
// Branch and Path for git only. Interval is how often the leader reads the
// source again; the default is 5 minutes.
type CatalogSource struct {
	Name string `yaml:"name"`
	Type string `yaml:"type"`
	// URL is https:// or file:// for git, and http:// or https:// for http.
	// It may not hold a user, a password, a query or a fragment.
	URL string `yaml:"url"`
	// Branch is the branch to read; the default is "main".
	Branch string `yaml:"branch"`
	// Path is the folder in the repository; the default "" is the root.
	Path string `yaml:"path"`
	// TokenEnv names the env var with the token. git sends it as the
	// basic-auth password, http as a bearer token.
	TokenEnv string `yaml:"token_env"`
	// IntervalSet is the interval as written; nil means "use the default".
	IntervalSet *time.Duration `yaml:"interval"`
	Interval    time.Duration  `yaml:"-"`
	Token       string         `yaml:"-"`
}

// CredentialStores holds the optional credential stores.
type CredentialStores struct {
	K8sSecret *K8sSecret `yaml:"k8s_secret"`
}

// K8sSecret configures the k8s-secret store. Namespaces is required: a ref in
// any other namespace is refused.
type K8sSecret struct {
	KubeconfigPath string   `yaml:"kubeconfig_path"` // "" means in-cluster
	Namespaces     []string `yaml:"namespaces"`
}

// Credentials holds the key of the db credential store.
type Credentials struct {
	DBKey []byte
}

// Auth configures static tokens and the group-to-role mapping.
type Auth struct {
	StaticTokens []StaticToken `yaml:"static_tokens"`
	Roles        Roles         `yaml:"roles"`
	// OIDC turns on browser login. It is nil when the section is absent.
	OIDC *OIDC `yaml:"oidc"`
}

// OIDC configures login with an OpenID Connect provider. Issuer is used
// exactly as written (it must equal the iss claim). The client secret comes
// from the env var named in ClientSecretEnv.
type OIDC struct {
	Issuer          string   `yaml:"issuer"`
	ClientID        string   `yaml:"client_id"`
	ClientSecretEnv string   `yaml:"client_secret_env"`
	Scopes          []string `yaml:"scopes"`
	Audiences       []string `yaml:"audiences"`
	SubjectClaim    string   `yaml:"subject_claim"`
	GroupsClaim     string   `yaml:"groups_claim"`
	// SessionMaxAgeSet and SessionIdleTimeoutSet are the values as written;
	// nil means "use the default".
	SessionMaxAgeSet      *time.Duration `yaml:"session_max_age"`
	SessionIdleTimeoutSet *time.Duration `yaml:"session_idle_timeout"`
	ClientSecret          string         `yaml:"-"`
	SessionMaxAge         time.Duration  `yaml:"-"`
	SessionIdleTimeout    time.Duration  `yaml:"-"`
}

// StaticToken is a bearer token for scripts and services.
type StaticToken struct {
	Name     string   `yaml:"name"`
	TokenEnv string   `yaml:"token_env"`
	Groups   []string `yaml:"groups"`
	Token    string   `yaml:"-"`
}

// Roles maps groups to the 3 roles.
type Roles struct {
	Admin    []string `yaml:"admin"`
	Operator []string `yaml:"operator"`
	Viewer   []string `yaml:"viewer"`
}

type file struct {
	Config         `yaml:",inline"`
	DatabaseURLEnv string `yaml:"database_url_env"`
	DBKeyEnv       string `yaml:"db_key_env"`
}

// Load reads the YAML file at path, applies defaults and reads secrets from env.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	f := file{
		Config: Config{
			Listen:    ":8080",
			OpsListen: ":9090",
			Reconcile: Reconcile{Interval: 60 * time.Second, OperationTimeout: 15 * time.Minute, MaxBackoff: 5 * time.Minute, CredentialRefresh: time.Hour,
				MaxCascadeDeletesPerMinute: 10, OrphanScanInterval: time.Hour, ClusterConcurrency: 10},
			Approval: Approval{PollInterval: 2 * time.Minute},
			Events:   Events{Interval: 5 * time.Second},
		},
		DatabaseURLEnv: "DATABASE_URL",
		DBKeyEnv:       "RUNTIME_MANAGER_DB_KEY",
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	c := f.Config
	for _, d := range []struct {
		name string
		v    time.Duration
	}{
		{"interval", c.Reconcile.Interval},
		{"operation_timeout", c.Reconcile.OperationTimeout},
		{"max_backoff", c.Reconcile.MaxBackoff},
		{"credential_refresh", c.Reconcile.CredentialRefresh},
		{"orphan_scan_interval", c.Reconcile.OrphanScanInterval},
	} {
		if d.v <= 0 {
			return Config{}, fmt.Errorf("config: reconcile.%s must be greater than 0, got %s", d.name, d.v)
		}
	}
	if c.Reconcile.MaxCascadeDeletesPerMinute <= 0 {
		return Config{}, fmt.Errorf("config: reconcile.max_cascade_deletes_per_minute must be greater than 0, got %d", c.Reconcile.MaxCascadeDeletesPerMinute)
	}
	if c.Reconcile.ClusterConcurrency < 1 {
		return Config{}, fmt.Errorf("config: reconcile.cluster_concurrency must be at least 1, got %d", c.Reconcile.ClusterConcurrency)
	}
	if c.Approval.PollInterval <= 0 {
		return Config{}, fmt.Errorf("config: approval.poll_interval must be greater than 0, got %s", c.Approval.PollInterval)
	}
	if err := c.Approval.resolveGates(); err != nil {
		return Config{}, err
	}
	if c.Events.Interval <= 0 {
		return Config{}, fmt.Errorf("config: events.interval must be greater than 0, got %s", c.Events.Interval)
	}
	if err := c.Events.resolveSinks(); err != nil {
		return Config{}, err
	}
	if err := c.resolveInventories(); err != nil {
		return Config{}, err
	}
	if err := c.resolveAccessProviders(); err != nil {
		return Config{}, err
	}
	if err := c.resolveCatalogSources(); err != nil {
		return Config{}, err
	}
	if err := c.Namespaces.Chart.resolve(); err != nil {
		return Config{}, err
	}
	if k := c.CredentialStores.K8sSecret; k != nil && len(k.Namespaces) == 0 {
		return Config{}, errors.New("config: credential_stores.k8s_secret.namespaces must list at least one namespace")
	}
	if c.DatabaseURL, err = mustEnv(f.DatabaseURLEnv); err != nil {
		return Config{}, err
	}
	k, err := mustEnv(f.DBKeyEnv)
	if err != nil {
		return Config{}, err
	}
	if c.Credentials.DBKey, err = base64.StdEncoding.DecodeString(k); err != nil {
		return Config{}, fmt.Errorf("config: %s is not base64: %w", f.DBKeyEnv, err)
	}
	if len(c.Credentials.DBKey) != 32 {
		return Config{}, fmt.Errorf("config: %s must decode to 32 bytes, got %d", f.DBKeyEnv, len(c.Credentials.DBKey))
	}
	if err := c.resolveExternalURL(); err != nil {
		return Config{}, err
	}
	if err := c.Auth.resolveOIDC(c.ExternalURL); err != nil {
		return Config{}, err
	}
	for i := range c.Auth.StaticTokens {
		st := &c.Auth.StaticTokens[i]
		if st.Token, err = mustEnv(st.TokenEnv); err != nil {
			return Config{}, fmt.Errorf("config: static token %q: %w", st.Name, err)
		}
	}
	return c, nil
}

func mustEnv(name string) (string, error) {
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("config: environment variable %s is not set", name)
	}
	return v, nil
}

// resolveGates checks each gate and reads its secrets from the environment.
// An error names the gate and the env var, never the secret.
func (a *Approval) resolveGates() error {
	seen := map[string]bool{}
	for i := range a.Gates {
		g := &a.Gates[i]
		if g.Name == "" {
			return fmt.Errorf("config: approval.gates[%d] needs a name", i)
		}
		if g.Name == "none" {
			return errors.New(`config: approval gate name "none" is reserved`)
		}
		if seen[g.Name] {
			return fmt.Errorf("config: approval gate %q is defined twice", g.Name)
		}
		seen[g.Name] = true
		if g.Type != "http" {
			return fmt.Errorf("config: approval gate %q has unknown type %q (the built-in type is http)", g.Name, g.Type)
		}
		if g.URL == "" {
			return fmt.Errorf("config: approval gate %q needs a url", g.Name)
		}
		if g.SecretEnv == "" {
			return fmt.Errorf("config: approval gate %q needs secret_env", g.Name)
		}
		sec, err := mustEnv(g.SecretEnv)
		if err != nil {
			return fmt.Errorf("config: approval gate %q: %w", g.Name, err)
		}
		g.Secret = []byte(sec)
		if g.TokenEnv != "" {
			if g.Token, err = mustEnv(g.TokenEnv); err != nil {
				return fmt.Errorf("config: approval gate %q: %w", g.Name, err)
			}
		}
	}
	return nil
}

// reserved are names no configured source or sink may take.
var reserved = map[string]bool{"builtin": true, "inline": true, "api": true}

// Reserved reports whether no source may take this name.
func Reserved(name string) bool { return reserved[name] }

// checkName checks that name is a DNS label, not reserved and not yet in
// seen, and adds it to seen. what names the section, for the error.
func checkName(what string, i int, name string, seen map[string]bool) error {
	switch {
	case name == "":
		return fmt.Errorf("config: %s[%d] needs a name", what, i)
	case !validate.DNSLabel(name):
		return fmt.Errorf("config: %s name %q must be a DNS label (a-z, 0-9, -; at most 63)", what, name)
	case reserved[name]:
		return fmt.Errorf("config: %s name %q is reserved", what, name)
	case seen[name]:
		return fmt.Errorf("config: %s %q is defined twice", what, name)
	}
	seen[name] = true
	return nil
}

// httpURL checks that u is an http or https URL with a host and trims a
// trailing "/". The error does not repeat the URL, which may hold a password.
func httpURL(u string) (string, error) {
	u = strings.TrimRight(u, "/")
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
		return "", errors.New("url must be an http or https URL with a host")
	}
	return u, nil
}

// resolveSinks checks each event sink and reads its secret from the
// environment. Whether a type other than webhook exists is checked by the
// server, which knows the added sinks. An error never holds the secret.
func (e *Events) resolveSinks() error {
	seen := map[string]bool{}
	for i := range e.Sinks {
		s := &e.Sinks[i]
		if err := checkName("events.sinks", i, s.Name, seen); err != nil {
			return err
		}
		if s.Type == "" {
			return fmt.Errorf("config: event sink %q needs a type (the built-in type is webhook)", s.Name)
		}
		if s.Type != "webhook" {
			if s.URL != "" || s.SecretEnv != "" {
				return fmt.Errorf("config: event sink %q: url and secret_env are only for type webhook", s.Name)
			}
			continue
		}
		if s.URL == "" {
			return fmt.Errorf("config: event sink %q needs a url", s.Name)
		}
		u, err := httpURL(s.URL)
		if err != nil {
			return fmt.Errorf("config: event sink %q: %w", s.Name, err)
		}
		s.URL = u
		if s.SecretEnv == "" {
			return fmt.Errorf("config: event sink %q needs secret_env", s.Name)
		}
		sec, err := mustEnv(s.SecretEnv)
		if err != nil {
			return fmt.Errorf("config: event sink %q: %w", s.Name, err)
		}
		s.Secret = []byte(sec)
	}
	return nil
}

// resolveInventories checks each inventory, applies the default interval and
// reads its token from the environment. Whether a type other than http
// exists is checked by the server, which knows the added inventories. An
// error never holds the token.
func (c *Config) resolveInventories() error {
	seen := map[string]bool{}
	for i := range c.Inventories {
		v := &c.Inventories[i]
		if err := checkName("inventories", i, v.Name, seen); err != nil {
			return err
		}
		v.Interval = time.Hour
		if v.IntervalSet != nil {
			if *v.IntervalSet <= 0 {
				return fmt.Errorf("config: inventory %q: interval must be greater than 0, got %s", v.Name, *v.IntervalSet)
			}
			v.Interval = *v.IntervalSet
		}
		if v.Type == "" {
			return fmt.Errorf("config: inventory %q needs a type (the built-in type is http)", v.Name)
		}
		if v.Type != "http" {
			if v.URL != "" || v.TokenEnv != "" {
				return fmt.Errorf("config: inventory %q: url and token_env are only for type http", v.Name)
			}
			continue
		}
		if v.URL == "" {
			return fmt.Errorf("config: inventory %q needs a url", v.Name)
		}
		u, err := httpURL(v.URL)
		if err != nil {
			return fmt.Errorf("config: inventory %q: %w", v.Name, err)
		}
		v.URL = u
		if v.TokenEnv != "" {
			if v.Token, err = mustEnv(v.TokenEnv); err != nil {
				return fmt.Errorf("config: inventory %q: %w", v.Name, err)
			}
		}
	}
	return nil
}

// resolveAccessProviders checks each access provider and reads its token from
// the environment. Whether a type other than http exists is checked by the
// server, which knows the added providers. An error never holds the token.
func (c *Config) resolveAccessProviders() error {
	seen := map[string]bool{}
	for i := range c.AccessProviders {
		v := &c.AccessProviders[i]
		if err := checkName("access_providers", i, v.Name, seen); err != nil {
			return err
		}
		if v.Type == "" {
			return fmt.Errorf("config: access provider %q needs a type (the built-in type is http)", v.Name)
		}
		if v.Type != "http" {
			if v.URL != "" || v.TokenEnv != "" {
				return fmt.Errorf("config: access provider %q: url and token_env are only for type http", v.Name)
			}
			continue
		}
		if v.URL == "" {
			return fmt.Errorf("config: access provider %q needs a url", v.Name)
		}
		u, err := httpURL(v.URL)
		if err != nil {
			return fmt.Errorf("config: access provider %q: %w", v.Name, err)
		}
		v.URL = u
		if v.TokenEnv != "" {
			if v.Token, err = mustEnv(v.TokenEnv); err != nil {
				return fmt.Errorf("config: access provider %q: %w", v.Name, err)
			}
		}
	}
	return nil
}

// resolveCatalogSources checks each catalog source, applies the defaults
// (interval 5m, branch main) and reads its token from the environment.
// Whether a type other than git and http exists, and whether the branch name
// is valid, is checked by the server when it builds the sources. An error
// never holds the token or the URL.
func (c *Config) resolveCatalogSources() error {
	seen := map[string]bool{}
	for i := range c.CatalogSources {
		v := &c.CatalogSources[i]
		if err := checkName("catalog_sources", i, v.Name, seen); err != nil {
			return err
		}
		v.Interval = 5 * time.Minute
		if v.IntervalSet != nil {
			if *v.IntervalSet <= 0 {
				return fmt.Errorf("config: catalog source %q: interval must be greater than 0, got %s", v.Name, *v.IntervalSet)
			}
			v.Interval = *v.IntervalSet
		}
		if v.Type == "" {
			return fmt.Errorf("config: catalog source %q needs a type (the built-in types are git and http)", v.Name)
		}
		if v.Type != "git" && v.Type != "http" {
			if v.URL != "" || v.Branch != "" || v.Path != "" || v.TokenEnv != "" {
				return fmt.Errorf("config: catalog source %q: url, branch, path and token_env are only for the built-in types git and http", v.Name)
			}
			continue
		}
		if v.URL == "" {
			return fmt.Errorf("config: catalog source %q needs a url", v.Name)
		}
		if v.Type == "http" {
			if err := v.resolveHTTP(); err != nil {
				return err
			}
			continue
		}
		u, err := url.Parse(v.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "file") {
			return fmt.Errorf("config: catalog source %q: url must start with https:// or file:// (ssh and http are not supported)", v.Name)
		}
		if u.User != nil {
			return fmt.Errorf("config: catalog source %q: url must not hold a user or password; give the token with token_env", v.Name)
		}
		if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return fmt.Errorf("config: catalog source %q: url must not hold a query or a fragment", v.Name)
		}
		if u.Scheme == "file" && v.TokenEnv != "" {
			return fmt.Errorf("config: catalog source %q: token_env is only for https urls", v.Name)
		}
		if v.Branch == "" {
			v.Branch = "main"
		}
		if v.Path, err = catgit.CleanPath(v.Path); err != nil {
			return fmt.Errorf("config: catalog source %q: %w", v.Name, err)
		}
		if v.TokenEnv != "" {
			if v.Token, err = mustEnv(v.TokenEnv); err != nil {
				return fmt.Errorf("config: catalog source %q: %w", v.Name, err)
			}
		}
	}
	return nil
}

// resolve checks the namespaces.chart block and fills its defaults. An empty
// block means the built-in chart.
func (n *NamespacesChart) resolve() error {
	if *n == (NamespacesChart{}) {
		return nil
	}
	if n.RepoURL == "" {
		return errors.New("config: namespaces.chart.repo_url is required when namespaces.chart is set")
	}
	u, err := url.Parse(n.RepoURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("config: namespaces.chart.repo_url must be an http or https URL with a host")
	}
	if u.User != nil {
		return errors.New("config: namespaces.chart.repo_url must not hold a user or password")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("config: namespaces.chart.repo_url must not hold a query or a fragment")
	}
	if n.Chart == "" {
		n.Chart = nschart.AddonName
	}
	if n.TargetRevision == "" {
		n.TargetRevision = nschart.Version
	}
	return nil
}

// resolveHTTP checks a catalog source of type http and reads its token.
func (v *CatalogSource) resolveHTTP() (err error) {
	if v.Branch != "" || v.Path != "" {
		return fmt.Errorf("config: catalog source %q: branch and path are only for type git", v.Name)
	}
	if v.TokenEnv != "" {
		if v.Token, err = mustEnv(v.TokenEnv); err != nil {
			return fmt.Errorf("config: catalog source %q: %w", v.Name, err)
		}
	}
	// New holds the rules for the URL and the token. Its error names the
	// source, and holds neither of them.
	if _, err = cathttp.New(cathttp.Options{Name: v.Name, URL: v.URL, Token: v.Token}); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}

// resolveExternalURL checks external_url, if set, trims a trailing "/",
// drops a default port (443 for https, 80 for http) and puts the scheme and
// host in lower case, so the value equals the Origin header a browser sends.
func (c *Config) resolveExternalURL() error {
	if c.ExternalURL == "" {
		return nil
	}
	u := strings.TrimRight(c.ExternalURL, "/")
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" ||
		p.User != nil || p.Path != "" || p.RawQuery != "" || p.ForceQuery || p.Fragment != "" {
		return errors.New("config: external_url must be scheme://host[:port] with an http or https scheme, no path and no query")
	}
	// url.Parse gives the scheme in lower case, so HTTPS:// counts too. The
	// host is stored in lower case as well: a provider compares the
	// redirect URI exactly.
	host := strings.ToLower(p.Host)
	if port := p.Port(); (p.Scheme == "https" && port == "443") || (p.Scheme == "http" && port == "80") {
		host = strings.TrimSuffix(host, ":"+port)
	}
	c.ExternalURL = p.Scheme + "://" + host
	return nil
}

// resolveOIDC checks auth.oidc, applies the defaults and reads the client
// secret from the environment. An error never holds the secret.
func (a *Auth) resolveOIDC(externalURL string) error {
	o := a.OIDC
	if o == nil {
		return nil
	}
	if externalURL == "" {
		return errors.New("config: auth.oidc needs external_url")
	}
	if p, err := url.Parse(o.Issuer); err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
		return errors.New("config: auth.oidc.issuer must be an http or https URL with a host")
	}
	if o.ClientID == "" {
		return errors.New("config: auth.oidc.client_id is required")
	}
	if len(o.Scopes) == 0 {
		o.Scopes = []string{"openid", "email", "profile", "groups"}
	}
	hasOpenID := false
	for _, sc := range o.Scopes {
		hasOpenID = hasOpenID || sc == "openid"
	}
	if !hasOpenID {
		return errors.New(`config: auth.oidc.scopes must include "openid"`)
	}
	if len(o.Audiences) == 0 {
		o.Audiences = []string{o.ClientID}
	}
	if o.SubjectClaim == "" {
		o.SubjectClaim = "email"
	}
	if o.GroupsClaim == "" {
		o.GroupsClaim = "groups"
	}
	o.SessionMaxAge, o.SessionIdleTimeout = 12*time.Hour, 2*time.Hour
	if o.SessionMaxAgeSet != nil {
		o.SessionMaxAge = *o.SessionMaxAgeSet
	}
	if o.SessionIdleTimeoutSet != nil {
		o.SessionIdleTimeout = *o.SessionIdleTimeoutSet
	}
	if o.SessionMaxAge <= 0 {
		return fmt.Errorf("config: auth.oidc.session_max_age must be greater than 0, got %s", o.SessionMaxAge)
	}
	if o.SessionIdleTimeout <= 0 {
		return fmt.Errorf("config: auth.oidc.session_idle_timeout must be greater than 0, got %s", o.SessionIdleTimeout)
	}
	if o.SessionIdleTimeout > o.SessionMaxAge {
		return fmt.Errorf("config: auth.oidc.session_idle_timeout (%s) must not be longer than session_max_age (%s)", o.SessionIdleTimeout, o.SessionMaxAge)
	}
	if o.ClientSecretEnv != "" {
		sec, err := mustEnv(o.ClientSecretEnv)
		if err != nil {
			return fmt.Errorf("config: auth.oidc.client_secret_env: %w", err)
		}
		o.ClientSecret = sec
	}
	return nil
}
