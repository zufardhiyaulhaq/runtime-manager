//go:build e2e

// Package e2e drives addon-manager against real ArgoCD and a real target
// cluster on kind. Run test/e2e/setup.sh first (make e2e does both).
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/zufardhiyaulhaq/addon-manager/pkg/server"
)

const cluster = "am-target"

var bg = context.Background()

func loadEnv(t *testing.T) map[string]string {
	t.Helper()
	path := os.Getenv("E2E_ENV_FILE")
	if path == "" {
		path = filepath.Join(".work", "env")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("run test/e2e/setup.sh first: %v", err)
	}
	defer f.Close()
	env := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		if k, v, ok := strings.Cut(s.Text(), "="); ok {
			env[k] = v
		}
	}
	return env
}

type client struct {
	t   *testing.T
	url string
}

func (c *client) call(method, path string, body any, hdr ...string) (int, map[string]any, http.Header) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.url+path, rd)
	req.Header.Set("Authorization", "Bearer e2e-admin")
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m, resp.Header
}

func (c *client) must(want int, method, path string, body any, hdr ...string) (map[string]any, http.Header) {
	c.t.Helper()
	code, m, h := c.call(method, path, body, hdr...)
	if code != want {
		c.t.Fatalf("%s %s = %d, want %d: %v", method, path, code, want, m)
	}
	return m, h
}

// waitOp polls an Operation until it ends.
func (c *client) waitOp(id string, d time.Duration) map[string]any {
	c.t.Helper()
	deadline := time.Now().Add(d)
	var op map[string]any
	for time.Now().Before(deadline) {
		_, op, _ = c.call("GET", "/v1/operations/"+id, nil)
		switch op["state"] {
		case "SUCCEEDED", "FAILED", "SUPERSEDED", "CANCELLED":
			return op
		}
		time.Sleep(3 * time.Second)
	}
	c.t.Fatalf("operation %s did not end in %s: %v", id, d, op)
	return nil
}

