//go:build e2e

// Package e2e drives runtime-manager against real ArgoCD and 2 real target
// clusters on kind. Run test/e2e/setup.sh first (make e2e does both).
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

const (
	t1 = "rm-target-1"
	t2 = "rm-target-2"
	// secretNS holds the Secrets the k8s-secret store may read (setup.sh).
	secretNS = "rm-e2e"
	// badServer is an address nothing answers on.
	badServer = "https://10.255.255.1:6443"
)

var bg = context.Background()

func ref(secret, key string) string { return "k8s-secret://" + secretNS + "/" + secret + "/" + key }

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
	for _, k := range []string{"E2E_ARGOCD_KUBECONFIG", "E2E_TARGET1_KUBECONFIG", "E2E_TARGET2_KUBECONFIG", "E2E_TARGET1_ENDPOINT", "E2E_TARGET2_ENDPOINT", "E2E_TARGET1_IP", "E2E_CHARTS_URL"} {
		if env[k] == "" {
			t.Fatalf("%s is missing from %s: run test/e2e/setup.sh again", k, path)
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
	code, raw, h := c.raw(method, path, body, hdr...)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return code, m, h
}

func (c *client) raw(method, path string, body any, hdr ...string) (int, []byte, http.Header) {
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
	return resp.StatusCode, raw, resp.Header
}

func (c *client) must(want int, method, path string, body any, hdr ...string) (map[string]any, http.Header) {
	c.t.Helper()
	code, m, h := c.call(method, path, body, hdr...)
	if code != want {
		c.t.Fatalf("%s %s = %d, want %d: %v", method, path, code, want, m)
	}
	return m, h
}

// etag reads the ETag of a resource.
func (c *client) etag(path string) string {
	c.t.Helper()
	_, h := c.must(200, "GET", path, nil)
	return h.Get("ETag")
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

// succeeds waits for an Operation and fails the test unless it SUCCEEDED.
func (c *client) succeeds(id string, d time.Duration, what string) map[string]any {
	c.t.Helper()
	op := c.waitOp(id, d)
	if op["state"] != "SUCCEEDED" {
		c.t.Fatalf("%s = %v", what, op)
	}
	return op
}

// opID reads the Operation id from an instance write ({"operation": {...}})
// or from an Operation itself.
func opID(m map[string]any) string {
	if op, ok := m["operation"].(map[string]any); ok {
		id, _ := op["id"].(string)
		return id
	}
	id, _ := m["id"].(string)
	return id
}

// hasAudit reports whether the audit log of a cluster has an entry with action.
func (c *client) hasAudit(cluster, action string) bool {
	c.t.Helper()
	m, _ := c.must(200, "GET", "/v1/audit?object=cluster/"+cluster, nil)
	items, _ := m["items"].([]any)
	for _, it := range items {
		if e, _ := it.(map[string]any); e["action"] == action {
			return true
		}
	}
	return false
}

// setReplicas changes the values of the podinfo instance on a cluster, waits
// for the Operation, then checks that ArgoCD applied it on the cluster.
func (c *client) setReplicas(cluster string, kube kubernetes.Interface, n int) {
	c.t.Helper()
	path := "/v1/clusters/" + cluster + "/instances/podinfo"
	cur, h := c.must(200, "GET", path, nil)
	m, _ := c.must(200, "PUT", path, map[string]any{"addon": "podinfo", "version": cur["version"], "values": map[string]any{"replicaCount": n}}, "If-Match", h.Get("ETag"))
	c.succeeds(opID(m), 6*time.Minute, cluster+" values change")
	waitFor(c.t, 3*time.Minute, fmt.Sprintf("%s: podinfo with %d replicas", cluster, n), func() bool {
		d, err := kube.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
		return err == nil && d.Spec.Replicas != nil && int(*d.Spec.Replicas) == n
	})
}

// argo reads real ArgoCD directly, to check what runtime-manager did.
type argo struct {
	t     *testing.T
	url   string
	token string
}

func (a *argo) do(method, path string) (int, []byte) {
	a.t.Helper()
	return a.send(method, path, nil)
}

// send is do with a JSON body.
func (a *argo) send(method, path string, body any) (int, []byte) {
	a.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, a.url+path, rd)
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func (a *argo) items(path string, q url.Values) []map[string]any {
	a.t.Helper()
	code, raw := a.do("GET", path+"?"+q.Encode())
	if code != 200 {
		a.t.Fatalf("ArgoCD GET %s?%s = %d: %s", path, q.Encode(), code, raw)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		a.t.Fatal(err)
	}
	return out.Items
}

// servers lists the servers of the cluster records named name. It lists
// every record and filters here: ArgoCD's ?name= filter returns only the
// first match, so it would hide a duplicate record.
func (a *argo) servers(name string) []string {
	a.t.Helper()
	var out []string
	for _, r := range a.items("/api/v1/clusters", url.Values{}) {
		if r["name"] == name {
			out = append(out, fmt.Sprint(r["server"]))
		}
	}
	return out
}

// wantServers fails unless the records named name are exactly at want.
func (a *argo) wantServers(name string, want ...string) {
	a.t.Helper()
	if got := a.servers(name); fmt.Sprint(got) != fmt.Sprint(want) {
		a.t.Fatalf("ArgoCD records named %s are at %v, want %v", name, got, want)
	}
}

// recordsAt counts the cluster records at server.
func (a *argo) recordsAt(server string) int {
	a.t.Helper()
	n := 0
	for _, r := range a.items("/api/v1/clusters", url.Values{"server": {server}}) {
		if r["server"] == server {
			n++
		}
	}
	return n
}

// app returns the Application, or nil when ArgoCD has none with that name.
func (a *argo) app(name string) map[string]any {
	a.t.Helper()
	for _, it := range a.items("/api/v1/applications", url.Values{"name": {name}}) {
		if md, _ := it["metadata"].(map[string]any); md["name"] == name {
			return it
		}
	}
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
	t.Setenv("RUNTIME_MANAGER_DB_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	t.Setenv("E2E_ADMIN_TOKEN", "e2e-admin")
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	// credential_refresh is short so TestE2ERenewCA sees the refresh quickly.
	yaml := fmt.Sprintf(`reconcile:
  interval: 2s
  operation_timeout: 5m
  credential_refresh: 3s
credential_stores:
  k8s_secret:
    kubeconfig_path: %q
    namespaces: [%s]
auth:
  static_tokens:
  - {name: e2e, token_env: E2E_ADMIN_TOKEN, groups: [admins]}
  roles:
    admin: [admins]
`, env["E2E_ARGOCD_KUBECONFIG"], secretNS)
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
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

func kubeClient(t *testing.T, path string) kubernetes.Interface {
	t.Helper()
	raw, err := os.ReadFile(path)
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

// throwawayCA is a CA certificate that signs nothing, to add to a real CA.
func throwawayCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "rm-e2e-throwaway-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// splitPEM separates the certificate blocks from the other (key) blocks.
func splitPEM(b []byte) (cert, key []byte) {
	for {
		var blk *pem.Block
		if blk, b = pem.Decode(b); blk == nil {
			return cert, key
		}
		if blk.Type == "CERTIFICATE" {
			cert = append(cert, pem.EncodeToMemory(blk)...)
		} else {
			key = append(key, pem.EncodeToMemory(blk)...)
		}
	}
}

// TestE2E runs the cluster lifecycle as one chain: each step needs the state
// the step before it left. A failed step skips the rest of the chain.
func TestE2E(t *testing.T) {
	env := loadEnv(t)
	c := startServer(t, env)
	k1 := kubeClient(t, env["E2E_TARGET1_KUBECONFIG"])
	k2 := kubeClient(t, env["E2E_TARGET2_KUBECONFIG"])
	kArgo := kubeClient(t, env["E2E_ARGOCD_KUBECONFIG"])
	ad := &argo{t: t, url: env["E2E_ARGOCD_URL"], token: env["E2E_ARGOCD_ADMIN_TOKEN"]}
	use := func(st *testing.T) { c.t, ad.t = st, st }

	art := func(v string) map[string]any {
		return map[string]any{"repo_url": env["E2E_CHART_REPO"], "chart": env["E2E_CHART_NAME"], "target_revision": v}
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{"replicaCount": map[string]any{"type": "integer"}}}
	ep1, ep2 := env["E2E_TARGET1_ENDPOINT"], env["E2E_TARGET2_ENDPOINT"]
	ipServer := "https://" + env["E2E_TARGET1_IP"] + ":6443"
	clusterPath := func(name string) string { return "/v1/clusters/" + name }
	t2Spec := func(name string) map[string]any {
		return map[string]any{
			"name": name, "env": "test", "labels": map[string]string{"env": "test"}, "argocd_instance": "a1",
			"argocd_endpoint": map[string]any{"server": ep2, "ca_ref": ref("target2-login", "ca.crt"), "client_cert_ref": ref("target2-login", "client.pem")},
			"auth":            map[string]any{"strategy": "client-cert"},
		}
	}
	podinfoGone := func(kube kubernetes.Interface) func() bool {
		return func() bool {
			_, err := kube.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
			return apierrors.IsNotFound(err)
		}
	}
	marker := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "rm-e2e-marker"}, Data: map[string]string{"kept": "yes"}}

	ok := t.Run("TestE2EOnboardBoth", func(t *testing.T) {
		use(t)
		c.must(201, "POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": env["E2E_ARGOCD_URL"]})
		c.must(204, "PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": env["E2E_ARGOCD_TOKEN"]})
		c.must(201, "POST", "/v1/addons", map[string]any{"name": "system-namespaces", "category": "system", "target_namespace": "default"})
		c.must(201, "POST", "/v1/addons/system-namespaces/versions", map[string]any{"version": "0.1.0", "status": "default",
			"artifact": map[string]any{"repo_url": env["E2E_CHARTS_URL"], "chart": "system-namespaces", "target_revision": "0.1.0"}})
		c.must(201, "POST", "/v1/addons", map[string]any{"name": "podinfo", "category": "demo", "target_namespace": "podinfo", "install_selector": "env=test"})
		c.must(201, "POST", "/v1/addons/podinfo/versions", map[string]any{"version": env["E2E_CHART_OLD"], "artifact": art(env["E2E_CHART_OLD"]), "status": "default", "values_schema": schema})
		c.must(201, "POST", "/v1/addons/podinfo/versions", map[string]any{"version": env["E2E_CHART_NEW"], "artifact": art(env["E2E_CHART_NEW"]), "values_schema": schema})

		onboarded := map[string]map[string]any{}
		onboarded[t1], _ = c.must(201, "POST", "/v1/clusters", map[string]any{
			"name": t1, "env": "test", "labels": map[string]string{"env": "test"}, "argocd_instance": "a1",
			"argocd_endpoint": map[string]any{"server": ep1},
			"auth":            map[string]any{"strategy": "serviceaccount-token"},
			"access":          map[string]any{"kubeconfig_ref": ref("target1-admin", "kubeconfig")},
		})
		onboarded[t2], _ = c.must(201, "POST", "/v1/clusters", t2Spec(t2))
		for name, kube := range map[string]kubernetes.Interface{t1: k1, t2: k2} {
			m := onboarded[name]
			if m["state"] != "READY" {
				t.Fatalf("%s = %v", name, m)
			}
			auto, _ := m["auto_installs"].([]any)
			if len(auto) != 1 {
				t.Fatalf("%s auto_installs = %v, want podinfo only", name, auto)
			}
			ai, _ := auto[0].(map[string]any)
			id, _ := ai["operation_id"].(string)
			if ai["addon"] != "podinfo" || id == "" || ai["error"] != nil {
				t.Fatalf("%s auto_installs = %v", name, auto)
			}
			c.succeeds(id, 6*time.Minute, name+" auto-install")
			if _, err := kube.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{}); err != nil {
				t.Fatalf("%s: podinfo Deployment: %v", name, err)
			}
		}
		if v, _ := onboarded[t1]["k8s_version"].(string); v == "" {
			t.Fatalf("%s k8s_version is empty: %v", t1, onboarded[t1])
		}
		if _, err := k1.CoreV1().ServiceAccounts("kube-system").Get(bg, "argocd-manager", metav1.GetOptions{}); err != nil {
			t.Fatalf("ServiceAccount on %s: %v", t1, err)
		}
		ad.wantServers(t1, ep1)
		ad.wantServers(t2, ep2)
	})
	ok = ok && t.Run("TestE2ECapabilities", func(t *testing.T) {
		use(t)
		for _, name := range []string{t1, t2} {
			waitFor(t, 3*time.Minute, name+" capabilities list podinfo", func() bool {
				m, _ := c.must(200, "GET", clusterPath(name)+"/capabilities", nil)
				cats, _ := m["categories"].(map[string]any)
				demo, _ := cats["demo"].([]any)
				for _, e := range demo {
					if em, _ := e.(map[string]any); em["instance"] == "podinfo" && em["addon"] == "podinfo" {
						return true
					}
				}
				return false
			})
		}
	})
	// Upgrade and uninstall are the M1 flows; they run here on target 1.
	ok = ok && t.Run("TestE2EUpgrade", func(t *testing.T) {
		use(t)
		inst := clusterPath(t1) + "/instances/podinfo"
		m, _ := c.must(200, "PUT", inst, map[string]any{"addon": "podinfo", "version": env["E2E_CHART_NEW"]}, "If-Match", c.etag(inst))
		c.succeeds(opID(m), 6*time.Minute, "upgrade")
		d, err := k1.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
		if err != nil || !strings.Contains(d.Spec.Template.Spec.Containers[0].Image, env["E2E_CHART_NEW"]) {
			t.Fatalf("podinfo after upgrade: %v err %v", d, err)
		}
	})
	ok = ok && t.Run("TestE2EUninstallAndInstall", func(t *testing.T) {
		use(t)
		inst := clusterPath(t1) + "/instances/podinfo"
		m, _ := c.must(202, "DELETE", inst, nil, "If-Match", c.etag(inst))
		c.succeeds(opID(m), 6*time.Minute, "uninstall")
		waitFor(t, 3*time.Minute, "podinfo gone from "+t1, podinfoGone(k1))
		m, _ = c.must(200, "PUT", inst, map[string]any{"addon": "podinfo", "version": env["E2E_CHART_NEW"]}, "If-Match", c.etag(inst))
		c.succeeds(opID(m), 6*time.Minute, "install again")
		if _, err := k1.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{}); err != nil {
			t.Fatalf("podinfo Deployment: %v", err)
		}
	})
	ok = ok && t.Run("TestE2ENamespacesSurvive", func(t *testing.T) {
		use(t)
		ns := clusterPath(t1) + "/namespaces/team-a"
		// team-b keeps the list non-empty, so the Application never has an
		// empty source ("auto-sync will wipe out all resources") and the
		// sync with prune below has a real list to apply.
		for _, team := range []string{"a", "b"} {
			c.must(201, "PUT", clusterPath(t1)+"/namespaces/team-"+team, map[string]any{"labels": map[string]string{"team": team}})
		}
		for _, team := range []string{"a", "b"} {
			waitFor(t, 3*time.Minute, "namespace team-"+team+" on "+t1, func() bool {
				n, err := k1.CoreV1().Namespaces().Get(bg, "team-"+team, metav1.GetOptions{})
				return err == nil && n.Labels["team"] == team && n.Annotations["argocd.argoproj.io/sync-options"] == "Prune=false,Delete=false"
			})
		}
		// A workload in the namespace must stay too.
		if _, err := k1.CoreV1().ConfigMaps("team-a").Create(bg, marker, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
		deleted := time.Now().Add(-time.Second)
		c.must(204, "DELETE", ns, nil, "If-Match", c.etag(ns))
		appName := t1 + "-namespaces"
		survives := func(when string) {
			t.Helper()
			n, err := k1.CoreV1().Namespaces().Get(bg, "team-a", metav1.GetOptions{})
			if err != nil || n.DeletionTimestamp != nil {
				t.Fatalf("namespace team-a %s: %v err %v", when, n, err)
			}
			if _, err := k1.CoreV1().ConfigMaps("team-a").Get(bg, marker.Name, metav1.GetOptions{}); err != nil {
				t.Fatalf("workload in team-a %s: %v", when, err)
			}
		}
		status := func() (st map[string]any, extraneous bool, lastSync time.Time, phase any) {
			st, _ = ad.app(appName)["status"].(map[string]any)
			res, _ := st["resources"].([]any)
			for _, r := range res {
				if rm, _ := r.(map[string]any); rm["kind"] == "Namespace" && rm["name"] == "team-a" && rm["requiresPruning"] == true {
					extraneous = true
				}
			}
			ops, _ := st["operationState"].(map[string]any)
			lastSync, _ = time.Parse(time.RFC3339, fmt.Sprint(ops["startedAt"]))
			return st, extraneous, lastSync, ops["phase"]
		}

		// Layer 1: the Application never prunes on its own. ArgoCD skips
		// the automated sync when only pruning is left ("need to prune extra
		// resources only but automated prune is disabled"). Wait until the
		// controller compared the new list (team-a extraneous, OutOfSync).
		waitFor(t, 3*time.Minute, "ArgoCD compared the namespaces Application without team-a", func() bool {
			st, extraneous, _, _ := status()
			sync, _ := st["sync"].(map[string]any)
			rec, _ := time.Parse(time.RFC3339, fmt.Sprint(st["reconciledAt"]))
			return extraneous && sync["status"] == "OutOfSync" && rec.After(deleted)
		})
		time.Sleep(15 * time.Second) // more controller passes, each one able to auto-sync
		if _, _, lastSync, _ := status(); lastSync.After(deleted) {
			t.Fatalf("an automated sync started at %s after the DELETE; with prune off ArgoCD should skip it", lastSync)
		}
		survives("after the DELETE")

		// Layer 2: a sync with prune, started with the ArgoCD admin session,
		// not runtime-manager's token. The chart's Prune=false annotation on
		// the Namespace must stop the prune.
		pruneAt := time.Now().Add(-time.Second)
		if code, raw := ad.send("POST", "/api/v1/applications/"+appName+"/sync", map[string]any{"prune": true}); code != 200 {
			t.Fatalf("ArgoCD sync with prune = %d: %s", code, raw)
		}
		waitFor(t, 3*time.Minute, "the sync with prune to finish", func() bool {
			_, _, started, phase := status()
			return started.After(pruneAt) && (phase == "Succeeded" || phase == "Failed" || phase == "Error")
		})
		st, _, _, phase := status()
		ops, _ := st["operationState"].(map[string]any)
		sr, _ := ops["syncResult"].(map[string]any)
		res, _ := sr["resources"].([]any)
		for _, r := range res {
			if rm, _ := r.(map[string]any); rm["kind"] == "Namespace" && rm["name"] == "team-a" {
				t.Logf("sync with prune: phase %v; team-a result: status %v, message %v", phase, rm["status"], rm["message"])
			}
		}
		survives("after a sync with prune")
	})
	ok = ok && t.Run("TestE2ERotateToken", func(t *testing.T) {
		use(t)
		tokens := func() []string {
			l, err := k1.CoreV1().Secrets("kube-system").List(bg, metav1.ListOptions{LabelSelector: "runtime-manager.io/token-for=argocd-manager"})
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, s := range l.Items {
				out = append(out, s.Name)
			}
			return out
		}
		before := tokens()
		if len(before) != 1 {
			t.Fatalf("token Secrets before = %v, want 1", before)
		}
		c.must(200, "POST", clusterPath(t1)+":rotate-token", nil, "If-Match", c.etag(clusterPath(t1)))
		after := tokens()
		if len(after) != 1 || after[0] == before[0] || !strings.HasPrefix(after[0], "argocd-manager-token-") {
			t.Fatalf("token Secrets after = %v, before %v: want 1 with a new name", after, before)
		}
		ad.wantServers(t1, ep1)
		// The old token is deleted, so this works only with the new one.
		c.setReplicas(t1, k1, 2)
	})
	ok = ok && t.Run("TestE2EEndpointMove", func(t *testing.T) {
		use(t)
		m, _ := c.must(200, "PATCH", clusterPath(t1)+"/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{"server": ipServer}}, "If-Match", c.etag(clusterPath(t1)))
		cl, _ := m["cluster"].(map[string]any)
		op, _ := m["operation"].(map[string]any)
		ep, _ := cl["argocd_endpoint"].(map[string]any)
		if ep["server"] != ipServer || op["state"] != "SUCCEEDED" || cl["last_error"] != "" {
			t.Fatalf("endpoint move = %v", m)
		}
		// The old record is deleted by server URL (an escaped path).
		ad.wantServers(t1, ipServer)
		if n := ad.recordsAt(ep1); n != 0 {
			t.Fatalf("%d records left at %s", n, ep1)
		}
		c.setReplicas(t1, k1, 1)
	})
	ok = ok && t.Run("TestE2EEndpointBadServerChangesNothing", func(t *testing.T) {
		use(t)
		code, m, _ := c.call("PATCH", clusterPath(t1)+"/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{"server": badServer}}, "If-Match", c.etag(clusterPath(t1)))
		id, _ := m["operation_id"].(string)
		if code != http.StatusBadGateway || id == "" {
			t.Fatalf("bad server = %d %v, want 502 with operation_id", code, m)
		}
		if op, _ := c.must(200, "GET", "/v1/operations/"+id, nil); op["state"] != "FAILED" {
			t.Fatalf("operation = %v", op)
		}
		cl, _ := c.must(200, "GET", clusterPath(t1), nil)
		if ep, _ := cl["argocd_endpoint"].(map[string]any); ep["server"] != ipServer {
			t.Fatalf("cluster endpoint moved: %v", cl)
		}
		// ArgoCD checks the server before it saves: nothing was saved there.
		ad.wantServers(t1, ipServer)
		if n := ad.recordsAt(badServer); n != 0 {
			t.Fatalf("ArgoCD saved %d records at the unreachable server", n)
		}
		c.setReplicas(t1, k1, 2)
	})
	ok = ok && t.Run("TestE2EEndpointServerTaken", func(t *testing.T) {
		use(t)
		code, m, _ := c.call("PATCH", clusterPath(t2)+"/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{"server": ipServer}}, "If-Match", c.etag(clusterPath(t2)))
		if code != http.StatusConflict {
			t.Fatalf("server taken = %d %v, want 409", code, m)
		}
		ad.wantServers(t1, ipServer)
		ad.wantServers(t2, ep2)
		cl, _ := c.must(200, "GET", clusterPath(t2), nil)
		if ep, _ := cl["argocd_endpoint"].(map[string]any); ep["server"] != ep2 {
			t.Fatalf("%s endpoint moved: %v", t2, cl)
		}
	})
	ok = ok && t.Run("TestE2ERenewCA", func(t *testing.T) {
		use(t)
		if c.hasAudit(t2, "refresh-login") {
			t.Fatal("refresh-login before the CA changed")
		}
		sec, err := kArgo.CoreV1().Secrets(secretNS).Get(bg, "target2-login", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sec.Data["ca.crt"] = append(append([]byte{}, sec.Data["ca.crt"]...), throwawayCA(t)...)
		if _, err := kArgo.CoreV1().Secrets(secretNS).Update(bg, sec, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 2*time.Minute, "refresh-login audit on "+t2, func() bool { return c.hasAudit(t2, "refresh-login") })
		if cl, _ := c.must(200, "GET", clusterPath(t2), nil); cl["last_error"] != "" {
			t.Fatalf("last_error = %v", cl["last_error"])
		}
		ad.wantServers(t2, ep2)
		// ArgoCD now holds 2 CAs; the real one still verifies the server.
		c.setReplicas(t2, k2, 2)
	})
	ok = ok && t.Run("TestE2EArgoCDAuth", func(t *testing.T) {
		use(t)
		sec, err := kArgo.CoreV1().Secrets(secretNS).Get(bg, "target2-login", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		cert, key := splitPEM(sec.Data["client.pem"])
		keyB64 := base64.StdEncoding.EncodeToString(key)
		material := map[string]any{"cert_data": base64.StdEncoding.EncodeToString(cert), "key_data": keyB64}
		// client_cert_ref and material are exclusive, so material is
		// refused while the endpoint has the ref. Move the endpoint off the
		// ref first, with the same cert as material.
		code, m, _ := c.call("PUT", clusterPath(t2)+"/argocd-auth", map[string]any{"material": material}, "If-Match", c.etag(clusterPath(t2)))
		if code != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(m["detail"]), `PATCH argocd-endpoint with "client_cert_ref": ""`) {
			t.Fatalf("material while client_cert_ref is set = %d %v, want 422 naming the PATCH fix", code, m)
		}
		c.must(200, "PATCH", clusterPath(t2)+"/argocd-endpoint", map[string]any{"argocd_endpoint": map[string]any{"client_cert_ref": ""}, "material": material}, "If-Match", c.etag(clusterPath(t2)))
		cl, _ := c.must(200, "PUT", clusterPath(t2)+"/argocd-auth", map[string]any{"material": material}, "If-Match", c.etag(clusterPath(t2)))
		if ep, _ := cl["argocd_endpoint"].(map[string]any); ep["client_cert_ref"] != nil || ep["server"] != ep2 || cl["last_error"] != "" {
			t.Fatalf("cluster after argocd-auth = %v", cl)
		}
		if !c.hasAudit(t2, "argocd-auth") {
			t.Fatal("no argocd-auth audit row")
		}
		ad.wantServers(t2, ep2)
		// The inline key is never stored or returned.
		for _, p := range []string{clusterPath(t2), "/v1/audit?object=cluster/" + t2, "/v1/operations?cluster=" + t2} {
			if _, raw, _ := c.raw("GET", p, nil); bytes.Contains(raw, []byte(keyB64)) || bytes.Contains(raw, []byte("PRIVATE KEY")) {
				t.Fatalf("GET %s returns the inline key", p)
			}
		}
	})
	ok = ok && t.Run("TestE2EDrainAndOffboard", func(t *testing.T) {
		use(t)
		m, _ := c.must(200, "PATCH", "/v1/argocd-instances/a1", map[string]any{"status": "draining"}, "If-Match", c.etag("/v1/argocd-instances/a1"))
		if m["status"] != "draining" {
			t.Fatalf("a1 = %v", m)
		}
		code, body, _ := c.call("POST", "/v1/clusters", t2Spec("rm-target-new"))
		if code != http.StatusConflict {
			t.Fatalf("onboard on a draining instance = %d %v, want 409", code, body)
		}
		c.must(404, "GET", clusterPath("rm-target-new"), nil)
		ad.wantServers("rm-target-new")
		code, body, _ = c.call("DELETE", "/v1/argocd-instances/a1", nil, "If-Match", c.etag("/v1/argocd-instances/a1"))
		if code != http.StatusConflict {
			t.Fatalf("delete a1 while it has clusters = %d %v, want 409", code, body)
		}
		c.must(200, "GET", "/v1/argocd-instances/a1", nil)
	})
	ok = ok && t.Run("TestE2EOffboardUninstall", func(t *testing.T) {
		use(t)
		m, _ := c.must(202, "DELETE", clusterPath(t1)+"?mode=uninstall", nil, "If-Match", c.etag(clusterPath(t1)))
		op := c.succeeds(opID(m), 10*time.Minute, "offboard uninstall")
		if msg := fmt.Sprint(op["message"]); strings.Contains(msg, "kept") {
			t.Fatalf("offboard kept the ServiceAccount: %s", msg)
		}
		if cl, _ := c.must(200, "GET", clusterPath(t1), nil); cl["state"] != "OFFBOARDED" {
			t.Fatalf("cluster = %v", cl)
		}
		waitFor(t, 3*time.Minute, "podinfo gone from "+t1, podinfoGone(k1))
		n, err := k1.CoreV1().Namespaces().Get(bg, "team-a", metav1.GetOptions{})
		if err != nil || n.DeletionTimestamp != nil {
			t.Fatalf("namespace team-a after offboard: %v err %v", n, err)
		}
		if _, err := k1.CoreV1().ServiceAccounts("kube-system").Get(bg, "argocd-manager", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("ServiceAccount argocd-manager: err %v, want not found", err)
		}
		if _, err := k1.RbacV1().ClusterRoleBindings().Get(bg, "argocd-manager", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("ClusterRoleBinding argocd-manager: err %v, want not found", err)
		}
		ad.wantServers(t1)
		for _, app := range []string{t1 + "-podinfo", t1 + "-namespaces"} {
			if ad.app(app) != nil {
				t.Fatalf("Application %s is still in ArgoCD", app)
			}
		}
		// Ruling 13 relies on this: real ArgoCD answers 403, not 404, to a
		// delete of a record that is gone. The id is escaped as the client
		// sends it (':' too; a raw ':' never reaches the handler).
		rm := &argo{t: t, url: env["E2E_ARGOCD_URL"], token: env["E2E_ARGOCD_TOKEN"]}
		id := strings.ReplaceAll(url.PathEscape(ipServer), ":", "%3A")
		if code, raw := rm.do("DELETE", "/api/v1/clusters/"+id); code != http.StatusForbidden {
			t.Fatalf("delete of a missing record = %d %s, want 403", code, raw)
		}
	})
	ok = ok && t.Run("TestE2EReonboardProvidedToken", func(t *testing.T) {
		use(t)
		c.must(200, "PATCH", "/v1/argocd-instances/a1", map[string]any{"status": "active"}, "If-Match", c.etag("/v1/argocd-instances/a1"))
		m, _ := c.must(201, "POST", "/v1/clusters", map[string]any{
			"name": t1, "env": "test", "argocd_instance": "a1",
			"argocd_endpoint": map[string]any{"server": ep1, "ca_ref": ref("target1-token", "ca.crt")},
			"auth":            map[string]any{"strategy": "provided-token", "config": map[string]any{"token_ref": ref("target1-token", "token")}},
		})
		if m["state"] != "READY" || m["auth_strategy"] != "provided-token" {
			t.Fatalf("re-onboard = %v", m)
		}
		ad.wantServers(t1, ep1)
		m, _ = c.must(202, "DELETE", clusterPath(t1)+"?mode=orphan", nil, "If-Match", c.etag(clusterPath(t1)))
		c.succeeds(opID(m), 10*time.Minute, "offboard orphan of the re-onboarded cluster")
		if cl, _ := c.must(200, "GET", clusterPath(t1), nil); cl["state"] != "OFFBOARDED" {
			t.Fatalf("cluster = %v", cl)
		}
		ad.wantServers(t1)
	})
	ok = ok && t.Run("TestE2EOffboardOrphan", func(t *testing.T) {
		use(t)
		if ad.app(t2+"-podinfo") == nil {
			t.Fatalf("Application %s-podinfo is missing before the offboard", t2)
		}
		m, _ := c.must(202, "DELETE", clusterPath(t2)+"?mode=orphan", nil, "If-Match", c.etag(clusterPath(t2)))
		c.succeeds(opID(m), 10*time.Minute, "offboard orphan")
		if ad.app(t2+"-podinfo") != nil {
			t.Fatalf("Application %s-podinfo is still in ArgoCD", t2)
		}
		ad.wantServers(t2)
		d, err := k2.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
		if err != nil || d.DeletionTimestamp != nil {
			t.Fatalf("podinfo Deployment on %s after the orphan offboard: %v err %v", t2, d, err)
		}
	})
	_ = ok && t.Run("TestE2EDeleteArgoCD", func(t *testing.T) {
		use(t)
		m, _ := c.must(200, "GET", "/v1/clusters", nil)
		items, _ := m["items"].([]any)
		for _, it := range items {
			if cl, _ := it.(map[string]any); cl["state"] != "OFFBOARDED" {
				t.Fatalf("cluster %v is %v", cl["name"], cl["state"])
			}
		}
		c.must(204, "DELETE", "/v1/argocd-instances/a1", nil, "If-Match", c.etag("/v1/argocd-instances/a1"))
		c.must(404, "GET", "/v1/argocd-instances/a1", nil)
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
