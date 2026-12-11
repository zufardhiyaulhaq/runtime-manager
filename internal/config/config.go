// Package config loads the runtime-manager configuration file. Secrets never
// live in the file: it names environment variables, and Load reads them.
package config

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the loaded configuration with defaults applied and secrets resolved.
type Config struct {
	Listen      string      `yaml:"listen"`
	OpsListen   string      `yaml:"ops_listen"`
	DatabaseURL string      `yaml:"-"`
	Reconcile   Reconcile   `yaml:"reconcile"`
	Credentials Credentials `yaml:"-"`
	// CredentialStores enables extra credential stores. A store is on only
	// when its section is present.
	CredentialStores CredentialStores `yaml:"credential_stores"`
	Auth             Auth             `yaml:"auth"`
	Approval         Approval         `yaml:"approval"`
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
				MaxCascadeDeletesPerMinute: 10, OrphanScanInterval: time.Hour},
			Approval: Approval{PollInterval: 2 * time.Minute},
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
	if c.Approval.PollInterval <= 0 {
		return Config{}, fmt.Errorf("config: approval.poll_interval must be greater than 0, got %s", c.Approval.PollInterval)
	}
	if err := c.Approval.resolveGates(); err != nil {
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
