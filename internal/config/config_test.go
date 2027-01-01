package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/nschart"
)

func writeFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func key(n int) string { return base64.StdEncoding.EncodeToString(make([]byte, n)) }

func TestLoadDefaults(t *testing.T) {
	baseEnv(t)
	c, err := Load(writeFile(t, "{}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":8080" || c.OpsListen != ":9090" {
		t.Errorf("listen = %q %q", c.Listen, c.OpsListen)
	}
	if c.Reconcile.Interval != 60*time.Second || c.Reconcile.OperationTimeout != 15*time.Minute || c.Reconcile.MaxBackoff != 5*time.Minute {
		t.Errorf("reconcile = %+v", c.Reconcile)
	}
	if c.DatabaseURL != "postgres://x" || len(c.Credentials.DBKey) != 32 {
		t.Errorf("db = %q key len %d", c.DatabaseURL, len(c.Credentials.DBKey))
	}
}

// goodToken has 32 characters, the fewest that are allowed.
const goodToken = "0123456789abcdef0123456789abcdef"

func TestAdminToken(t *testing.T) {
	for _, c := range []struct {
		name, yaml, env, value string
		want                   string // the token
		err                    string // or a part of the error
	}{
		{"the default env var", "{}\n", "RM_ADMIN_TOKEN", goodToken, goodToken, ""},
		{"another env var", "admin_token_env: MY_TOKEN\n", "MY_TOKEN", goodToken + "-mine", goodToken + "-mine", ""},
		{"a line break at the end", "{}\n", "RM_ADMIN_TOKEN", goodToken + "\n", goodToken, ""},
		{"not set", "{}\n", "RM_ADMIN_TOKEN", "", "", "RM_ADMIN_TOKEN is not set"},
		{"another one not set", "admin_token_env: MY_TOKEN\n", "MY_TOKEN", "", "", "MY_TOKEN is not set"},
		{"31 characters", "{}\n", "RM_ADMIN_TOKEN", goodToken[1:], "", "RM_ADMIN_TOKEN must have at least 32 characters, got 31"},
		{"31 and a line break", "{}\n", "RM_ADMIN_TOKEN", goodToken[1:] + "\n", "", "got 31"},
		{"only spaces", "{}\n", "RM_ADMIN_TOKEN", strings.Repeat(" ", 40), "", "got 0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			baseEnv(t)
			t.Setenv(c.env, c.value)
			got, err := Load(writeFile(t, c.yaml))
			if c.err == "" {
				if err != nil || got.AdminToken != c.want {
					t.Fatalf("token = %q, err = %v", got.AdminToken, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Fatalf("err = %v, want %q", err, c.err)
			}
			if v := strings.TrimSpace(c.value); v != "" && strings.Contains(err.Error(), v) {
				t.Errorf("the error shows the token: %v", err)
			}
		})
	}
}

// TestAdminTokenInTheWrongPlace: a token in admin_token_env, where its name
// belongs, is not in the error.
func TestAdminTokenInTheWrongPlace(t *testing.T) {
	baseEnv(t)
	_, err := Load(writeFile(t, "admin_token_env: "+goodToken+"\n"))
	if err == nil || strings.Contains(err.Error(), goodToken) || !strings.Contains(err.Error(), "admin_token_env must be the name") {
		t.Errorf("err = %v", err)
	}
}

// TestConfigAuthRemoved: an old auth block stops the start, and the error
// says what to do. To ignore it would hide that SSO and roles are gone.
func TestConfigAuthRemoved(t *testing.T) {
	baseEnv(t)
	for name, body := range map[string]string{
		"static tokens": "auth:\n  static_tokens:\n  - {name: admin, token_env: RM_ADMIN_TOKEN, groups: [admins]}\n  roles:\n    admin: [admins]\n",
		"oidc":          "auth:\n  oidc: {issuer: https://idp.example.com, client_id: rm}\n",
		"empty map":     "auth: {}\n",
		"no value":      "auth:\n",
	} {
		_, err := Load(writeFile(t, body))
		if err == nil || !strings.Contains(err.Error(), "remove auth") || !strings.Contains(err.Error(), "RM_ADMIN_TOKEN") {
			t.Errorf("%s: err = %v, want what to do", name, err)
		}
	}
}

func TestLoadDBKeyWrongLength(t *testing.T) {
	baseEnv(t)
	t.Setenv("RUNTIME_MANAGER_DB_KEY", key(16))
	_, err := Load(writeFile(t, "{}\n"))
	if err == nil || !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("err = %v, want mention of 32 bytes", err)
	}
}

func TestLoadRejectsUnknownField(t *testing.T) {
	baseEnv(t)
	if _, err := Load(writeFile(t, "listn: \":1\"\n")); err == nil {
		t.Fatal("want error for unknown field")
	}
}

// baseEnv sets the 3 env vars that every config needs.
func baseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("RUNTIME_MANAGER_DB_KEY", key(32))
	t.Setenv("RM_ADMIN_TOKEN", goodToken)
}