func startServer(t *testing.T, env map[string]string) *client {
	t.Helper()
	conn, err := pgx.Connect(bg, env["E2E_DATABASE_URL"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(bg, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	conn.Close(bg)
	t.Setenv("DATABASE_URL", env["E2E_DATABASE_URL"])
	t.Setenv("ADDON_MANAGER_DB_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	t.Setenv("E2E_ADMIN_TOKEN", "e2e-admin")
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(cfg, []byte("reconcile:\n  interval: 2s\n  operation_timeout: 5m\nauth:\n  static_tokens:\n  - {name: e2e, token_env: E2E_ADMIN_TOKEN, groups: [admins]}\n  roles:\n    admin: [admins]\n"), 0o600)
	apiL, _ := net.Listen("tcp", "127.0.0.1:0")
	opsL, _ := net.Listen("tcp", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	go func() {
		done <- server.Run(ctx, cfg, server.WithListeners(apiL, opsL), server.WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))))
	}()
	t.Cleanup(func() { cancel(); <-done })
	for i := 0; i < 100; i++ {
		if r, err := http.Get("http://" + opsL.Addr().String() + "/readyz"); err == nil && r.StatusCode == 200 {
			r.Body.Close()
			return &client{t: t, url: "http://" + apiL.Addr().String()}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("server not ready")
	return nil
}

func target(t *testing.T, env map[string]string) kubernetes.Interface {
	t.Helper()
	raw, err := os.ReadFile(env["E2E_TARGET_KUBECONFIG"])
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	return kubernetes.NewForConfigOrDie(cfg)
}

func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(3 * time.Second)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestE2E(t *testing.T) {
	env := loadEnv(t)
	c := startServer(t, env)
	kube := target(t, env)
	art := func(v string) map[string]any {
		return map[string]any{"repo_url": env["E2E_CHART_REPO"], "chart": env["E2E_CHART_NAME"], "target_revision": v}
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{"replicaCount": map[string]any{"type": "integer"}}}
	inst := "/v1/clusters/" + cluster + "/instances/podinfo"

	ok := t.Run("Onboard", func(t *testing.T) {
		c.t = t
		c.must(201, "POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": env["E2E_ARGOCD_URL"]})
		c.must(204, "PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": env["E2E_ARGOCD_TOKEN"]})
		c.must(201, "POST", "/v1/addons", map[string]any{"name": "podinfo", "category": "demo", "target_namespace": "podinfo"})
		c.must(201, "POST", "/v1/addons/podinfo/versions", map[string]any{"version": env["E2E_CHART_OLD"], "artifact": art(env["E2E_CHART_OLD"]), "status": "default", "values_schema": schema})
		c.must(201, "POST", "/v1/addons/podinfo/versions", map[string]any{"version": env["E2E_CHART_NEW"], "artifact": art(env["E2E_CHART_NEW"]), "values_schema": schema})
		kc, _ := os.ReadFile(env["E2E_TARGET_KUBECONFIG"])
		m, _ := c.must(201, "POST", "/v1/clusters", map[string]any{
			"name": cluster, "env": "test", "argocd_instance": "a1",
			"argocd_endpoint": map[string]any{"server": env["E2E_TARGET_ENDPOINT"]},
			"auth":            map[string]any{"strategy": "serviceaccount-token"},
			"access":          map[string]any{"kubeconfig": base64.StdEncoding.EncodeToString(kc)},
		})
		if m["state"] != "READY" {
			t.Fatalf("cluster = %v", m)
		}
		if _, err := kube.CoreV1().Secrets("kube-system").Get(bg, "argocd-manager-token", metav1.GetOptions{}); err != nil {
			t.Fatalf("token Secret on target: %v", err)
		}
	})
	ok = ok && t.Run("Install", func(t *testing.T) {
		c.t = t
		m, _ := c.must(201, "PUT", inst, map[string]any{"addon": "podinfo"})
		op := c.waitOp(m["operation"].(map[string]any)["id"].(string), 6*time.Minute)
		if op["state"] != "SUCCEEDED" {
			t.Fatalf("install = %v", op)
		}
		if _, err := kube.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{}); err != nil {
			t.Fatalf("deployment: %v", err)
		}
		_, cl, _ := c.call("GET", "/v1/clusters/"+cluster, nil)
		if cl["k8s_version"] == "" {
			t.Logf("k8s_version not read yet: %v", cl)
		}
	})
	ok = ok && t.Run("Upgrade", func(t *testing.T) {
		c.t = t
		_, _, h := c.call("GET", inst, nil)
		m, _ := c.must(200, "PUT", inst, map[string]any{"addon": "podinfo", "version": env["E2E_CHART_NEW"]}, "If-Match", h.Get("ETag"))
		op := c.waitOp(m["operation"].(map[string]any)["id"].(string), 6*time.Minute)
		if op["state"] != "SUCCEEDED" {
			t.Fatalf("upgrade = %v", op)
		}
		d, err := kube.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
		if err != nil || !strings.Contains(d.Spec.Template.Spec.Containers[0].Image, env["E2E_CHART_NEW"]) {
			t.Fatalf("image = %v err %v", d.Spec.Template.Spec.Containers[0].Image, err)
		}
	})
	ok = ok && t.Run("Values", func(t *testing.T) {
		c.t = t
		_, _, h := c.call("GET", inst, nil)
		m, _ := c.must(200, "PUT", inst, map[string]any{"addon": "podinfo", "version": env["E2E_CHART_NEW"], "values": map[string]any{"replicaCount": 2}}, "If-Match", h.Get("ETag"))
		op := c.waitOp(m["operation"].(map[string]any)["id"].(string), 6*time.Minute)
		if op["state"] != "SUCCEEDED" {
			t.Fatalf("values = %v", op)
		}
		waitFor(t, 3*time.Minute, "2 ready pods", func() bool {
			d, err := kube.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
			return err == nil && d.Status.ReadyReplicas == 2
		})
	})
	ok = ok && t.Run("Uninstall", func(t *testing.T) {
		c.t = t
		_, _, h := c.call("GET", inst, nil)
		m, _ := c.must(202, "DELETE", inst, nil, "If-Match", h.Get("ETag"))
		op := c.waitOp(m["id"].(string), 6*time.Minute)
		if op["state"] != "SUCCEEDED" {
			t.Fatalf("uninstall = %v", op)
		}
		waitFor(t, 3*time.Minute, "deployment gone", func() bool {
			_, err := kube.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
			return apierrors.IsNotFound(err)
		})
	})
	t.Run("TokenScope", func(t *testing.T) {
		body := fmt.Sprintf(`{"metadata":{"name":"scope-check","namespace":"argocd"},"spec":{"project":"default","destination":{"name":"in-cluster","namespace":"default"},"source":{"repoURL":%q,"chart":%q,"targetRevision":%q}}}`,
			env["E2E_CHART_REPO"], env["E2E_CHART_NAME"], env["E2E_CHART_OLD"])
		req, _ := http.NewRequest("POST", env["E2E_ARGOCD_URL"]+"/api/v1/applications", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+env["E2E_ARGOCD_TOKEN"])
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("create in project default = %d, want 403", resp.StatusCode)
		}
	})
}
