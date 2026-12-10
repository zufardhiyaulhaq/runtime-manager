package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("RUNTIME_MANAGER_DB_KEY", key(32))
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

func TestLoadMissingEnvSecret(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("RUNTIME_MANAGER_DB_KEY", key(32))
	_, err := Load(writeFile(t, "auth:\n  static_tokens:\n  - name: ci\n    token_env: X_TOKEN\n    groups: [admins]\n"))
	if err == nil || !strings.Contains(err.Error(), "X_TOKEN") {
		t.Fatalf("err = %v, want mention of X_TOKEN", err)
	}
}

func TestLoadStaticTokenFromEnv(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("RUNTIME_MANAGER_DB_KEY", key(32))
	t.Setenv("X_TOKEN", "s3cret")
	c, err := Load(writeFile(t, "auth:\n  static_tokens:\n  - name: ci\n    token_env: X_TOKEN\n    groups: [admins]\n  roles:\n    admin: [admins]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Auth.StaticTokens) != 1 || c.Auth.StaticTokens[0].Token != "s3cret" || c.Auth.Roles.Admin[0] != "admins" {
		t.Errorf("auth = %+v", c.Auth)
	}
}

func TestLoadDBKeyWrongLength(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("RUNTIME_MANAGER_DB_KEY", key(16))
	_, err := Load(writeFile(t, "{}\n"))
	if err == nil || !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("err = %v, want mention of 32 bytes", err)
	}
}

func TestLoadRejectsUnknownField(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("RUNTIME_MANAGER_DB_KEY", key(32))
	if _, err := Load(writeFile(t, "listn: \":1\"\n")); err == nil {
		t.Fatal("want error for unknown field")
	}
}