func TestConfigCredentialStores(t *testing.T) {
	baseEnv(t)
	c, err := Load(writeFile(t, "{}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.CredentialStores.K8sSecret != nil {
		t.Errorf("absent section = %+v, want nil", c.CredentialStores.K8sSecret)
	}
	if c.Reconcile.CredentialRefresh != time.Hour {
		t.Errorf("credential_refresh = %v, want 1h", c.Reconcile.CredentialRefresh)
	}
	c, err = Load(writeFile(t, "credential_stores:\n  k8s_secret:\n    kubeconfig_path: /k\n    namespaces: [rm-e2e, b]\nreconcile:\n  credential_refresh: 30m\n"))
	if err != nil {
		t.Fatal(err)
	}
	k := c.CredentialStores.K8sSecret
	if k == nil || k.KubeconfigPath != "/k" || len(k.Namespaces) != 2 || k.Namespaces[0] != "rm-e2e" {
		t.Errorf("k8s_secret = %+v", k)
	}
	if c.Reconcile.CredentialRefresh != 30*time.Minute {
		t.Errorf("credential_refresh = %v", c.Reconcile.CredentialRefresh)
	}
}

func TestConfigK8sSecretNeedsNamespaces(t *testing.T) {
	baseEnv(t)
	for _, body := range []string{
		"credential_stores:\n  k8s_secret:\n    namespaces: []\n",
		"credential_stores:\n  k8s_secret: {}\n",
	} {
		_, err := Load(writeFile(t, body))
		if err == nil || !strings.Contains(err.Error(), "namespaces") {
			t.Errorf("body %q: err = %v, want mention of namespaces", body, err)
		}
	}
}

func TestConfigRejectsZeroDuration(t *testing.T) {
	baseEnv(t)
	for _, f := range []string{"interval", "operation_timeout", "max_backoff", "credential_refresh"} {
		for _, v := range []string{"0s", "-5s"} {
			_, err := Load(writeFile(t, "reconcile:\n  "+f+": "+v+"\n"))
			if err == nil || !strings.Contains(err.Error(), f) {
				t.Errorf("%s=%s: err = %v, want mention of %s", f, v, err, f)
			}
		}
	}
}

func TestConfigApprovalDefaults(t *testing.T) {
	baseEnv(t)
	c, err := Load(writeFile(t, "{}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Approval.PollInterval != 2*time.Minute || c.Reconcile.MaxCascadeDeletesPerMinute != 10 || c.Reconcile.OrphanScanInterval != time.Hour {
		t.Errorf("defaults = %+v %+v", c.Approval, c.Reconcile)
	}
	if len(c.Approval.Gates) != 0 || len(c.Approval.Rules) != 0 || c.Approval.CallbackBaseURL != "" {
		t.Errorf("approval = %+v", c.Approval)
	}
	if _, err := Load(writeFile(t, "approval:\n  poll_intervall: 1m\n")); err == nil {
		t.Error("unknown key accepted")
	}
	if _, err := Load(writeFile(t, "approval:\n  gates:\n  - {name: g, type: http, url: u, secret_env: S, nope: 1}\n")); err == nil {
		t.Error("unknown gate key accepted")
	}
}

func TestConfigApprovalGates(t *testing.T) {
	baseEnv(t)
	t.Setenv("GATE_SECRET", "shh")
	t.Setenv("GATE_TOKEN", "tok")
	c, err := Load(writeFile(t, `
approval:
  poll_interval: 30s
  callback_base_url: https://rm.example.com
  gates:
  - {name: board, type: http, url: https://approvals.example.com/api, secret_env: GATE_SECRET, token_env: GATE_TOKEN}
  rules:
  - {kinds: [install], cluster_selector: {env: prod, tier: critical}, gate: board}
`))
	if err != nil {
		t.Fatal(err)
	}
	g := c.Approval.Gates[0]
	if string(g.Secret) != "shh" || g.Token != "tok" || c.Approval.PollInterval != 30*time.Second {
		t.Errorf("gate = %+v", g)
	}
	r := c.Approval.Rules[0]
	if r.Gate != "board" || r.ClusterSelector["tier"] != "critical" || r.ClusterSelector["env"] != "prod" {
		t.Errorf("rule = %+v", r)
	}
}

func TestConfigApprovalGateErrors(t *testing.T) {
	baseEnv(t)
	t.Setenv("GATE_SECRET", "shh")
	for name, c := range map[string]struct{ yaml, want string }{
		"unset secret env": {"{name: board, type: http, url: u, secret_env: NOT_SET_SECRET}", "NOT_SET_SECRET"},
		"no secret_env":    {"{name: board, type: http, url: u}", "board"},
		"unknown type":     {"{name: board, type: carrier-pigeon, url: u, secret_env: GATE_SECRET}", "carrier-pigeon"},
		"unset token env":  {"{name: board, type: http, url: u, secret_env: GATE_SECRET, token_env: NOT_SET_TOKEN}", "NOT_SET_TOKEN"},
	} {
		_, err := Load(writeFile(t, "approval:\n  gates:\n  - "+c.yaml+"\n"))
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "board") {
			t.Errorf("%s: err = %v, want gate name and %q", name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "shh") {
			t.Errorf("%s: error holds the secret", name)
		}
	}
}

func TestConfigEventsDefaults(t *testing.T) {
	baseEnv(t)
	c, err := Load(writeFile(t, "{}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Events.Interval != 5*time.Second || len(c.Events.Sinks) != 0 {
		t.Errorf("events = %+v", c.Events)
	}
	if _, err := Load(writeFile(t, "events:\n  interval: 0s\n")); err == nil {
		t.Error("interval 0 accepted")
	}
	if _, err := Load(writeFile(t, "events:\n  sinks:\n  - {name: hook, type: webhook, url: https://h.example.com, secret_env: S, nope: 1}\n")); err == nil {
		t.Error("unknown sink key accepted")
	}
}

func TestConfigEventSinks(t *testing.T) {
	baseEnv(t)
	t.Setenv("HOOK_SECRET", "shh")
	c, err := Load(writeFile(t, `
events:
  interval: 2s
  sinks:
  - {name: hook, type: webhook, url: https://hooks.example.com/in/, secret_env: HOOK_SECRET, types: [operation., cluster.onboarded]}
  - {name: bus, type: private-bus}
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Events.Interval != 2*time.Second || len(c.Events.Sinks) != 2 {
		t.Fatalf("events = %+v", c.Events)
	}
	h := c.Events.Sinks[0]
	if h.Name != "hook" || h.Type != "webhook" || h.URL != "https://hooks.example.com/in" || string(h.Secret) != "shh" ||
		len(h.Types) != 2 || h.Types[0] != "operation." {
		t.Errorf("hook = %+v", h)
	}
	if b := c.Events.Sinks[1]; b.Name != "bus" || b.Type != "private-bus" || b.Secret != nil {
		t.Errorf("bus = %+v", b)
	}
}

func TestConfigEventSinkErrors(t *testing.T) {
	baseEnv(t)
	t.Setenv("HOOK_SECRET", "shh")
	ok := "url: https://h.example.com, secret_env: HOOK_SECRET"
	for name, c := range map[string]struct{ yaml, want string }{
		"no name":           {"- {type: webhook, " + ok + "}", "name"},
		"not a DNS label":   {"- {name: Hook_1, type: webhook, " + ok + "}", "Hook_1"},
		"too long":          {"- {name: " + strings.Repeat("a", 64) + ", type: webhook, " + ok + "}", "DNS label"},
		"reserved api":      {"- {name: api, type: webhook, " + ok + "}", "reserved"},
		"reserved builtin":  {"- {name: builtin, type: webhook, " + ok + "}", "reserved"},
		"reserved inline":   {"- {name: inline, type: webhook, " + ok + "}", "reserved"},
		"twice":             {"- {name: hook, type: webhook, " + ok + "}\n  - {name: hook, type: webhook, " + ok + "}", "twice"},
		"no type":           {"- {name: hook, " + ok + "}", "type"},
		"no url":            {"- {name: hook, type: webhook, secret_env: HOOK_SECRET}", "url"},
		"ftp url":           {"- {name: hook, type: webhook, url: ftp://h.example.com, secret_env: HOOK_SECRET}", "url"},
		"url without host":  {"- {name: hook, type: webhook, url: https://, secret_env: HOOK_SECRET}", "url"},
		"no secret_env":     {"- {name: hook, type: webhook, url: https://h.example.com}", "secret_env"},
		"unset secret env":  {"- {name: hook, type: webhook, url: https://h.example.com, secret_env: NOT_SET_SECRET}", "NOT_SET_SECRET"},
		"url on private":    {"- {name: hook, type: private-bus, url: https://h.example.com}", "webhook"},
		"secret on private": {"- {name: hook, type: private-bus, secret_env: HOOK_SECRET}", "webhook"},
	} {
		_, err := Load(writeFile(t, "events:\n  sinks:\n  "+c.yaml+"\n"))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "shh") {
			t.Errorf("%s: error holds the secret", name)
		}
	}
}

func TestConfigInventoriesDefaults(t *testing.T) {
	baseEnv(t)
	c, err := Load(writeFile(t, "{}\n"))
	if err != nil || len(c.Inventories) != 0 {
		t.Fatalf("inventories = %+v, err = %v", c.Inventories, err)
	}
	t.Setenv("INV_TOKEN", "shh")
	c, err = Load(writeFile(t, `
inventories:
- {name: cmdb, type: http, url: https://inv.example.com/api/, token_env: INV_TOKEN}
- {name: other, type: http, url: http://10.0.0.1:8080, interval: 30m}
- {name: private, type: private-inv, interval: 5m}
`))
	if err != nil || len(c.Inventories) != 3 {
		t.Fatalf("inventories = %+v, err = %v", c.Inventories, err)
	}
	a, b, p := c.Inventories[0], c.Inventories[1], c.Inventories[2]
	if a.URL != "https://inv.example.com/api" || a.Token != "shh" || a.Interval != time.Hour {
		t.Errorf("cmdb = %+v", a)
	}
	if b.Token != "" || b.Interval != 30*time.Minute {
		t.Errorf("other = %+v", b)
	}
	if p.Type != "private-inv" || p.Interval != 5*time.Minute || p.Token != "" {
		t.Errorf("private = %+v", p)
	}
}

func TestConfigInventoryErrors(t *testing.T) {
	baseEnv(t)
	t.Setenv("INV_TOKEN", "shh")
	ok := "url: https://inv.example.com, token_env: INV_TOKEN"
	for name, c := range map[string]struct{ yaml, want string }{
		"no name":          {"- {type: http, " + ok + "}", "name"},
		"not a DNS label":  {"- {name: Inv_1, type: http, " + ok + "}", "Inv_1"},
		"reserved builtin": {"- {name: builtin, type: http, " + ok + "}", "reserved"},
		"reserved api":     {"- {name: api, type: http, " + ok + "}", "reserved"},
		"twice":            {"- {name: i, type: http, " + ok + "}\n  - {name: i, type: http, " + ok + "}", "twice"},
		"no type":          {"- {name: i, " + ok + "}", "type"},
		"no url":           {"- {name: i, type: http}", "url"},
		"ftp url":          {"- {name: i, type: http, url: ftp://h.example.com}", "url"},
		"unset token env":  {"- {name: i, type: http, url: https://h.example.com, token_env: NOT_SET_TOKEN}", "NOT_SET_TOKEN"},
		"zero interval":    {"- {name: i, type: http, url: https://h.example.com, interval: 0s}", "interval"},
		"url on private":   {"- {name: i, type: private-inv, url: https://h.example.com}", "http"},
		"unknown key":      {"- {name: i, type: http, " + ok + ", nope: 1}", "nope"},
	} {
		_, err := Load(writeFile(t, "inventories:\n  "+c.yaml+"\n"))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "shh") {
			t.Errorf("%s: error holds the token", name)
		}
	}
}

// Settings that an older version had are refused, so nobody believes that they
// still work.
func TestConfigRemovedSettings(t *testing.T) {
	baseEnv(t)
	t.Setenv("GATE_SECRET", "shh")
	for name, c := range map[string]struct{ yaml, want string }{
		"access providers": {"access_providers:\n- {name: a, type: http, url: https://h.example.com}\n", "access_providers"},
		"env of a rule": {"approval:\n  gates:\n  - {name: board, type: http, url: https://h.example.com, secret_env: GATE_SECRET}\n" +
			"  rules:\n  - {kinds: [install], env: [prod], gate: board}\n", "env"},
	} {
		if _, err := Load(writeFile(t, c.yaml)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

func TestConfigCatalogSources(t *testing.T) {
	baseEnv(t)
	c, err := Load(writeFile(t, "{}\n"))
	if err != nil || len(c.CatalogSources) != 0 {
		t.Fatalf("catalog sources = %+v, err = %v", c.CatalogSources, err)
	}
	t.Setenv("CAT_TOKEN", "shh")
	c, err = Load(writeFile(t, `
catalog_sources:
- {name: shared, type: git, url: https://git.example.com/org/catalog.git, token_env: CAT_TOKEN}
- {name: local, type: git, url: "file:///srv/catalog", branch: release, path: /catalog/addons/, interval: 1m}
- {name: private, type: private-cat, interval: 10m}
`))
	if err != nil || len(c.CatalogSources) != 3 {
		t.Fatalf("catalog sources = %+v, err = %v", c.CatalogSources, err)
	}
	a, b, p := c.CatalogSources[0], c.CatalogSources[1], c.CatalogSources[2]
	if a.Type != "git" || a.URL != "https://git.example.com/org/catalog.git" || a.Branch != "main" || a.Path != "" || a.Token != "shh" || a.Interval != 5*time.Minute {
		t.Errorf("shared = %+v", a)
	}
	if b.URL != "file:///srv/catalog" || b.Branch != "release" || b.Path != "catalog/addons" || b.Token != "" || b.Interval != time.Minute {
		t.Errorf("local = %+v", b)
	}
	if p.Type != "private-cat" || p.Interval != 10*time.Minute || p.Branch != "" || p.Token != "" {
		t.Errorf("private = %+v", p)
	}
}

func TestConfigHTTPCatalogSources(t *testing.T) {
	baseEnv(t)
	t.Setenv("CAT_TOKEN", "shh")
	for name, c := range map[string]struct {
		yaml string
		want CatalogSource
	}{
		"https":          {"url: https://catalog.example.com/api", CatalogSource{URL: "https://catalog.example.com/api", Interval: 5 * time.Minute}},
		"http":           {"url: http://catalog.example.com", CatalogSource{URL: "http://catalog.example.com", Interval: 5 * time.Minute}},
		"token_env":      {"url: https://catalog.example.com, token_env: CAT_TOKEN", CatalogSource{URL: "https://catalog.example.com", TokenEnv: "CAT_TOKEN", Token: "shh", Interval: 5 * time.Minute}},
		"token on http":  {"url: http://catalog.example.com, token_env: CAT_TOKEN", CatalogSource{URL: "http://catalog.example.com", TokenEnv: "CAT_TOKEN", Token: "shh", Interval: 5 * time.Minute}},
		"interval is 1m": {"url: https://catalog.example.com, interval: 1m", CatalogSource{URL: "https://catalog.example.com", Interval: time.Minute}},
	} {
		cfg, err := Load(writeFile(t, "catalog_sources:\n  - {name: c, type: http, "+c.yaml+"}\n"))
		if err != nil || len(cfg.CatalogSources) != 1 {
			t.Errorf("%s: sources = %+v, err = %v", name, cfg.CatalogSources, err)
			continue
		}
		got := cfg.CatalogSources[0]
		got.IntervalSet = nil
		c.want.Name, c.want.Type = "c", "http"
		if got != c.want {
			t.Errorf("%s: source = %+v, want %+v", name, got, c.want)
		}
	}
}

// Each error names the source, and never the URL or the token.
func TestConfigHTTPCatalogSourceErrors(t *testing.T) {
	baseEnv(t)
	t.Setenv("CAT_TOKEN", "shh")
	t.Setenv("NEWLINE_TOKEN", "shh\n")
	const scheme = "url must start with http:// or https://"
	for name, c := range map[string]struct{ yaml, want string }{
		"no url":             {"token_env: CAT_TOKEN", "needs a url"},
		"branch":             {"url: https://secret-host.example.com, branch: main", "branch and path are only for type git"},
		"path":               {"url: https://secret-host.example.com, path: x", "branch and path are only for type git"},
		"ftp url":            {"url: ftp://secret-host.example.com", scheme},
		"file url":           {"url: file:///secret-host", scheme},
		"no scheme":          {"url: secret-host.example.com", scheme},
		"no host":            {"url: https:///secret-host", "host"},
		"a port and no host": {"url: 'https://:8443/secret-host'", "have a host"},
		"not a url":          {"url: 'https://secret-host.example.com/%zz'", "url"},
		"user":               {"url: https://secret-host@catalog.example.com", "token_env"},
		"user and password":  {"url: https://u:secret-host@catalog.example.com", "token_env"},
		"query":              {"url: 'https://secret-host.example.com?a=b'", "query"},
		"empty query":        {"url: 'https://secret-host.example.com?'", "query"},
		"fragment":           {"url: 'https://secret-host.example.com#a'", "fragment"},
		"empty fragment":     {"url: 'https://secret-host.example.com/#'", "fragment"},
		"unset token env":    {"url: https://secret-host.example.com, token_env: NOT_SET_TOKEN", "NOT_SET_TOKEN"},
		"newline in a token": {"url: https://secret-host.example.com, token_env: NEWLINE_TOKEN", "token holds a control character"},
		"zero interval":      {"url: https://secret-host.example.com, interval: 0s", "interval"},
	} {
		_, err := Load(writeFile(t, "catalog_sources:\n  - {name: cat-a, type: http, "+c.yaml+"}\n"))
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "config: ") || !strings.Contains(msg, `"cat-a"`) || !strings.Contains(msg, c.want) {
			t.Errorf("%s: err = %q, want the source and %q", name, msg, c.want)
		}
		if strings.Contains(msg, "shh") || strings.Contains(msg, "secret-host") {
			t.Errorf("%s: error holds the token or the URL: %q", name, msg)
		}
	}
}

func TestConfigCatalogSourceErrors(t *testing.T) {
	baseEnv(t)
	t.Setenv("CAT_TOKEN", "shh")
	ok := "url: https://git.example.com/c.git, token_env: CAT_TOKEN"
	for name, c := range map[string]struct{ yaml, want string }{
		"no name":           {"- {type: git, " + ok + "}", "name"},
		"not a DNS label":   {"- {name: Cat_1, type: git, " + ok + "}", "Cat_1"},
		"reserved api":      {"- {name: api, type: git, " + ok + "}", "reserved"},
		"reserved builtin":  {"- {name: builtin, type: git, " + ok + "}", "reserved"},
		"twice":             {"- {name: c, type: git, " + ok + "}\n  - {name: c, type: git, " + ok + "}", "twice"},
		"no type":           {"- {name: c, " + ok + "}", "the built-in types are git and http"},
		"no url":            {"- {name: c, type: git}", "url"},
		"ssh url":           {"- {name: c, type: git, url: \"ssh://git@git.example.com/c.git\"}", "https"},
		"scp url":           {"- {name: c, type: git, url: \"git@git.example.com:org/c.git\"}", "https"},
		"http url":          {"- {name: c, type: git, url: \"http://git.example.com/c.git\"}", "https"},
		"password in url":   {"- {name: c, type: git, url: \"https://u:shh@git.example.com/c.git\"}", "token_env"},
		"query in url":      {"- {name: c, type: git, url: \"https://git.example.com/c.git?t=shh\"}", "query"},
		"unset token env":   {"- {name: c, type: git, url: https://git.example.com/c.git, token_env: NOT_SET_TOKEN}", "NOT_SET_TOKEN"},
		"token on file":     {"- {name: c, type: git, url: \"file:///srv/c\", token_env: CAT_TOKEN}", "https"},
		"zero interval":     {"- {name: c, type: git, " + ok + ", interval: 0s}", "interval"},
		"dot dot path":      {"- {name: c, type: git, " + ok + ", path: a/../b}", "path"},
		"url on private":    {"- {name: c, type: private-cat, url: https://git.example.com/c.git}", "only for the built-in types git and http"},
		"branch on private": {"- {name: c, type: private-cat, branch: x}", "only for the built-in types git and http"},
		"path on private":   {"- {name: c, type: private-cat, path: x}", "only for the built-in types git and http"},
		"token on private":  {"- {name: c, type: private-cat, token_env: CAT_TOKEN}", "only for the built-in types git and http"},
		"unknown key":       {"- {name: c, type: git, " + ok + ", nope: 1}", "nope"},
	} {
		_, err := Load(writeFile(t, "catalog_sources:\n  "+c.yaml+"\n"))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "shh") {
			t.Errorf("%s: error holds the token", name)
		}
	}
}

func TestExternalURLErrors(t *testing.T) {
	baseEnv(t)
	for name, v := range map[string]string{
		"path": "https://rm.example.com/app", "query": "https://rm.example.com?x=1", "no scheme": "rm.example.com",
	} {
		_, err := Load(writeFile(t, "external_url: "+v+"\n"))
		if err == nil || !strings.Contains(err.Error(), "external_url") || !strings.HasPrefix(err.Error(), "config: ") {
			t.Errorf("%s: err = %v, want mention of external_url", name, err)
		}
	}
}

// TestExternalURLDropsDefaultPort: a default port is dropped, and the scheme
// and host are lower case, so the value equals the Origin a browser sends
// and the redirect URI a provider compares exactly.
func TestExternalURLDropsDefaultPort(t *testing.T) {
	baseEnv(t)
	for in, want := range map[string]string{
		"https://rm.example.com:443/": "https://rm.example.com",
		"http://rm.example.com:80":    "http://rm.example.com",
		"HTTPS://rm.example.com:443":  "https://rm.example.com",
		"HTTPS://RM.Example.COM":      "https://rm.example.com",
		"Http://RM.example.com:8080/": "http://rm.example.com:8080",
		"https://[2001:DB8::1]:8443":  "https://[2001:db8::1]:8443",
		"https://[2001:db8::1]:443":   "https://[2001:db8::1]",
		"https://rm.example.com:8443": "https://rm.example.com:8443",
		"http://rm.example.com:443":   "http://rm.example.com:443",
		"https://rm.example.com:80":   "https://rm.example.com:80",
		"http://127.0.0.1:8080":       "http://127.0.0.1:8080",
		"https://rm.example.com":      "https://rm.example.com",
	} {
		c, err := Load(writeFile(t, "external_url: "+in+"\n"))
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if c.ExternalURL != want {
			t.Errorf("%s = %q, want %q", in, c.ExternalURL, want)
		}
	}
}

func TestConfigClusterConcurrency(t *testing.T) {
	baseEnv(t)
	c, err := Load(writeFile(t, "{}\n"))
	if err != nil || c.Reconcile.ClusterConcurrency != 10 {
		t.Errorf("default = %d, err %v, want 10", c.Reconcile.ClusterConcurrency, err)
	}
	c, err = Load(writeFile(t, "reconcile: {cluster_concurrency: 1}\n"))
	if err != nil || c.Reconcile.ClusterConcurrency != 1 {
		t.Errorf("set to 1 = %d, err %v", c.Reconcile.ClusterConcurrency, err)
	}
	for _, v := range []string{"0", "-1"} {
		_, err := Load(writeFile(t, "reconcile: {cluster_concurrency: "+v+"}\n"))
		if err == nil || !strings.Contains(err.Error(), "reconcile.cluster_concurrency must be at least 1") {
			t.Errorf("%s: err = %v", v, err)
		}
	}
}

func TestNamespacesChartDefault(t *testing.T) {
	baseEnv(t)
	c, err := Load(writeFile(t, "{}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.NamespaceChart(); got != nschart.Default() {
		t.Errorf("NamespaceChart() = %+v, want %+v", got, nschart.Default())
	}
}

func TestNamespacesChartOverride(t *testing.T) {
	baseEnv(t)
	c, err := Load(writeFile(t, "namespaces:\n  chart:\n    repo_url: https://charts.example.com\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := nschart.Chart{RepoURL: "https://charts.example.com", Chart: "system-namespaces", TargetRevision: "0.1.0"}
	if got := c.NamespaceChart(); got != want {
		t.Errorf("NamespaceChart() = %+v, want %+v", got, want)
	}
	c, err = Load(writeFile(t, "namespaces:\n  chart:\n    repo_url: http://charts.example.com/r\n    chart: ns\n    target_revision: 0.2.0\n"))
	if err != nil {
		t.Fatal(err)
	}
	want = nschart.Chart{RepoURL: "http://charts.example.com/r", Chart: "ns", TargetRevision: "0.2.0"}
	if got := c.NamespaceChart(); got != want {
		t.Errorf("NamespaceChart() = %+v, want %+v", got, want)
	}
}

func TestNamespacesChartNoRepo(t *testing.T) {
	baseEnv(t)
	for _, body := range []string{
		"namespaces:\n  chart:\n    chart: x\n",
		"namespaces:\n  chart:\n    target_revision: 0.2.0\n",
	} {
		_, err := Load(writeFile(t, body))
		if err == nil || !strings.Contains(err.Error(), "namespaces.chart.repo_url") {
			t.Errorf("%q: err = %v, want one that names namespaces.chart.repo_url", body, err)
		}
	}
}

func TestNamespacesChartBadScheme(t *testing.T) {
	baseEnv(t)
	for _, u := range []string{"ftp://charts.example.com", "charts.example.com", "oci://charts.example.com", "https://"} {
		_, err := Load(writeFile(t, "namespaces:\n  chart:\n    repo_url: "+u+"\n"))
		if err == nil || !strings.Contains(err.Error(), "http or https") {
			t.Errorf("%q: err = %v, want one that says http or https", u, err)
		}
	}
}

func TestNamespacesChartRepoURLParts(t *testing.T) {
	baseEnv(t)
	for _, tc := range []struct{ url, want string }{
		{"https://u:p@charts.example.com", "user or password"},
		{"https://u@charts.example.com", "user or password"},
		{"https://charts.example.com?x=1", "query or a fragment"},
		{"https://charts.example.com?", "query or a fragment"},
		{"https://charts.example.com#top", "query or a fragment"},
	} {
		_, err := Load(writeFile(t, "namespaces:\n  chart:\n    repo_url: \""+tc.url+"\"\n"))
		if err == nil || !strings.Contains(err.Error(), "namespaces.chart.repo_url") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: err = %v, want one that names namespaces.chart.repo_url and says %q", tc.url, err, tc.want)
		}
	}
}
