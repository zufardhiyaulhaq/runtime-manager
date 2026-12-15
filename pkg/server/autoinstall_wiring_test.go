package server_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// The service stopped right after a cluster became READY. The leader installs its
// addons after the next start.
func TestServerWiresAutoInstalls(t *testing.T) {
	st := dbEnv(t)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`,
		`INSERT INTO addons (name, target_namespace, install_selector) VALUES ('web', 'web', 'env=prod')`,
		`INSERT INTO addon_versions (addon, version, status, artifact) VALUES ('web', '1.0.0', 'default', '{"repo_url": "https://charts.example.com", "chart": "web", "target_revision": "1.0.0"}')`,
		`INSERT INTO clusters (name, env, provider, labels, argocd_instance, argocd_endpoint, auth_strategy, state, auto_install_since)
			VALUES ('c1', '', '', '{"env": "prod"}', 'a1', '{"server": "https://10.0.0.1:6443"}', 'exec', 'READY', now() - interval '1 hour')`,
	} {
		storetest.Exec(t, st, sql)
	}
	apiL, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	startConfig(t, apiL, st, "reconcile:\n  interval: 200ms\n")
	deadline := time.Now().Add(10 * time.Second)
	for {
		i, err := st.GetInstance(context.Background(), "c1", "web")
		if err == nil && i.Desired {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("instance web: %+v, err %v", i, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
