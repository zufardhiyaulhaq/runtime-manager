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
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/db"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

const (
	// The names of every ArgoCD cluster record the tests make. setup.sh
	// (TEST_RECORDS) deletes the records with these names, so a run on kept
	// kind clusters starts without the ones an earlier run left.
	t1         = "rm-target-1"
	t2         = "rm-target-2"
	tNew       = "rm-target-new"
	brownfield = "rm-e2e-brownfield"
	brownUI    = "rm-e2e-brownfield-ui"
	// secretNS holds the Secrets the k8s-secret store may read (setup.sh).
	secretNS = "rm-e2e"
	// badServer is an address nothing answers on.
	badServer = "https://10.255.255.1:6443"
	// gateName is the approval gate of the podinfo-gated addon.
	gateName = "e2e-gate"
	// pollInterval is approval.poll_interval in the server config.
	pollInterval = 5 * time.Second
)

// gateSecret signs the approval callbacks of gateName.
var gateSecret = []byte("e2e-gate-secret")

// dbKey is RUNTIME_MANAGER_DB_KEY, so the test can read the credentials table.
var dbKey = bytes.Repeat([]byte{7}, 32)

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
	for _, k := range []string{"E2E_ARGOCD_KUBECONFIG", "E2E_TARGET1_KUBECONFIG", "E2E_TARGET2_KUBECONFIG", "E2E_TARGET1_ENDPOINT", "E2E_TARGET2_ENDPOINT", "E2E_TARGET1_IP", "E2E_CHARTS_URL",
		"E2E_API_PORT", "E2E_DEX_ISSUER", "E2E_DEX_CLIENT_ID", "E2E_DEX_CLIENT_SECRET", "E2E_DEX_EMAIL"} {
		if env[k] == "" {
			t.Fatalf("%s is missing from %s: run test/e2e/setup.sh again", k, path)
		}
	}
	return env
}

type client struct {
	t     *testing.T
	url   string
	token string // a static token of the server, sent as a bearer token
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
	req.Header.Set("Authorization", "Bearer "+c.token)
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
	// A refresh answers only when the controller is done: do not wait forever.
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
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

// gateRequest is one request the fake approval service got.
type gateRequest struct {
	Ref  string
	Body map[string]any
}

// gate is a fake approval service for the http gate. It gives each request
// a new ref and answers "pending" for it until the test sets a decision.
type gate struct {
	mu       sync.Mutex
	requests []gateRequest
	states   map[string][2]string // ref -> state, message
}

func newGate() *gate { return &gate{states: map[string][2]string{}} }

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/gate":
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		ref := "e2e-" + strconv.Itoa(len(g.requests)+1)
		g.requests = append(g.requests, gateRequest{Ref: ref, Body: body})
		g.states[ref] = [2]string{"pending", ""}
		_ = json.NewEncoder(w).Encode(map[string]string{"ref": ref})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/gate/"):
		st, ok := g.states[strings.TrimPrefix(r.URL.Path, "/gate/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"state": st[0], "message": st[1]})
	default:
		http.NotFound(w, r)
	}
}

// requestsFor lists the requests the gate got for an Operation.
func (g *gate) requestsFor(opID string) []gateRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []gateRequest
	for _, r := range g.requests {
		if r.Body["operation_id"] == opID {
			out = append(out, r)
		}
	}
	return out
}

// decide sets the answer the gate gives for ref on the next poll.
func (g *gate) decide(ref, state, message string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.states[ref] = [2]string{state, message}
}

// callback sends a signed approval callback, with no bearer token, as an
// approval service does. The signature is computed here from the README
// rule, not with the server's own helper.
func (c *client) callback(id string, secret []byte, body map[string]any) (int, string) {
	c.t.Helper()
	b, _ := json.Marshal(body)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts + "."))
	m.Write(b)
	req, _ := http.NewRequest("POST", c.url+"/v1/operations/"+id+":approval-callback", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Approval-Timestamp", ts)
	req.Header.Set("X-Approval-Signature", "sha256="+hex.EncodeToString(m.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// waitGateRef waits until a waiting Operation has the ref its gate gave.
func (c *client) waitGateRef(id string) string {
	c.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var op map[string]any
	for time.Now().Before(deadline) {
		_, op, _ = c.call("GET", "/v1/operations/"+id, nil)
		if op["state"] != "WAITING_APPROVAL" {
			c.t.Fatalf("operation %s left WAITING_APPROVAL before a decision: %v", id, op)
		}
		if ref, _ := op["gate_ref"].(string); ref != "" {
			return ref
		}
		time.Sleep(time.Second)
	}
	c.t.Fatalf("operation %s has no gate_ref after 30s: %v", id, op)
	return ""
}

// logApp prints what ArgoCD says about an Application and the objects it
// manages, to show why an adopt did what it did.
func (a *argo) logApp(name, project string) {
	a.t.Helper()
	app := a.app(name)
	if app == nil {
		a.t.Logf("Application %s: not found", name)
		return
	}
	st, _ := app["status"].(map[string]any)
	spec, _ := app["spec"].(map[string]any)
	md, _ := app["metadata"].(map[string]any)
	a.t.Logf("Application %s: finalizers %v; syncPolicy %v; sync %v; health %v; conditions %v", name, md["finalizers"], spec["syncPolicy"], st["sync"], st["health"], st["conditions"])
	code, raw := a.do("GET", "/api/v1/applications/"+name+"/managed-resources?"+url.Values{"appNamespace": {"argocd"}, "project": {project}}.Encode())
	if code != 200 {
		a.t.Logf("managed-resources of %s = %d: %s", name, code, raw)
		return
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal(raw, &out)
	for _, it := range out.Items {
		a.t.Logf("managed-resources %s/%s/%s modified=%v\n  normalizedLiveState: %v\n  predictedLiveState: %v", it["kind"], it["namespace"], it["name"], it["modified"], it["normalizedLiveState"], it["predictedLiveState"])
	}
}

// M4a names: the http inventory, the webhook sink and the git catalog source of
// the e2e config.
const (
	invName   = "e2e-inv"
	sinkName  = "e2e-hook"
	gitSource = "e2e-git"
	// gitAddon is the addon the git catalog holds. No other subtest uses it.
	gitAddon = "podinfo-git"
)

// Secrets of the M4a test servers. The server reads them from env vars.
var (
	invToken   = "e2e-inventory-token"
	hookSecret = []byte("e2e-hook-secret")
)

// hookEvent is one event the webhook receiver took.
type hookEvent struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Subject struct {
		Kind string `json:"kind"`
		Key  string `json:"key"`
	} `json:"subject"`
	Data map[string]any `json:"data"`
}

// hook is a webhook receiver. It checks every call as the README tells a
// receiver to: the signature over "<timestamp>.<body>" with the sink secret,
// a timestamp near the clock, and headers that match the body. A call that
// fails a check is refused and recorded in bad.
type hook struct {
	mu     sync.Mutex
	events []hookEvent
	bodies [][]byte
	calls  int
	bad    []string
}

func (h *hook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	refuse := func(why string) {
		h.bad = append(h.bad, why)
		http.Error(w, why, http.StatusUnauthorized)
	}
	ts := r.Header.Get("X-Event-Timestamp")
	mac := hmac.New(sha256.New, hookSecret)
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(r.Header.Get("X-Event-Signature"))) {
		refuse("bad signature on event " + r.Header.Get("X-Event-Id"))
		return
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || time.Since(time.Unix(sec, 0)).Abs() > 5*time.Minute {
		refuse("bad timestamp " + ts)
		return
	}
	var ev hookEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		refuse("body is not JSON: " + err.Error())
		return
	}
	if ev.ID == "" || ev.ID != r.Header.Get("X-Event-Id") || ev.Type != r.Header.Get("X-Event-Type") {
		refuse(fmt.Sprintf("headers %s/%s do not match the body %s/%s", r.Header.Get("X-Event-Id"), r.Header.Get("X-Event-Type"), ev.ID, ev.Type))
		return
	}
	h.events = append(h.events, ev)
	h.bodies = append(h.bodies, body)
	w.WriteHeader(http.StatusNoContent)
}

// has reports whether the receiver took an event of type typ about key.
func (h *hook) has(typ, key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range h.events {
		if e.Type == typ && e.Subject.Key == key {
			return true
		}
	}
	return false
}

// inventory is a fake http inventory: GET /clusters, GET /clusters/<name> and
// GET /clusters/<name>/kubeconfig.
type inventory struct {
	mu          sync.Mutex
	clusters    map[string]map[string]any
	kubeconfigs map[string][]byte
	asked       []string // the clusters whose kubeconfig was asked for
	bad         []string
}

func (v *inventory) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+invToken {
		v.bad = append(v.bad, "no or wrong bearer token on "+r.Method+" "+r.URL.Path)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/clusters":
		list := []map[string]any{}
		for _, c := range v.clusters {
			list = append(list, c)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"clusters": list})
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/kubeconfig"):
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/clusters/"), "/kubeconfig")
		v.asked = append(v.asked, name)
		kc, ok := v.kubeconfigs[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"kubeconfig": base64.StdEncoding.EncodeToString(kc)})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/clusters/"):
		c, ok := v.clusters[strings.TrimPrefix(r.URL.Path, "/clusters/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(c)
	default:
		http.NotFound(w, r)
	}
}

// set serves cluster c with these labels from now on.
func (v *inventory) set(name string, labels map[string]string, endpoint map[string]any) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.clusters[name] = map[string]any{"name": name, "labels": labels, "endpoint": endpoint}
}

// setKubeconfig gives cluster name this kubeconfig; nil takes it away.
func (v *inventory) setKubeconfig(name string, kc []byte) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if kc == nil {
		delete(v.kubeconfigs, name)
	} else {
		v.kubeconfigs[name] = kc
	}
	v.clusters[name]["has_kubeconfig"] = kc != nil
}

func (v *inventory) kubeconfigCalls() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.asked)
}

// clusterCA is the CA of the only cluster of a kubeconfig.
func clusterCA(t *testing.T, kubeconfig []byte) []byte {
	t.Helper()
	kc, err := clientcmd.Load(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	for _, cl := range kc.Clusters {
		if len(kc.Clusters) == 1 && len(cl.CertificateAuthorityData) > 0 {
			return cl.CertificateAuthorityData
		}
	}
	t.Fatal("the kubeconfig has no single cluster with a CA")
	return nil
}

// gitRepo is the file:// repository of the git catalog source.
type gitRepo struct {
	t   *testing.T
	dir string
}

func (g *gitRepo) run(args ...string) string {
	g.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=rm-e2e", "-c", "user.email=rm-e2e@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = g.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes files (path -> content; "" deletes the file), commits them
// and returns the new revision.
func (g *gitRepo) commit(msg string, files map[string]string) string {
	g.t.Helper()
	for p, content := range files {
		full := filepath.Join(g.dir, filepath.FromSlash(p))
		if content == "" {
			if err := os.Remove(full); err != nil {
				g.t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			g.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			g.t.Fatal(err)
		}
	}
	g.run("add", "-A")
	g.run("commit", "-q", "-m", msg)
	return g.run("rev-parse", "HEAD")
}

// kubeconfigSecrets lists the forms a kubeconfig's secrets could take in a
// stored value or a JSON row: the whole file, its base64, and the client key
// as base64 and as PEM lines (JSON escapes the line breaks of a PEM).
func kubeconfigSecrets(t *testing.T, kubeconfig []byte) [][]byte {
	t.Helper()
	cfg, err := clientcmd.Load(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	out := [][]byte{kubeconfig, []byte(base64.StdEncoding.EncodeToString(kubeconfig))}
	for _, u := range cfg.AuthInfos {
		if len(u.ClientKeyData) == 0 && u.Token == "" {
			t.Fatal("the kubeconfig has no client key or token to look for")
		}
		if u.Token != "" {
			out = append(out, []byte(u.Token))
		}
		if len(u.ClientKeyData) > 0 {
			out = append(out, []byte(base64.StdEncoding.EncodeToString(u.ClientKeyData)))
			for _, line := range strings.Split(string(u.ClientKeyData), "\n") {
				if len(line) >= 40 && !strings.HasPrefix(line, "-----") {
					out = append(out, []byte(line))
				}
			}
		}
	}
	return out
}

// kubeconfigLeaks lists the credentials rows (decrypted) and audit rows that
// hold any of secrets.
func kubeconfigLeaks(t *testing.T, dbURL string, secrets [][]byte) []string {
	t.Helper()
	pool, err := pgxpool.New(bg, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	creds, err := db.New(pool, dbKey)
	if err != nil {
		t.Fatal(err)
	}
	holds := func(v []byte) bool {
		for _, s := range secrets {
			if bytes.Contains(v, s) {
				return true
			}
		}
		return false
	}
	rows, err := pool.Query(bg, `SELECT ref FROM credentials ORDER BY ref`)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ref := range refs {
		v, err := creds.Get(bg, ref)
		if err != nil {
			t.Fatal(err)
		}
		if holds(v) {
			out = append(out, "credentials "+ref)
		}
	}
	rows, err = pool.Query(bg, `SELECT id, concat_ws(' ', actor, action, object_kind, object_key, before::text, after::text) FROM audit_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	type audit struct {
		ID   int64
		Text string
	}
	audits, err := pgx.CollectRows(rows, pgx.RowToStructByPos[audit])
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range audits {
		if holds([]byte(a.Text)) {
			out = append(out, fmt.Sprintf("audit_log row %d", a.ID))
		}
	}
	t.Logf("checked %d credentials rows %v and %d audit rows", len(refs), refs, len(audits))
	return out
}

// integrations are the URLs of the test servers the config points at.
type integrations struct {
	gate, inventory, hook, catalog string
}

func startServer(t *testing.T, env map[string]string, urls integrations) *client {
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
	t.Setenv("RUNTIME_MANAGER_DB_KEY", base64.StdEncoding.EncodeToString(dbKey))
	t.Setenv("E2E_ADMIN_TOKEN", "e2e-admin")
	t.Setenv("E2E_GATE_SECRET", string(gateSecret))
	t.Setenv("E2E_INVENTORY_TOKEN", invToken)
	t.Setenv("E2E_HOOK_SECRET", string(hookSecret))
	t.Setenv("E2E_DEX_CLIENT_SECRET", env["E2E_DEX_CLIENT_SECRET"])
	// The API listens on a fixed port: the redirect URI that Dex allows
	// names it.
	apiAddr := "127.0.0.1:" + env["E2E_API_PORT"]
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	// credential_refresh is short so TestE2ERenewCA sees the refresh quickly.
	// The test calls the approval callback itself, so callback_base_url is
	// empty. The inventory is read every 3s and events are sent every 1s, so
	// the M4a subtests wait seconds, not minutes. The catalog source syncs
	// only at start and on :sync (interval 1h), so the test shows :sync works.
	// Login goes through Dex (setup.sh); its user is in the group authors.
	yaml := fmt.Sprintf(`external_url: http://%s
reconcile:
  interval: 2s
  operation_timeout: 5m
  credential_refresh: 3s
  orphan_scan_interval: 10s
approval:
  poll_interval: %s
  gates:
  - {name: %s, type: http, url: %q, secret_env: E2E_GATE_SECRET}
  rules:
  - {kinds: [install, update], addons: [podinfo-gated], gate: %s}
credential_stores:
  k8s_secret:
    kubeconfig_path: %q
    namespaces: [%s]
auth:
  static_tokens:
  - {name: e2e, token_env: E2E_ADMIN_TOKEN, groups: [admins]}
  roles:
    admin: [admins, authors]
  oidc:
    issuer: %q
    client_id: %s
    client_secret_env: E2E_DEX_CLIENT_SECRET
events:
  interval: 1s
  sinks:
  - {name: %s, type: webhook, url: %q, secret_env: E2E_HOOK_SECRET}
inventories:
- {name: %s, type: http, url: %q, token_env: E2E_INVENTORY_TOKEN, interval: 3s}
catalog_sources:
- {name: %s, type: git, url: %q, branch: main, interval: 1h}
namespaces:
  chart: {repo_url: %q}
`, apiAddr, pollInterval, gateName, urls.gate, gateName, env["E2E_ARGOCD_KUBECONFIG"], secretNS,
		env["E2E_DEX_ISSUER"], env["E2E_DEX_CLIENT_ID"], sinkName, urls.hook, invName, urls.inventory, gitSource, urls.catalog,
		env["E2E_CHARTS_URL"])
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	apiL, err := net.Listen("tcp", apiAddr)
	if err != nil {
		t.Fatalf("listen on %s (E2E_API_PORT): %v", apiAddr, err)
	}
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
			return &client{t: t, url: "http://" + apiL.Addr().String(), token: "e2e-admin"}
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

// lineLog writes the output of a command to the test log, one line at a
// time, as it comes.
type lineLog struct {
	t   *testing.T
	mu  sync.Mutex
	buf []byte
}

func (l *lineLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		l.t.Log(string(l.buf[:i]))
		l.buf = l.buf[i+1:]
	}
}

func (l *lineLog) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 {
		l.t.Log(string(l.buf))
		l.buf = nil
	}
}

func clusterPath(name string) string { return "/v1/clusters/" + name }

// deleteRecord deletes the cluster record at server. The id is escaped as
// runtime-manager sends it (':' too; a raw ':' never reaches the handler).
func (a *argo) deleteRecord(server string) (int, []byte) {
	a.t.Helper()
	return a.do("DELETE", "/api/v1/clusters/"+strings.ReplaceAll(url.PathEscape(server), ":", "%3A"))
}

// hasProject reports whether ArgoCD has an AppProject.
func (a *argo) hasProject(name string) bool {
	a.t.Helper()
	code, raw := a.do("GET", "/api/v1/projects/"+name)
	if code != 200 && code != 404 {
		a.t.Fatalf("ArgoCD GET project %s = %d: %s", name, code, raw)
	}
	return code == 200
}

// owner is someone else who registered target 2 in ArgoCD before
// runtime-manager: a ServiceAccount with its own token on the target, and a
// record made with the ArgoCD admin session.
type owner struct {
	ad          *argo
	kube, kArgo kubernetes.Interface
	name        string // of the record, the ServiceAccount and its binding
	server      string
	token       []byte
}

// newOwner makes the ServiceAccount, its token and the record. The test's
// cleanup removes them, also when the test failed.
func newOwner(t *testing.T, ad *argo, kube, kArgo kubernetes.Interface, name, server string, labels map[string]string) *owner {
	t.Helper()
	o := &owner{ad: ad, kube: kube, kArgo: kArgo, name: name, server: server}
	t.Cleanup(func() { o.remove(t) })
	made := func(what string, err error) {
		t.Helper()
		if err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatalf("%s %s: %v", what, name, err)
		}
	}
	sas, secrets := kube.CoreV1().ServiceAccounts("kube-system"), kube.CoreV1().Secrets("kube-system")
	_, err := sas.Create(bg, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{})
	made("ServiceAccount", err)
	_, err = kube.RbacV1().ClusterRoleBindings().Create(bg, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: name, Namespace: "kube-system"}}}, metav1.CreateOptions{})
	made("ClusterRoleBinding", err)
	_, err = secrets.Create(bg, &corev1.Secret{Type: corev1.SecretTypeServiceAccountToken, ObjectMeta: metav1.ObjectMeta{Name: name,
		Annotations: map[string]string{corev1.ServiceAccountNameKey: name}}}, metav1.CreateOptions{})
	made("token Secret", err)
	var ca []byte
	waitFor(t, time.Minute, "the token of ServiceAccount "+name, func() bool {
		s, err := secrets.Get(bg, name, metav1.GetOptions{})
		if err != nil {
			return false
		}
		o.token, ca = s.Data[corev1.ServiceAccountTokenKey], s.Data[corev1.ServiceAccountRootCAKey]
		return len(o.token) > 0 && len(ca) > 0
	})
	code, _ := ad.send("POST", "/api/v1/clusters", map[string]any{"name": name, "server": server, "labels": labels,
		"config": map[string]any{"bearerToken": string(o.token), "tlsClientConfig": map[string]any{"caData": ca}}})
	if code != 200 {
		t.Fatalf("register %s in ArgoCD = %d", name, code)
	}
	return o
}

// remove deletes what newOwner made, by the owner's name only.
func (o *owner) remove(t *testing.T) {
	t.Helper()
	o.ad.t = t
	for _, s := range o.ad.servers(o.name) {
		if code, _ := o.ad.deleteRecord(s); code != 200 {
			t.Errorf("delete the record %s = %d", o.name, code)
		}
	}
	for what, err := range map[string]error{
		"token Secret":       o.kube.CoreV1().Secrets("kube-system").Delete(bg, o.name, metav1.DeleteOptions{}),
		"ClusterRoleBinding": o.kube.RbacV1().ClusterRoleBindings().Delete(bg, o.name, metav1.DeleteOptions{}),
		"ServiceAccount":     o.kube.CoreV1().ServiceAccounts("kube-system").Delete(bg, o.name, metav1.DeleteOptions{}),
	} {
		if err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete the %s %s: %v", what, o.name, err)
		}
	}
}

// login is what belongs to the owner, as one hash per part: the Secret of the
// record in ArgoCD (its identity, labels and every data key, so also the
// config that ArgoCD's API redacts) and the token Secret on the target. Never
// the values: a failure prints only the names of the parts. Annotations and
// the resourceVersion are left out, because ArgoCD may change them itself.
func (o *owner) login(t *testing.T) map[string]string {
	t.Helper()
	recs, err := o.kArgo.CoreV1().Secrets("argocd").List(bg, metav1.ListOptions{LabelSelector: "argocd.argoproj.io/secret-type=cluster"})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	add := func(prefix string, s corev1.Secret) {
		labels, _ := json.Marshal(s.Labels) // json sorts the keys
		out[prefix+" identity"] = hash([]byte(s.Name + "/" + string(s.UID)))
		out[prefix+" labels"] = hash(labels)
		for k, v := range s.Data {
			out[prefix+" data."+k] = hash(v)
		}
	}
	n := 0
	for _, s := range recs.Items {
		if string(s.Data["name"]) == o.name {
			n++
			add("record", s)
		}
	}
	if n != 1 {
		t.Fatalf("ArgoCD has %d cluster Secrets for %s, want 1", n, o.name)
	}
	for _, k := range []string{"name", "server", "config"} {
		if out["record data."+k] == "" {
			t.Fatalf("the cluster Secret of %s has no data key %s", o.name, k)
		}
	}
	s, err := o.kube.CoreV1().Secrets("kube-system").Get(bg, o.name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the owner's token Secret: %v", err)
	}
	add("token", *s)
	return out
}

func hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// unchanged fails when a part of the owner's login is not as it was in before.
func (o *owner) unchanged(t *testing.T, before map[string]string, when string) {
	t.Helper()
	now := o.login(t)
	var diff []string
	for k, v := range before {
		if now[k] != v {
			diff = append(diff, k)
		}
	}
	for k := range now {
		if _, ok := before[k]; !ok {
			diff = append(diff, k+" (new)")
		}
	}
	if len(diff) > 0 {
		slices.Sort(diff)
		t.Fatalf("%s: the owner's login changed: %v", when, diff)
	}
	t.Logf("%s: the owner's login is unchanged (record config %s, %d parts)", when, now["record data.config"], len(now))
}

// unmanaged returns the entry named name of the records that runtime-manager
// does not manage in a1, or nil.
func (c *client) unmanaged(name string) map[string]any {
	c.t.Helper()
	m, _ := c.must(200, "GET", "/v1/argocd-instances/a1/unmanaged-clusters", nil)
	items, _ := m["items"].([]any)
	for _, it := range items {
		if r, _ := it.(map[string]any); r["name"] == name {
			return r
		}
	}
	return nil
}

// waitForArgoCD waits until ArgoCD's controller has finished its work on the
// Applications of a cluster. Call it before the cluster's record is deleted.
//
// Why: a comparison of an Application that still runs when the record goes puts
// the cluster back in the controller's cache, with the old login. ArgoCD (seen
// with v3.6.6) does not replace that entry when a record with a new login comes
// for the same server, so the next cluster there gets 401 and never syncs.
//
// The signal is a refresh of each Application. The controller works on one
// comparison of an Application at a time, and the refresh answers when its own
// has ended, so every earlier one has ended too. An operation that still runs
// starts another comparison when it ends, so it must be finished first.
func (c *client) waitForArgoCD(ad *argo, cluster string) {
	c.t.Helper()
	project := "addons-" + cluster
	// With namespace rows, the reconciler makes this Application soon after the
	// onboard: wait for it, or it may come in the middle of the offboard.
	m, _ := c.must(200, "GET", clusterPath(cluster)+"/namespaces", nil)
	rows, _ := m["items"].([]any)
	var last string
	defer func() {
		if c.t.Failed() {
			c.t.Logf("ArgoCD's work on %s: %s", cluster, last)
		}
	}()
	waitFor(c.t, 3*time.Minute, "ArgoCD to finish its work on "+cluster, func() bool {
		names := []string{}
		for _, a := range ad.items("/api/v1/applications", url.Values{"projects": {project}}) {
			md, _ := a["metadata"].(map[string]any)
			names = append(names, fmt.Sprint(md["name"]))
		}
		if last = "no namespaces Application yet"; len(rows) > 0 && !slices.Contains(names, cluster+"-namespaces") {
			return false
		}
		last = fmt.Sprintf("%d Applications", len(names))
		for _, n := range names {
			code, raw := ad.do("GET", "/api/v1/applications/"+n+"?"+url.Values{"refresh": {"normal"}, "project": {project}}.Encode())
			var a struct {
				Operation map[string]any `json:"operation"`
				Status    struct {
					ReconciledAt   string `json:"reconciledAt"`
					OperationState struct {
						Phase string `json:"phase"`
					} `json:"operationState"`
					Conditions []struct {
						Type    string `json:"type"`
						Message string `json:"message"`
					} `json:"conditions"`
				} `json:"status"`
			}
			if err := json.Unmarshal(raw, &a); err != nil || code != 200 {
				last = fmt.Sprintf("refresh of %s = %d", n, code)
				return false
			}
			phase := a.Status.OperationState.Phase
			last += fmt.Sprintf("; %s reconciled at %s, operation %q, conditions %v", n, a.Status.ReconciledAt, phase, a.Status.Conditions)
			if a.Operation != nil || phase == "Running" || phase == "Terminating" {
				return false
			}
			for _, cond := range a.Status.Conditions {
				if cond.Type == "ComparisonError" {
					return false
				}
			}
		}
		return true
	})
	c.t.Logf("ArgoCD finished its work on %s: %s", cluster, last)
}

// offboard offboards a cluster after ArgoCD finished its work on it, and waits
// for the Operation. what names it in a failure.
func (c *client) offboard(ad *argo, cluster, mode, what string) map[string]any {
	c.t.Helper()
	c.waitForArgoCD(ad, cluster)
	m, _ := c.must(202, "DELETE", clusterPath(cluster)+"?mode="+mode, nil, "If-Match", c.etag(clusterPath(cluster)))
	return c.succeeds(opID(m), 10*time.Minute, what)
}

// release deletes an adopted cluster and checks that the Operation succeeded
// as a release.
func (c *client) release(name, mode string) {
	c.t.Helper()
	m, _ := c.must(202, "DELETE", clusterPath(name)+"?mode="+mode, nil, "If-Match", c.etag(clusterPath(name)))
	op := c.succeeds(opID(m), 10*time.Minute, "release "+mode)
	if msg := fmt.Sprint(op["message"]); msg != "released; the ArgoCD cluster record and its login were left as they were" {
		c.t.Fatalf("release message = %q", msg)
	}
	if cl, _ := c.must(200, "GET", clusterPath(name), nil); cl["state"] != "OFFBOARDED" || cl["origin"] != "adopted" {
		c.t.Fatalf("released cluster = %v", cl)
	}
}

// releaseIfLive releases an adopted cluster that a failed test left behind,
// best effort, so the next run finds no project and no Application of it.
func (c *client) releaseIfLive(t *testing.T, name string) {
	c.t = t
	if code, cl, _ := c.call("GET", clusterPath(name), nil); code != 200 || cl["state"] == "OFFBOARDED" {
		return
	}
	if code, m, _ := c.call("DELETE", clusterPath(name)+"?mode=uninstall", nil, "If-Match", c.etag(clusterPath(name))); code == http.StatusAccepted {
		c.waitOp(opID(m), 5*time.Minute)
	}
}

// podinfoGone reports whether the podinfo Deployment is gone from a cluster.
func podinfoGone(kube kubernetes.Interface) func() bool {
	return func() bool {
		_, err := kube.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
		return apierrors.IsNotFound(err)
	}
}

// podinfoArtifact is the podinfo chart at version v.
func podinfoArtifact(env map[string]string, v string) map[string]any {
	return map[string]any{"repo_url": env["E2E_CHART_REPO"], "chart": env["E2E_CHART_NAME"], "target_revision": v}
}

// podinfoSchema is the values schema of the podinfo addon versions.
var podinfoSchema = map[string]any{"type": "object", "properties": map[string]any{"replicaCount": map[string]any{"type": "integer"}}}

// target1Spec onboards target 1 with serviceaccount-token: runtime-manager
// reads the admin kubeconfig at kubeconfigRef and makes the ServiceAccount.
func target1Spec(server, kubeconfigRef string) map[string]any {
	return map[string]any{
		"name": t1, "labels": map[string]string{"env": "test"}, "argocd_instance": "a1",
		"argocd_endpoint": map[string]any{"server": server},
		"auth":            map[string]any{"strategy": "serviceaccount-token"},
		"access":          map[string]any{"kubeconfig_ref": kubeconfigRef},
	}
}

// m1Target is a cluster the M1 flows onboard.
type m1Target struct {
	name   string
	server string // the server URL of its ArgoCD cluster record
	spec   map[string]any
	kube   kubernetes.Interface
}

// m1Flows is what the M1 flows share. TestE2E runs them against the server
// in the test process, TestE2EChart against the service the chart installed
// in kind. targets[0] is target 1 (serviceaccount-token); the upgrade and
// the uninstall run on it.
type m1Flows struct {
	c       *client
	ad      *argo
	env     map[string]string
	argoURL string // the ArgoCD URL runtime-manager uses
	targets []m1Target
}

func (f *m1Flows) use(t *testing.T) { f.c.t, f.ad.t = t, t }

// flowOnboard adds ArgoCD a1 and the podinfo addon, and onboards every
// target; each auto-installs podinfo. The namespaces need no addon: the
// server reads the built-in chart from E2E_CHARTS_URL (namespaces.chart).
func flowOnboard(t *testing.T, f *m1Flows) {
	f.use(t)
	c, env := f.c, f.env
	c.must(201, "POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": f.argoURL})
	c.must(204, "PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": env["E2E_ARGOCD_TOKEN"]})
	c.must(201, "POST", "/v1/addons", map[string]any{"name": "podinfo", "category": "demo", "target_namespace": "podinfo", "install_selector": "env=test"})
	c.must(201, "POST", "/v1/addons/podinfo/versions", map[string]any{"version": env["E2E_CHART_OLD"], "artifact": podinfoArtifact(env, env["E2E_CHART_OLD"]), "status": "default", "values_schema": podinfoSchema})
	c.must(201, "POST", "/v1/addons/podinfo/versions", map[string]any{"version": env["E2E_CHART_NEW"], "artifact": podinfoArtifact(env, env["E2E_CHART_NEW"]), "values_schema": podinfoSchema})

	onboarded := map[string]map[string]any{}
	for _, tg := range f.targets {
		onboarded[tg.name], _ = c.must(201, "POST", "/v1/clusters", tg.spec)
	}
	for _, tg := range f.targets {
		name, kube := tg.name, tg.kube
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
	if _, err := f.targets[0].kube.CoreV1().ServiceAccounts("kube-system").Get(bg, "argocd-manager", metav1.GetOptions{}); err != nil {
		t.Fatalf("ServiceAccount on %s: %v", t1, err)
	}
	for _, tg := range f.targets {
		f.ad.wantServers(tg.name, tg.server)
	}
}

// flowCapabilities waits until the capabilities of every target list podinfo.
func flowCapabilities(t *testing.T, f *m1Flows) {
	f.use(t)
	for _, tg := range f.targets {
		waitFor(t, 3*time.Minute, tg.name+" capabilities list podinfo", func() bool {
			m, _ := f.c.must(200, "GET", clusterPath(tg.name)+"/capabilities", nil)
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
}

// flowUpgrade moves podinfo on target 1 to the new chart version.
func flowUpgrade(t *testing.T, f *m1Flows) {
	f.use(t)
	c, env, k1 := f.c, f.env, f.targets[0].kube
	inst := clusterPath(t1) + "/instances/podinfo"
	m, _ := c.must(200, "PUT", inst, map[string]any{"addon": "podinfo", "version": env["E2E_CHART_NEW"]}, "If-Match", c.etag(inst))
	c.succeeds(opID(m), 6*time.Minute, "upgrade")
	d, err := k1.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
	if err != nil || !strings.Contains(d.Spec.Template.Spec.Containers[0].Image, env["E2E_CHART_NEW"]) {
		t.Fatalf("podinfo after upgrade: %v err %v", d, err)
	}
}

// flowUninstallAndInstall removes podinfo from target 1, then installs it again.
func flowUninstallAndInstall(t *testing.T, f *m1Flows) {
	f.use(t)
	c, env, k1 := f.c, f.env, f.targets[0].kube
	inst := clusterPath(t1) + "/instances/podinfo"
	m, _ := c.must(202, "DELETE", inst, nil, "If-Match", c.etag(inst))
	c.succeeds(opID(m), 6*time.Minute, "uninstall")
	waitFor(t, 3*time.Minute, "podinfo gone from "+t1, podinfoGone(k1))
	m, _ = c.must(200, "PUT", inst, map[string]any{"addon": "podinfo", "version": env["E2E_CHART_NEW"]}, "If-Match", c.etag(inst))
	c.succeeds(opID(m), 6*time.Minute, "install again")
	if _, err := k1.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{}); err != nil {
		t.Fatalf("podinfo Deployment: %v", err)
	}
}

// TestE2E runs the cluster lifecycle as one chain: each step needs the state
// the step before it left. A failed step skips the rest of the chain.
func TestE2E(t *testing.T) {
	env := loadEnv(t)
	gw := newGate()
	gateSrv := httptest.NewServer(gw)
	t.Cleanup(gateSrv.Close)
	// M4a: the http inventory, the webhook receiver and the git catalog. The receiver gets every event from the
	// start; TestE2EWebhookEvents reads what it got.
	inv := &inventory{clusters: map[string]map[string]any{}, kubeconfigs: map[string][]byte{}}
	kc1, err := os.ReadFile(env["E2E_TARGET1_KUBECONFIG"])
	if err != nil {
		t.Fatal(err)
	}
	kc1Secrets := kubeconfigSecrets(t, kc1)
	hk := &hook{}
	var srvURLs []string
	for _, h := range []http.Handler{inv, hk} {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		srvURLs = append(srvURLs, s.URL)
	}
	// The repo starts with no commit, so the sync at start fails ("branch
	// not found") and changes nothing; TestE2EGitCatalog fills it.
	repo := &gitRepo{t: t, dir: t.TempDir()}
	repo.run("init", "-q", "-b", "main")
	c := startServer(t, env, integrations{gate: gateSrv.URL + "/gate", inventory: srvURLs[0], hook: srvURLs[1], catalog: "file://" + repo.dir})
	k1 := kubeClient(t, env["E2E_TARGET1_KUBECONFIG"])
	k2 := kubeClient(t, env["E2E_TARGET2_KUBECONFIG"])
	kArgo := kubeClient(t, env["E2E_ARGOCD_KUBECONFIG"])
	ad := &argo{t: t, url: env["E2E_ARGOCD_URL"], token: env["E2E_ARGOCD_ADMIN_TOKEN"]}
	use := func(st *testing.T) { c.t, ad.t = st, st }

	art := func(v string) map[string]any { return podinfoArtifact(env, v) }
	schema := podinfoSchema
	ep1, ep2 := env["E2E_TARGET1_ENDPOINT"], env["E2E_TARGET2_ENDPOINT"]
	ipServer := "https://" + env["E2E_TARGET1_IP"] + ":6443"
	t2Spec := func(name string) map[string]any {
		return map[string]any{
			"name": name, "labels": map[string]string{"env": "test"}, "argocd_instance": "a1",
			"argocd_endpoint": map[string]any{"server": ep2, "ca_ref": ref("target2-login", "ca.crt"), "client_cert_ref": ref("target2-login", "client.pem")},
			"auth":            map[string]any{"strategy": "client-cert"},
		}
	}
	marker := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "rm-e2e-marker"}, Data: map[string]string{"kept": "yes"}}

	// The M1 flows, shared with TestE2EChart. The server runs on the host
	// here, so it reaches ArgoCD and target 1 through the host addresses.
	m1 := &m1Flows{c: c, ad: ad, env: env, argoURL: env["E2E_ARGOCD_URL"], targets: []m1Target{
		{name: t1, server: ep1, kube: k1, spec: target1Spec(ep1, ref("target1-admin", "kubeconfig"))},
		{name: t2, server: ep2, kube: k2, spec: t2Spec(t2)},
	}}
	ok := t.Run("TestE2EOnboardBoth", func(t *testing.T) { flowOnboard(t, m1) })
	ok = ok && t.Run("TestE2ECapabilities", func(t *testing.T) { flowCapabilities(t, m1) })
	// Upgrade and uninstall are the M1 flows; they run here on target 1.
	ok = ok && t.Run("TestE2EUpgrade", func(t *testing.T) { flowUpgrade(t, m1) })
	ok = ok && t.Run("TestE2EUninstallAndInstall", func(t *testing.T) { flowUninstallAndInstall(t, m1) })
	ok = ok && t.Run("TestE2EPausedCluster", func(t *testing.T) {
		use(t)
		// The node of target 2 is paused: it takes packets and answers none, so
		// ArgoCD waits for it. Target 1 must not notice.
		const addon = "podinfo-paused"
		node := t2 + "-control-plane" // a container of setup.sh
		docker := func(verb string) error {
			out, err := exec.Command("docker", verb, node).CombinedOutput()
			if err != nil {
				return fmt.Errorf("docker %s %s: %w: %s", verb, node, err, out)
			}
			return nil
		}
		c.must(201, "POST", "/v1/addons", map[string]any{"name": addon, "category": "demo", "target_namespace": addon})
		c.must(201, "POST", "/v1/addons/"+addon+"/versions", map[string]any{"version": env["E2E_CHART_OLD"], "artifact": art(env["E2E_CHART_OLD"]), "status": "default", "values_schema": schema})
		if err := docker("pause"); err != nil {
			t.Fatal(err)
		}
		paused := true
		t.Cleanup(func() {
			if paused {
				if err := docker("unpause"); err != nil {
					t.Error(err)
				}
			}
		})
		start := time.Now()
		path1, path2 := clusterPath(t1)+"/instances/"+addon, clusterPath(t2)+"/instances/"+addon
		// Target 2 first, so its call to ArgoCD is already waiting.
		m, _ := c.must(201, "PUT", path2, map[string]any{"addon": addon})
		op2 := opID(m)
		m, _ = c.must(201, "PUT", path1, map[string]any{"addon": addon})
		op1 := opID(m)

		// At least 100 s: 2 waits of our client (45 s each) fit in it. Every
		// new text about target 2 is printed, so the log shows what a real
		// ArgoCD says and when.
		var said string
		done1 := false
		for !done1 || time.Since(start) < 100*time.Second {
			if time.Since(start) > 6*time.Minute {
				t.Fatalf("the install on %s did not end in 6 minutes while %s is paused", t1, t2)
			}
			if p, _ := c.must(200, "GET", clusterPath(t1)+"/instances/podinfo", nil); p["state"] != "READY" {
				t.Fatalf("%s/podinfo = %v after %s, want READY while %s is paused", t1, p, time.Since(start).Round(time.Second), t2)
			}
			i, _ := c.must(200, "GET", path2, nil)
			op, _ := c.must(200, "GET", "/v1/operations/"+op2, nil)
			if now := fmt.Sprintf("state %v, last_error %q, operation %v %q", i["state"], i["last_error"], op["state"], op["message"]); now != said {
				said = now
				t.Logf("%s after %s: %s", t2, time.Since(start).Round(time.Second), said)
			}
			if !done1 {
				switch op, _ := c.must(200, "GET", "/v1/operations/"+op1, nil); op["state"] {
				case "SUCCEEDED":
					done1 = true
					t.Logf("installed on %s after %s", t1, time.Since(start).Round(time.Second))
				case "FAILED", "SUPERSEDED", "CANCELLED":
					t.Fatalf("install on %s = %v", t1, op)
				}
			}
			time.Sleep(time.Second)
		}

		if err := docker("unpause"); err != nil {
			t.Fatal(err) // the cleanup tries once more
		}
		paused = false
		waitFor(t, 3*time.Minute, "the API server of "+t2, func() bool {
			_, err := k2.CoreV1().Namespaces().Get(bg, "default", metav1.GetOptions{})
			return err == nil
		})
		if op := c.waitOp(op2, 6*time.Minute); op["state"] != "SUCCEEDED" {
			// It timed out while the cluster was away: send it again.
			t.Logf("the install on %s = %v; trying again", t2, op)
			m, _ := c.must(200, "PUT", path2, map[string]any{"addon": addon, "values": map[string]any{"replicaCount": 2}}, "If-Match", c.etag(path2))
			c.succeeds(opID(m), 6*time.Minute, "the second install on "+t2)
		}
		if i, _ := c.must(200, "GET", path2, nil); i["last_error"] != "" {
			t.Errorf("last_error of %s/%s = %v", t2, addon, i["last_error"])
		}
		for cl, path := range map[string]string{t1: path1, t2: path2} {
			m, _ := c.must(202, "DELETE", path, nil, "If-Match", c.etag(path))
			c.succeeds(opID(m), 6*time.Minute, "uninstall from "+cl)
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
	// M3: approval, cancel, reject, adopt and orphans. The gated addon is
	// podinfo-gated on target 1; installs and updates of it wait for gateName.
	gatedPath := clusterPath(t1) + "/instances/podinfo-gated"
	gatedApp := t1 + "-podinfo-gated"
	appSpec := func(name string) map[string]any {
		a := ad.app(name)
		if a == nil {
			ad.t.Fatalf("Application %s is not in ArgoCD", name)
		}
		spec, _ := a["spec"].(map[string]any)
		return spec
	}
	appRevision := func(name string) string {
		src, _ := appSpec(name)["source"].(map[string]any)
		return fmt.Sprint(src["targetRevision"])
	}
	autoSync := func(name string) bool {
		sp, _ := appSpec(name)["syncPolicy"].(map[string]any)
		return sp["automated"] != nil
	}
	// waiting checks the answer of a gated write: 202 with a WAITING_APPROVAL
	// Operation of kind, then waits for its gate ref. It returns both ids.
	waiting := func(m map[string]any, kind string) (id, gateRef string) {
		op, _ := m["operation"].(map[string]any)
		if op["state"] != "WAITING_APPROVAL" || op["kind"] != kind || op["gate"] != gateName {
			c.t.Fatalf("gated %s = %v, want a WAITING_APPROVAL %s Operation on %s", kind, m, kind, gateName)
		}
		id = opID(m)
		return id, c.waitGateRef(id)
	}
	oneRequest := func(id, kind string) {
		reqs := gw.requestsFor(id)
		if len(reqs) != 1 {
			c.t.Fatalf("the gate got %d requests for operation %s, want 1: %v", len(reqs), id, reqs)
		}
		if b := reqs[0].Body; b["kind"] != kind || b["cluster"] != t1 || b["instance"] != "podinfo-gated" {
			c.t.Fatalf("gate request = %v", b)
		}
	}
	gatedDeployment := func() (name string, replicas int32) {
		l, err := k1.AppsV1().Deployments("podinfo-gated").List(bg, metav1.ListOptions{})
		if err != nil || len(l.Items) != 1 {
			return "", -1
		}
		d := l.Items[0]
		if d.Spec.Replicas != nil {
			replicas = *d.Spec.Replicas
		}
		return d.Name, replicas
	}
	ok = ok && t.Run("TestE2EGatedInstall", func(t *testing.T) {
		use(t)
		c.must(201, "POST", "/v1/addons", map[string]any{"name": "podinfo-gated", "category": "demo", "target_namespace": "podinfo-gated"})
		c.must(201, "POST", "/v1/addons/podinfo-gated/versions", map[string]any{"version": env["E2E_CHART_OLD"], "artifact": art(env["E2E_CHART_OLD"]), "status": "default", "values_schema": schema})
		c.must(201, "POST", "/v1/addons/podinfo-gated/versions", map[string]any{"version": env["E2E_CHART_NEW"], "artifact": art(env["E2E_CHART_NEW"]), "values_schema": schema})

		m, _ := c.must(202, "PUT", gatedPath, map[string]any{"addon": "podinfo-gated", "version": env["E2E_CHART_OLD"]})
		id, gref := waiting(m, "install")
		// An unapproved change never reaches ArgoCD, also after the poller
		// asked the gate a few times.
		until := time.Now().Add(20 * time.Second)
		for time.Now().Before(until) {
			if ad.app(gatedApp) != nil {
				t.Fatalf("Application %s exists while the install waits for approval", gatedApp)
			}
			time.Sleep(2 * time.Second)
		}
		if op, _ := c.must(200, "GET", "/v1/operations/"+id, nil); op["state"] != "WAITING_APPROVAL" {
			t.Fatalf("operation after 20s = %v", op)
		}
		oneRequest(id, "install")
		// A callback signed with another secret is refused and decides nothing.
		if code, body := c.callback(id, []byte("not-the-secret"), map[string]any{"ref": gref, "state": "approved"}); code != http.StatusUnauthorized {
			t.Fatalf("callback with a bad signature = %d %s, want 401", code, body)
		}
		if op, _ := c.must(200, "GET", "/v1/operations/"+id, nil); op["state"] != "WAITING_APPROVAL" {
			t.Fatalf("operation after a bad callback = %v", op)
		}
		if code, body := c.callback(id, gateSecret, map[string]any{"ref": gref, "state": "approved", "message": "ok by e2e"}); code != http.StatusNoContent {
			t.Fatalf("signed callback = %d %s, want 204", code, body)
		}
		c.succeeds(id, 6*time.Minute, "gated install")
		waitFor(t, 3*time.Minute, "the podinfo-gated Deployment on "+t1, func() bool { n, _ := gatedDeployment(); return n != "" })
		if rev := appRevision(gatedApp); rev != env["E2E_CHART_OLD"] {
			t.Fatalf("%s targetRevision = %s, want %s", gatedApp, rev, env["E2E_CHART_OLD"])
		}
	})
	ok = ok && t.Run("TestE2EGatedCancel", func(t *testing.T) {
		use(t)
		before, h := c.must(200, "GET", gatedPath, nil)
		m, _ := c.must(202, "PUT", gatedPath, map[string]any{"addon": "podinfo-gated", "version": env["E2E_CHART_NEW"]}, "If-Match", h.Get("ETag"))
		id, _ := waiting(m, "update")
		oneRequest(id, "update")
		op, _ := c.must(200, "POST", "/v1/operations/"+id+":cancel", nil)
		if op["state"] != "CANCELLED" {
			t.Fatalf("cancel = %v", op)
		}
		// 2 polls later nothing has moved.
		time.Sleep(2 * pollInterval)
		if op, _ := c.must(200, "GET", "/v1/operations/"+id, nil); op["state"] != "CANCELLED" {
			t.Fatalf("operation after cancel = %v", op)
		}
		after, h2 := c.must(200, "GET", gatedPath, nil)
		if after["version"] != env["E2E_CHART_OLD"] || after["generation"] != before["generation"] || h2.Get("ETag") != h.Get("ETag") {
			t.Fatalf("instance after cancel = %v (ETag %s), before %v (ETag %s)", after, h2.Get("ETag"), before, h.Get("ETag"))
		}
		if rev := appRevision(gatedApp); rev != env["E2E_CHART_OLD"] {
			t.Fatalf("%s targetRevision after cancel = %s, want %s", gatedApp, rev, env["E2E_CHART_OLD"])
		}
	})
	ok = ok && t.Run("TestE2EGatedReject", func(t *testing.T) {
		use(t)
		before, h := c.must(200, "GET", gatedPath, nil)
		_, replicasBefore := gatedDeployment()
		m, _ := c.must(202, "PUT", gatedPath, map[string]any{"addon": "podinfo-gated", "version": env["E2E_CHART_OLD"], "values": map[string]any{"replicaCount": 3}}, "If-Match", h.Get("ETag"))
		id, gref := waiting(m, "update")
		oneRequest(id, "update")
		gw.decide(gref, "rejected", "outside the change window")
		op := c.waitOp(id, 2*time.Minute)
		if op["state"] != "FAILED" || !strings.HasPrefix(fmt.Sprint(op["message"]), "rejected by "+gateName) {
			t.Fatalf("rejected operation = %v, want FAILED \"rejected by %s: ...\"", op, gateName)
		}
		t.Logf("rejected operation message: %v", op["message"])
		after, h2 := c.must(200, "GET", gatedPath, nil)
		if fmt.Sprint(after["values"]) != fmt.Sprint(before["values"]) || after["generation"] != before["generation"] || h2.Get("ETag") != h.Get("ETag") {
			t.Fatalf("instance after reject = %v (ETag %s), before %v (ETag %s)", after, h2.Get("ETag"), before, h.Get("ETag"))
		}
		if _, n := gatedDeployment(); n != replicasBefore {
			t.Fatalf("podinfo-gated has %d replicas after the reject, want %d", n, replicasBefore)
		}
	})
	ok = ok && t.Run("TestE2EAdopt", func(t *testing.T) {
		use(t)
		const legacyApp, legacyNS, release, instName = "legacy-podinfo", "legacy", "legacy", "podinfo-legacy"
		adoptApp := t2 + "-" + instName
		inst := clusterPath(t2) + "/instances/" + instName
		deploy := func() (uid string, replicas int32, ann map[string]string) {
			d, err := k2.AppsV1().Deployments(legacyNS).Get(bg, "legacy-podinfo", metav1.GetOptions{})
			if err != nil {
				t.Fatalf("Deployment %s/legacy-podinfo on %s: %v", legacyNS, t2, err)
			}
			if d.Spec.Replicas != nil {
				replicas = *d.Spec.Replicas
			}
			return string(d.UID), replicas, d.Annotations
		}

		// Another tool installed podinfo: an Application in project default,
		// made with the ArgoCD admin session, then deleted without cascade so
		// the objects stay on the cluster with nothing that owns them.
		legacy := map[string]any{
			"metadata": map[string]any{"name": legacyApp, "namespace": "argocd"},
			"spec": map[string]any{
				"project":     "default",
				"destination": map[string]any{"name": t2, "namespace": legacyNS},
				"source": map[string]any{"repoURL": env["E2E_CHART_REPO"], "chart": env["E2E_CHART_NAME"], "targetRevision": env["E2E_CHART_OLD"],
					"helm": map[string]any{"releaseName": release, "valuesObject": map[string]any{"replicaCount": 1}}},
				"syncPolicy": map[string]any{"automated": map[string]any{"prune": true, "selfHeal": true}, "syncOptions": []string{"CreateNamespace=true"}},
			},
		}
		if code, raw := ad.send("POST", "/api/v1/applications", legacy); code != 200 {
			t.Fatalf("create %s = %d: %s", legacyApp, code, raw)
		}
		waitFor(t, 5*time.Minute, legacyApp+" Synced and Healthy", func() bool {
			st, _ := ad.app(legacyApp)["status"].(map[string]any)
			sync, _ := st["sync"].(map[string]any)
			health, _ := st["health"].(map[string]any)
			return sync["status"] == "Synced" && health["status"] == "Healthy"
		})
		uid, replicas, ann := deploy()
		t.Logf("legacy Deployment uid %s, replicas %d, tracking-id %q", uid, replicas, ann["argocd.argoproj.io/tracking-id"])
		if replicas != 1 {
			t.Fatalf("legacy Deployment has %d replicas, want 1", replicas)
		}
		if code, raw := ad.do("DELETE", "/api/v1/applications/"+legacyApp+"?cascade=false"); code != 200 {
			t.Fatalf("delete %s without cascade = %d: %s", legacyApp, code, raw)
		}
		waitFor(t, 2*time.Minute, legacyApp+" gone from ArgoCD", func() bool { return ad.app(legacyApp) == nil })
		if u, _, _ := deploy(); u != uid {
			t.Fatalf("the Deployment changed when %s was deleted: uid %s, was %s", legacyApp, u, uid)
		}

		imp := func(n int, want int, hdr ...string) http.Header {
			t.Helper()
			_, h := c.must(want, "POST", inst+":import", map[string]any{"addon": "podinfo", "version": env["E2E_CHART_OLD"], "namespace": legacyNS,
				"release_name": release, "values": map[string]any{"replicaCount": n}}, hdr...)
			return h
		}
		// adopt sends :adopt with body (nil for none) and waits for the end.
		adopt := func(body any, d time.Duration) map[string]any {
			t.Helper()
			m, _ := c.must(202, "POST", inst+":adopt", body, "If-Match", c.etag(inst))
			return c.waitOp(opID(m), d)
		}
		withPrev := map[string]any{"previous_applications": []string{legacyApp}}
		// stoppedBy checks an adopt that stopped: FAILED with a message that
		// has want, the Deployment untouched, auto-sync off, the row IMPORTED.
		stoppedBy := func(op map[string]any, want, what string) {
			t.Helper()
			msg := fmt.Sprint(op["message"])
			t.Logf("%s: %s", what, msg)
			if op["state"] != "FAILED" || !strings.HasPrefix(msg, "adopt stopped: ") || !strings.Contains(msg, want) {
				ad.logApp(adoptApp, "addons-"+t2)
				t.Fatalf("%s = %v, want FAILED \"adopt stopped: ...%s...\"", what, op, want)
			}
			if u, r, _ := deploy(); u != uid || r != 1 {
				t.Fatalf("after %s the Deployment is uid %s with %d replicas, want uid %s with 1", what, u, r, uid)
			}
			if autoSync(adoptApp) {
				t.Fatalf("%s has auto-sync on after %s", adoptApp, what)
			}
			if row, _ := c.must(200, "GET", inst, nil); row["management_mode"] != "IMPORTED" {
				t.Fatalf("row after %s = %v", what, row)
			}
		}

		c.must(201, "POST", inst+":import", map[string]any{"addon": "podinfo", "version": env["E2E_CHART_OLD"], "namespace": legacyNS,
			"release_name": release, "values": map[string]any{"replicaCount": 2}})
		if row, _ := c.must(200, "GET", inst, nil); row["management_mode"] != "IMPORTED" || row["release_name"] != release {
			t.Fatalf("imported row = %v", row)
		}
		// The objects still carry the tracking-id of legacy-podinfo, so ArgoCD
		// reports a SharedResourceWarning. With no list, that stops the adopt.
		stoppedBy(adopt(nil, 6*time.Minute), "Deployment/legacy-podinfo is part of applications argocd/"+adoptApp+" and "+legacyApp, "adopt with no previous_applications")
		// With legacy-podinfo listed the warning is accounted for, and the
		// values that do not match what runs stop it.
		stoppedBy(adopt(withPrev, 6*time.Minute), "Deployment/legacy/legacy-podinfo: spec.replicas", "adopt with other values")

		// Fix the values to match and adopt again: a clean adopt.
		imp(1, 200, "If-Match", c.etag(inst))
		op := adopt(withPrev, 6*time.Minute)
		if op["state"] != "SUCCEEDED" || op["message"] != "adopted" {
			ad.logApp(adoptApp, "addons-"+t2)
			t.Fatalf("adopt with the running values = %v, want SUCCEEDED \"adopted\"", op)
		}
		if row, _ := c.must(200, "GET", inst, nil); row["management_mode"] != "MANAGED" {
			t.Fatalf("row after the adopt = %v", row)
		}
		if !autoSync(adoptApp) {
			t.Fatalf("%s has auto-sync off after the adopt", adoptApp)
		}
		// The rename changes only ArgoCD's tracking metadata: ArgoCD syncs
		// the same Deployment, it does not create a new one.
		waitFor(t, 3*time.Minute, adoptApp+" READY", func() bool {
			row, _ := c.must(200, "GET", inst, nil)
			return row["state"] == "READY"
		})
		// The first auto-sync rewrites the tracking-id on the same object.
		waitFor(t, 3*time.Minute, "the Deployment tracking-id to name "+adoptApp, func() bool {
			_, _, ann := deploy()
			return strings.HasPrefix(ann["argocd.argoproj.io/tracking-id"], adoptApp+":")
		})
		u, r, ann := deploy()
		t.Logf("adopted Deployment uid %s, replicas %d, tracking-id %q", u, r, ann["argocd.argoproj.io/tracking-id"])
		if u != uid || r != 1 {
			ad.logApp(adoptApp, "addons-"+t2)
			t.Fatalf("after the adopt the Deployment is uid %s with %d replicas, want uid %s with 1", u, r, uid)
		}
	})
	ok = ok && t.Run("TestE2EOrphanReported", func(t *testing.T) {
		use(t)
		stray := t1 + "-stray"
		app := map[string]any{
			"metadata": map[string]any{"name": stray, "namespace": "argocd"},
			"spec": map[string]any{
				"project":     "addons-" + t1,
				"destination": map[string]any{"name": t1, "namespace": "rm-e2e-stray"},
				"source":      map[string]any{"repoURL": env["E2E_CHART_REPO"], "chart": env["E2E_CHART_NAME"], "targetRevision": env["E2E_CHART_OLD"]},
			},
		}
		if code, raw := ad.send("POST", "/api/v1/applications", app); code != 200 {
			t.Fatalf("create %s = %d: %s", stray, code, raw)
		}
		listed := func() map[string]any {
			m, _ := c.must(200, "GET", "/v1/orphans?cluster="+t1, nil)
			items, _ := m["items"].([]any)
			for _, it := range items {
				if o, _ := it.(map[string]any); o["name"] == stray {
					return o
				}
			}
			return nil
		}
		waitFor(t, time.Minute, stray+" in /v1/orphans", func() bool { return listed() != nil })
		if o := listed(); o["argocd_instance"] != "a1" || o["cluster"] != t1 || o["project"] != "addons-"+t1 {
			t.Fatalf("orphan = %v", o)
		}
		// Only a report: nothing deletes it.
		time.Sleep(15 * time.Second)
		if ad.app(stray) == nil {
			t.Fatalf("Application %s was deleted; an orphan is only reported", stray)
		}
		if code, raw := ad.do("DELETE", "/api/v1/applications/"+stray); code != 200 {
			t.Fatalf("delete %s = %d: %s", stray, code, raw)
		}
		waitFor(t, 2*time.Minute, stray+" gone from ArgoCD", func() bool { return ad.app(stray) == nil })
		waitFor(t, time.Minute, stray+" gone from /v1/orphans", func() bool { return listed() == nil })
	})
	// M4a: the git catalog. It runs here because it installs on target 1,
	// which is READY until TestE2EOffboardUninstall. That offboard uninstalls
	// this instance with the others.
	gitApp := t1 + "-" + gitAddon
	gitInst := clusterPath(t1) + "/instances/" + gitAddon
	var gitInstallOp string
	ok = ok && t.Run("TestE2EGitCatalog", func(t *testing.T) {
		use(t)
		old, nu := env["E2E_CHART_OLD"], env["E2E_CHART_NEW"]
		const overlayMsg = "set-by-git-overlay"
		dir := "addons/" + gitAddon + "/"
		version := func(v, status string) string {
			return fmt.Sprintf("artifact: {repo_url: %q, chart: %q, target_revision: %q}\nstatus: %s\n", env["E2E_CHART_REPO"], env["E2E_CHART_NAME"], v, status)
		}
		// syncTo calls :sync with no token and a body, as a git webhook
		// does, then waits until the source reports rev with no error.
		syncTo := func(rev string) {
			t.Helper()
			resp, err := http.Post(c.url+"/v1/catalog-sources/"+gitSource+":sync", "application/json", strings.NewReader(`{"ref": "refs/heads/main"}`))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusAccepted {
				t.Fatalf(":sync = %d, want 202", resp.StatusCode)
			}
			var st map[string]any
			waitFor(t, 2*time.Minute, gitSource+" at revision "+rev, func() bool {
				m, _ := c.must(200, "GET", "/v1/catalog-sources", nil)
				items, _ := m["items"].([]any)
				for _, it := range items {
					if s, _ := it.(map[string]any); s["name"] == gitSource {
						st = s
						return s["revision"] == rev
					}
				}
				return false
			})
			if errs, _ := st["errors"].(map[string]any); st["error"] != "" || len(errs) != 0 || st["type"] != "git" {
				t.Fatalf("%s after the sync = %v", gitSource, st)
			}
		}
		versionStatus := func(v string) any {
			t.Helper()
			m, _ := c.must(200, "GET", "/v1/addons/"+gitAddon+"/versions/"+v, nil)
			return m["status"]
		}
		gitDeployment := func() (image string) {
			l, err := k1.AppsV1().Deployments(gitAddon).List(bg, metav1.ListOptions{})
			if err != nil || len(l.Items) != 1 {
				return ""
			}
			return l.Items[0].Spec.Template.Spec.Containers[0].Image
		}

		if code, _, _ := c.call("POST", "/v1/catalog-sources/no-such-source:sync", nil); code != http.StatusNotFound {
			t.Fatalf(":sync of an unknown source = %d, want 404", code)
		}
		// 1. The addon with CHART_OLD as the default version.
		syncTo(repo.commit("add "+gitAddon, map[string]string{
			dir + "addon.yaml":                "category: demo\ntarget_namespace: " + gitAddon + "\n",
			dir + "versions/" + old + ".yaml": version(old, "default"),
		}))
		if a, _ := c.must(200, "GET", "/v1/addons/"+gitAddon, nil); a["source"] != gitSource {
			t.Fatalf("addon %s = %v, want source %s", gitAddon, a, gitSource)
		}
		code, m, _ := c.call("POST", "/v1/addons/"+gitAddon+"/versions", map[string]any{"version": nu, "artifact": art(nu)})
		if code != http.StatusConflict || !strings.Contains(fmt.Sprint(m["detail"]), "owned by catalog source "+gitSource) {
			t.Fatalf("API write to a git addon = %d %v, want 409 naming %s", code, m, gitSource)
		}
		// 2. Install on target 1 with no version: the default from git.
		m, _ = c.must(201, "PUT", gitInst, map[string]any{"addon": gitAddon})
		gitInstallOp = opID(m)
		c.succeeds(gitInstallOp, 6*time.Minute, "install of the git addon")
		if rev := appRevision(gitApp); rev != old {
			t.Fatalf("%s targetRevision = %s, want %s", gitApp, rev, old)
		}
		waitFor(t, 3*time.Minute, gitAddon+" Deployment on "+t1+" at "+old, func() bool { return strings.HasSuffix(gitDeployment(), ":"+old) })
		// 3. CHART_NEW becomes the default, and an overlay for env=test.
		syncTo(repo.commit("default "+nu+" and an overlay", map[string]string{
			dir + "versions/" + old + ".yaml": version(old, "available"),
			dir + "versions/" + nu + ".yaml":  version(nu, "default"),
			dir + "overlays/e2e.yaml":         "selector: env=test\npriority: 10\nvalues: {ui: {message: " + overlayMsg + "}}\n",
		}))
		if s := versionStatus(nu); s != "default" {
			t.Fatalf("version %s status = %v, want default", nu, s)
		}
		m, _ = c.must(200, "PUT", gitInst, map[string]any{"addon": gitAddon, "version": nu}, "If-Match", c.etag(gitInst))
		c.succeeds(opID(m), 6*time.Minute, "update of the git addon to "+nu)
		src, _ := appSpec(gitApp)["source"].(map[string]any)
		helm, _ := src["helm"].(map[string]any)
		vals, _ := helm["valuesObject"].(map[string]any)
		ui, _ := vals["ui"].(map[string]any)
		if src["targetRevision"] != nu || ui["message"] != overlayMsg {
			t.Fatalf("%s source = %v, want targetRevision %s and ui.message %s from the overlay", gitApp, src, nu, overlayMsg)
		}
		waitFor(t, 3*time.Minute, gitAddon+" Deployment on "+t1+" at "+nu, func() bool { return strings.HasSuffix(gitDeployment(), ":"+nu) })
		// 4. CHART_OLD is deleted from git: it becomes missing, and nothing
		// is uninstalled.
		syncTo(repo.commit("remove "+old, map[string]string{dir + "versions/" + old + ".yaml": ""}))
		if s := versionStatus(old); s != "missing" {
			t.Fatalf("version %s status after its file was deleted = %v, want missing", old, s)
		}
		until := time.Now().Add(10 * time.Second) // a few reconcile passes (interval 2s)
		for time.Now().Before(until) {
			if ad.app(gitApp) == nil {
				t.Fatalf("Application %s was deleted after a catalog sync", gitApp)
			}
			time.Sleep(2 * time.Second)
		}
		if row, _ := c.must(200, "GET", gitInst, nil); row["version"] != nu || row["desired"] != true {
			t.Fatalf("instance after the sync = %v", row)
		}
		if rev := appRevision(gitApp); rev != nu {
			t.Fatalf("%s targetRevision after the sync = %s, want %s", gitApp, rev, nu)
		}
		if img := gitDeployment(); !strings.HasSuffix(img, ":"+nu) {
			t.Fatalf("%s Deployment after the sync has image %q", gitAddon, img)
		}
		au, _ := c.must(200, "GET", "/v1/audit?object=catalog_source/"+gitSource, nil)
		items, _ := au["items"].([]any)
		syncs := 0
		for _, it := range items {
			if e, _ := it.(map[string]any); e["action"] == "sync" && e["actor"] == "catalog:"+gitSource {
				syncs++
			}
		}
		if syncs != 3 {
			t.Fatalf("%d sync audit rows for %s, want 3 (one per commit): %v", syncs, gitSource, items)
		}
	})
	// What Admin > Sources of the UI does: test a source, add it, and delete it. It
	// must sync with no restart, and its addon must stay after the delete.
	ok = ok && t.Run("TestE2ECatalogSource", func(t *testing.T) {
		use(t)
		const name, addon, token = "ui-catalog", "ui-catalog-demo", "ui-catalog-token"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/catalog" || r.Header.Get("Authorization") != "Bearer "+token {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"revision": "r1", "addons": []any{map[string]any{
				"name": addon, "target_namespace": addon, "overlays": []any{},
				"versions": []any{map[string]any{"version": env["E2E_CHART_NEW"], "status": "default", "artifact": art(env["E2E_CHART_NEW"])}},
			}}})
		}))
		defer srv.Close()
		path, addonPath := "/v1/catalog-sources/"+name, "/v1/addons/"+addon
		source := map[string]any{"name": name, "type": "http", "url": srv.URL}
		if code, m, _ := c.call("POST", "/v1/catalog-sources:test", source); code != http.StatusUnprocessableEntity {
			t.Fatalf("test with no token = %d %v, want 422", code, m)
		}
		source["token"] = token
		m, _ := c.must(200, "POST", "/v1/catalog-sources:test", source)
		if found, _ := m["addons"].([]any); len(found) != 1 {
			t.Fatalf("test = %v, want 1 addon", m)
		}
		if code, _, _ := c.call("GET", addonPath, nil); code != http.StatusNotFound {
			t.Fatalf("the addon after a test = %d, want 404: a test saves nothing", code)
		}
		c.must(201, "POST", "/v1/catalog-sources", source)
		waitFor(t, time.Minute, addon+" of the new source", func() bool {
			code, m, _ := c.call("GET", addonPath, nil)
			return code == http.StatusOK && m["source"] == name
		})
		edit := map[string]any{"category": "mine"}
		if code, m, _ := c.call("PATCH", addonPath, edit, "If-Match", c.etag(addonPath)); code != http.StatusConflict {
			t.Fatalf("API write to its addon = %d %v, want 409", code, m)
		}
		c.must(204, "DELETE", path, nil, "If-Match", c.etag(path))
		if m, _ := c.must(200, "PATCH", addonPath, edit, "If-Match", c.etag(addonPath)); m["source"] != "api" {
			t.Fatalf("addon after the delete of its source = %v, want source api", m)
		}
		version := addonPath + "/versions/" + env["E2E_CHART_NEW"]
		if m, _ := c.must(200, "GET", version, nil); m["status"] != "default" {
			t.Fatalf("version after the delete of its source = %v, want default", m)
		}
	})
	ok = ok && t.Run("TestE2EDrainAndOffboard", func(t *testing.T) {
		use(t)
		m, _ := c.must(200, "PATCH", "/v1/argocd-instances/a1", map[string]any{"status": "draining"}, "If-Match", c.etag("/v1/argocd-instances/a1"))
		if m["status"] != "draining" {
			t.Fatalf("a1 = %v", m)
		}
		code, body, _ := c.call("POST", "/v1/clusters", t2Spec(tNew))
		if code != http.StatusConflict {
			t.Fatalf("onboard on a draining instance = %d %v, want 409", code, body)
		}
		c.must(404, "GET", clusterPath(tNew), nil)
		ad.wantServers(tNew)
		code, body, _ = c.call("DELETE", "/v1/argocd-instances/a1", nil, "If-Match", c.etag("/v1/argocd-instances/a1"))
		if code != http.StatusConflict {
			t.Fatalf("delete a1 while it has clusters = %d %v, want 409", code, body)
		}
		c.must(200, "GET", "/v1/argocd-instances/a1", nil)
	})
	ok = ok && t.Run("TestE2EOffboardUninstall", func(t *testing.T) {
		use(t)
		op := c.offboard(ad, t1, "uninstall", "offboard uninstall")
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
		// delete of a record that is gone.
		rm := &argo{t: t, url: env["E2E_ARGOCD_URL"], token: env["E2E_ARGOCD_TOKEN"]}
		if code, raw := rm.deleteRecord(ipServer); code != http.StatusForbidden {
			t.Fatalf("delete of a missing record = %d %s, want 403", code, raw)
		}
	})
	ok = ok && t.Run("TestE2EReonboardProvidedToken", func(t *testing.T) {
		use(t)
		c.must(200, "PATCH", "/v1/argocd-instances/a1", map[string]any{"status": "active"}, "If-Match", c.etag("/v1/argocd-instances/a1"))
		m, _ := c.must(201, "POST", "/v1/clusters", map[string]any{
			"name": t1, "argocd_instance": "a1",
			"argocd_endpoint": map[string]any{"server": ep1, "ca_ref": ref("target1-token", "ca.crt")},
			"auth":            map[string]any{"strategy": "provided-token", "config": map[string]any{"token_ref": ref("target1-token", "token")}},
		})
		if m["state"] != "READY" || m["auth_strategy"] != "provided-token" {
			t.Fatalf("re-onboard = %v", m)
		}
		ad.wantServers(t1, ep1)
		c.offboard(ad, t1, "orphan", "offboard orphan of the re-onboarded cluster")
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
		c.offboard(ad, t2, "orphan", "offboard orphan")
		if ad.app(t2+"-podinfo") != nil {
			t.Fatalf("Application %s-podinfo is still in ArgoCD", t2)
		}
		ad.wantServers(t2)
		d, err := k2.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
		if err != nil || d.DeletionTimestamp != nil {
			t.Fatalf("podinfo Deployment on %s after the orphan offboard: %v err %v", t2, d, err)
		}
	})
	ok = ok && t.Run("TestE2EOffboardOrphanOfHangingApplication", func(t *testing.T) {
		use(t)
		// An uninstall on a cluster that is gone leaves Applications whose
		// cascade delete never ends. Here a finalizer of this test on one
		// Deployment has the same effect, in seconds and without a pause of the
		// node: an uninstall-mode offboard would need the whole
		// operation_timeout (5 minutes) to fail first. Only an offboard with
		// mode=orphan ends then. It relies on real ArgoCD: a delete with
		// cascade=false takes the cascade finalizer off an Application that is
		// being deleted.
		const hold = "runtime-manager.io/e2e-hold"
		app := t2 + "-podinfo"
		patch := func(body string) error {
			_, err := k2.AppsV1().Deployments("podinfo").Patch(bg, "podinfo", types.StrategicMergePatchType, []byte(body), metav1.PatchOptions{})
			return err
		}
		m, _ := c.must(201, "POST", "/v1/clusters", t2Spec(t2))
		// The cluster had podinfo before the offboard above, so its row is still
		// there, disabled. The automatic install leaves such an addon out: the
		// objects that mode=orphan left have the values of that time.
		if auto, _ := m["auto_installs"].([]any); len(auto) != 0 {
			t.Fatalf("auto_installs = %v, want none: the cluster had podinfo before", auto)
		}
		inst := clusterPath(t2) + "/instances/podinfo"
		m, _ = c.must(200, "PUT", inst, map[string]any{"addon": "podinfo"}, "If-Match", c.etag(inst))
		c.succeeds(opID(m), 6*time.Minute, "install of podinfo")
		c.waitForArgoCD(ad, t2)

		// Nothing may stay behind when this fails: the Deployment could never
		// go, and neither could the Application.
		t.Cleanup(func() {
			if err := patch(`{"metadata":{"$deleteFromPrimitiveList/finalizers":["` + hold + `"]}}`); err != nil && !apierrors.IsNotFound(err) {
				t.Errorf("take the finalizer off the Deployment: %v", err)
			}
			if t.Failed() {
				ad.do("DELETE", "/api/v1/applications/"+app+"?cascade=false")
			}
		})
		if err := patch(`{"metadata":{"finalizers":["` + hold + `"]}}`); err != nil {
			t.Fatal(err)
		}
		if code, raw := ad.do("DELETE", "/api/v1/applications/"+app+"?cascade=true"); code != 200 {
			t.Fatalf("delete %s with cascade = %d: %s", app, code, raw)
		}
		deleting := func() bool {
			a := ad.app(app)
			if a == nil {
				t.Fatalf("%s is gone, but its Deployment cannot go: the delete did not hang", app)
			}
			md, _ := a["metadata"].(map[string]any)
			return md["deletionTimestamp"] != nil
		}
		waitFor(t, 2*time.Minute, "the cascade delete of the Deployment", func() bool {
			d, err := k2.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{})
			return err == nil && d.DeletionTimestamp != nil && deleting()
		})
		time.Sleep(10 * time.Second)
		if !deleting() {
			t.Fatalf("%s is not being deleted any more", app)
		}

		m, _ = c.must(202, "DELETE", clusterPath(t2)+"?mode=orphan", nil, "If-Match", c.etag(clusterPath(t2)))
		op := c.succeeds(opID(m), 3*time.Minute, "offboard orphan with a hanging Application")
		t.Logf("offboard: %v", op["message"])
		if ad.app(app) != nil {
			t.Fatalf("%s is still in ArgoCD", app)
		}
		ad.wantServers(t2)
		if cl, _ := c.must(200, "GET", clusterPath(t2), nil); cl["state"] != "OFFBOARDED" {
			t.Fatalf("cluster = %v", cl)
		}
		if d, err := k2.AppsV1().Deployments("podinfo").Get(bg, "podinfo", metav1.GetOptions{}); err != nil || !slices.Contains(d.Finalizers, hold) {
			t.Fatalf("the Deployment did not hold the delete to the end: %v", err)
		}
	})
	// M4a: the inventory onboards the 2 targets
	// again, so they run after the M2 offboards, as
	// TestE2EReonboardProvidedToken does. A cluster with another name at the
	// same server would be refused (the server is taken). Each one offboards
	// its cluster at the end, so TestE2EDeleteArgoCD still finds every
	// cluster OFFBOARDED. Their labels do not match env=test, so the podinfo
	// addon is not installed again.
	ok = ok && t.Run("TestE2EInventoryOnboard", func(t *testing.T) {
		use(t)
		kc2, err := os.ReadFile(env["E2E_TARGET2_KUBECONFIG"])
		if err != nil {
			t.Fatal(err)
		}
		ca := clusterCA(t, kc2)
		endpoint := map[string]any{"server": ep2, "ca_data": base64.StdEncoding.EncodeToString(ca)}
		inv.set(t2, map[string]string{"team": "e2e", "tier": "one"}, endpoint)
		sec, err := kArgo.CoreV1().Secrets(secretNS).Get(bg, "target2-login", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		cert, key := splitPEM(sec.Data["client.pem"])
		spec := map[string]any{"name": t2, "inventory": invName, "argocd_instance": "a1",
			"auth": map[string]any{"strategy": "client-cert", "material": map[string]any{
				"cert_data": base64.StdEncoding.EncodeToString(cert), "key_data": base64.StdEncoding.EncodeToString(key)}}}
		// The inventory owns the labels: sending them as well is 400.
		withLabels := map[string]any{"labels": map[string]string{"tier": "x"}}
		for k, v := range spec {
			withLabels[k] = v
		}
		if code, m, _ := c.call("POST", "/v1/clusters", withLabels); code != http.StatusBadRequest {
			t.Fatalf("onboard with inventory and labels = %d %v, want 400", code, m)
		}
		m, _ := c.must(201, "POST", "/v1/clusters", spec)
		labels := func(cl map[string]any) string { return fmt.Sprint(cl["labels"]) }
		if m["state"] != "READY" || m["inventory"] != invName || labels(m) != "map[team:e2e tier:one]" {
			t.Fatalf("onboard from the inventory = %v", m)
		}
		if ep, _ := m["argocd_endpoint"].(map[string]any); ep["server"] != ep2 {
			t.Fatalf("endpoint = %v, want server %s from the inventory", m["argocd_endpoint"], ep2)
		}
		ad.wantServers(t2, ep2)
		// The re-read (interval 3s) brings a changed label.
		inv.set(t2, map[string]string{"team": "e2e", "tier": "two"}, endpoint)
		waitFor(t, time.Minute, t2+" with label tier=two", func() bool {
			cl, _ := c.must(200, "GET", clusterPath(t2), nil)
			return labels(cl) == "map[team:e2e tier:two]"
		})
		if !c.hasAudit(t2, "inventory-update") {
			t.Fatal("no inventory-update audit row")
		}
		if cl, _ := c.must(200, "GET", clusterPath(t2), nil); cl["state"] != "READY" || cl["inventory_missing"] != false || cl["inventory_note"] != "" {
			t.Fatalf("cluster after the re-read = %v", cl)
		}
		st, _ := c.must(200, "GET", "/v1/inventories", nil)
		items, _ := st["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("inventories = %v", st)
		}
		if s, _ := items[0].(map[string]any); s["name"] != invName || s["type"] != "http" || s["error"] != "" || s["last_success_at"] == nil {
			t.Fatalf("inventory status = %v", s)
		}
		inv.mu.Lock()
		bad := inv.bad
		inv.mu.Unlock()
		if len(bad) > 0 {
			t.Fatalf("the inventory refused calls: %v", bad)
		}
		c.offboard(ad, t2, "orphan", "offboard orphan of the inventory cluster")
		ad.wantServers(t2)
	})
	// What an admin does in the UI: add an inventory, pick a cluster from its
	// list and onboard it. Nobody gives a kubeconfig: it comes from the
	// inventory, also for the rotation and the offboard.
	ok = ok && t.Run("TestE2EInventoryKubeconfig", func(t *testing.T) {
		use(t)
		const name = "e2e-api-inv"
		path := "/v1/inventories/" + name
		endpoint := map[string]any{"server": ep1, "ca_data": base64.StdEncoding.EncodeToString(clusterCA(t, kc1))}
		inv.set(t1, map[string]string{"team": "e2e"}, endpoint)
		inv.setKubeconfig(t1, kc1)
		source := map[string]any{"url": srvURLs[0], "token": invToken}
		m, _ := c.must(200, "POST", "/v1/inventories:test", source)
		if m["with_kubeconfig"] != 1.0 || fmt.Sprint(m["errors"]) != "[]" {
			t.Fatalf("test of the inventory = %v", m)
		}
		source["name"] = name
		c.must(201, "POST", "/v1/inventories", source)
		removed := false
		t.Cleanup(func() {
			if !removed {
				c.call("DELETE", path, nil, "If-Match", c.etag(path))
			}
		})
		m, _ = c.must(200, "GET", path+"/clusters", nil)
		items, _ := m["items"].([]any)
		found := false
		for _, it := range items {
			cl, _ := it.(map[string]any)
			found = found || cl["name"] == t1 && cl["server"] == ep1 && cl["has_kubeconfig"] == true && cl["state"] == "OFFBOARDED" && cl["error"] == ""
		}
		if !found {
			t.Fatalf("clusters of the inventory = %v, want %s", m, t1)
		}
		if asked := inv.kubeconfigCalls(); len(asked) != 0 {
			t.Fatalf("a test or a list asked for a kubeconfig: %v", asked)
		}

		m, _ = c.must(201, "POST", "/v1/clusters", map[string]any{
			"name": t1, "inventory": name, "argocd_instance": "a1", "auth": map[string]any{"strategy": "serviceaccount-token"},
		})
		if m["state"] != "READY" || m["inventory"] != name || m["auth_strategy"] != "serviceaccount-token" || fmt.Sprint(m["labels"]) != "map[team:e2e]" {
			t.Fatalf("onboard with the kubeconfig of the inventory = %v", m)
		}
		// The login ran with that kubeconfig: it made the ServiceAccount.
		if _, err := k1.CoreV1().ServiceAccounts("kube-system").Get(bg, "argocd-manager", metav1.GetOptions{}); err != nil {
			t.Fatalf("ServiceAccount on %s: %v", t1, err)
		}
		ad.wantServers(t1, ep1)
		c.must(200, "POST", clusterPath(t1)+":rotate-token", nil, "If-Match", c.etag(clusterPath(t1)))
		ad.wantServers(t1, ep1)
		// No stored credential and no audit row holds the kubeconfig. The
		// login keeps its own ServiceAccount token (in the ArgoCD cluster
		// record), so the test does not ask for an empty credentials table.
		for _, where := range kubeconfigLeaks(t, env["E2E_DATABASE_URL"], kc1Secrets) {
			t.Errorf("the kubeconfig of the inventory is in %s", where)
		}
		// The offboard logs in with the inventory too, so nothing stays.
		c.offboard(ad, t1, "orphan", "offboard orphan of the cluster with the kubeconfig of the inventory")
		ad.wantServers(t1)
		if _, err := k1.CoreV1().ServiceAccounts("kube-system").Get(bg, "argocd-manager", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("ServiceAccount argocd-manager after the offboard: err %v, want not found", err)
		}
		for _, n := range inv.kubeconfigCalls() {
			if n != t1 {
				t.Errorf("asked for the kubeconfig of %s", n)
			}
		}
		inv.setKubeconfig(t1, nil)
		c.must(204, "DELETE", path, nil, "If-Match", c.etag(path))
		removed = true
	})
	// What the Onboard form of the UI sends for a pasted kubeconfig: the
	// kubeconfig in access.kubeconfig, and its CA in argocd_endpoint.ca_data.
	ok = ok && t.Run("TestE2EPastedKubeconfig", func(t *testing.T) {
		use(t)
		ca := clusterCA(t, kc1)
		m, _ := c.must(201, "POST", "/v1/clusters", map[string]any{
			"name": t1, "inventory": "builtin", "argocd_instance": "a1",
			"argocd_endpoint": map[string]any{"server": ep1, "ca_data": base64.StdEncoding.EncodeToString(ca)},
			"auth":            map[string]any{"strategy": "serviceaccount-token"},
			"access":          map[string]any{"kubeconfig": base64.StdEncoding.EncodeToString(kc1)},
		})
		if m["state"] != "READY" || m["auth_strategy"] != "serviceaccount-token" {
			t.Fatalf("onboard with a pasted kubeconfig = %v", m)
		}
		ad.wantServers(t1, ep1)
		for _, where := range kubeconfigLeaks(t, env["E2E_DATABASE_URL"], kc1Secrets) {
			t.Errorf("the pasted kubeconfig is in %s", where)
		}
		// Nothing kept the kubeconfig, so the offboard cannot log in. The
		// ServiceAccount stays, as the Offboard dialog says. Delete it here, so
		// the next subtests start clean.
		c.offboard(ad, t1, "orphan", "offboard orphan of the pasted cluster")
		ad.wantServers(t1)
		if _, err := k1.CoreV1().ServiceAccounts("kube-system").Get(bg, "argocd-manager", metav1.GetOptions{}); err != nil {
			t.Fatalf("ServiceAccount argocd-manager after the offboard: %v, want it to stay", err)
		}
		if err := k1.RbacV1().ClusterRoleBindings().Delete(bg, "argocd-manager", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := k1.CoreV1().ServiceAccounts("kube-system").Delete(bg, "argocd-manager", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	// M7: adopt clusters that ArgoCD already has. The owner's record is at the
	// server of target 2, which no cluster uses now: both targets are
	// OFFBOARDED, and the UI subtest below onboards target 1 only.
	ok = ok && t.Run("TestE2EAdoptCluster", func(t *testing.T) {
		use(t)
		const project, addon, ownApp = "addons-" + brownfield, "podinfo-brown", "rm-e2e-brownfield-own"
		path := clusterPath(brownfield)
		// env=test matches the install_selector of podinfo: an adopt installs
		// nothing, an onboard with these labels would.
		labels := map[string]string{"env": "test", "provider": "kind", "team": "owner"}
		o := newOwner(t, ad, k2, kArgo, brownfield, ep2, labels)
		t.Cleanup(func() { c.releaseIfLive(t, brownfield) })
		before := o.login(t)

		// The owner runs an Application of its own there, in project default.
		// It is never synced: only its record must stay as it is.
		t.Cleanup(func() { ad.t = t; ad.do("DELETE", "/api/v1/applications/"+ownApp+"?cascade=false") })
		if code, raw := ad.send("POST", "/api/v1/applications?upsert=true", map[string]any{
			"metadata": map[string]any{"name": ownApp, "namespace": "argocd"},
			"spec": map[string]any{"project": "default", "destination": map[string]any{"name": brownfield, "namespace": "rm-e2e-own"},
				"source": map[string]any{"repoURL": env["E2E_CHART_REPO"], "chart": env["E2E_CHART_NAME"], "targetRevision": env["E2E_CHART_OLD"]}},
		}); code != 200 {
			t.Fatalf("create %s = %d: %s", ownApp, code, raw)
		}
		ownState := func() string {
			a := ad.app(ownApp)
			if a == nil {
				t.Fatalf("the owner's Application %s is gone", ownApp)
			}
			md, _ := a["metadata"].(map[string]any)
			return fmt.Sprint(md["uid"], md["labels"], a["spec"])
		}
		ownBefore := ownState()
		same := func(when string) {
			t.Helper()
			o.unchanged(t, before, when)
			if ownState() != ownBefore {
				t.Fatalf("%s: the owner's Application changed", when)
			}
		}

		// What runtime-manager relies on: ArgoCD answers 404 with gRPC code 5
		// for a project that does not exist, also to runtime-manager's own
		// token, which may read addons-* only.
		rm := &argo{t: t, url: env["E2E_ARGOCD_URL"], token: env["E2E_ARGOCD_TOKEN"]}
		for who, a := range map[string]*argo{"the admin": ad, "runtime-manager": rm} {
			code, raw := a.do("GET", "/api/v1/projects/"+project)
			var e struct {
				Code int `json:"code"`
			}
			if err := json.Unmarshal(raw, &e); err != nil || code != 404 || e.Code != 5 {
				t.Fatalf("missing project, read by %s = %d %s, want 404 with code 5", who, code, raw)
			}
		}

		u := c.unmanaged(brownfield)
		if u == nil || u["adoptable"] != true || u["server"] != ep2 {
			t.Fatalf("unmanaged record = %v, want it adoptable at %s", u, ep2)
		}
		t.Logf("unmanaged record: %v", u)

		// An onboard that would work otherwise (the login of target 2) does
		// not replace the record.
		refused := func(when string) {
			t.Helper()
			code, m, _ := c.call("POST", "/v1/clusters", t2Spec(brownfield))
			if code != http.StatusConflict || !strings.Contains(fmt.Sprint(m["detail"]), path+":adopt") {
				t.Fatalf("onboard %s = %d %v, want 409 that names :adopt", when, code, m)
			}
			same("onboard " + when)
		}
		refused("before the adopt")
		c.must(404, "GET", path, nil)

		req := map[string]any{"argocd_instance": "a1"}
		plan, _ := c.must(200, "POST", path+":adopt?dry_run=true", req)
		apps, _ := plan["apps_in_project"].([]any)
		if fmt.Sprint(plan["labels"]) != fmt.Sprint(labels) || plan["project"] != project || plan["project_exists"] != false || len(apps) != 0 {
			t.Fatalf("plan = %v", plan)
		}
		if ad.hasProject(project) {
			t.Fatal("the dry run made the AppProject")
		}
		c.must(404, "GET", path, nil)
		same("after the dry run")

		adopt := func(when string) map[string]any {
			t.Helper()
			m, _ := c.must(201, "POST", path+":adopt", req)
			ep, _ := m["argocd_endpoint"].(map[string]any)
			if m["state"] != "READY" || m["origin"] != "adopted" || ep["server"] != ep2 {
				t.Fatalf("%s = %v", when, m)
			}
			// Exactly the owner's labels: none that ArgoCD adds to its Secret.
			if fmt.Sprint(m["labels"]) != fmt.Sprint(labels) {
				t.Fatalf("%s: labels = %v, want %v", when, m["labels"], labels)
			}
			if !ad.hasProject(project) {
				t.Fatalf("%s: no AppProject %s", when, project)
			}
			if c.unmanaged(brownfield) != nil {
				t.Fatalf("%s: the record is still listed as unmanaged", when)
			}
			same(when)
			return m
		}
		adopt("the adopt")
		c.must(200, "POST", path+":adopt", req) // the same call again changes nothing

		c.must(201, "POST", "/v1/addons", map[string]any{"name": addon, "category": "demo", "target_namespace": addon})
		c.must(201, "POST", "/v1/addons/"+addon+"/versions", map[string]any{"version": env["E2E_CHART_OLD"], "artifact": art(env["E2E_CHART_OLD"]), "status": "default", "values_schema": schema})
		inst := path + "/instances/" + addon
		m, _ := c.must(201, "PUT", inst, map[string]any{"addon": addon, "version": env["E2E_CHART_OLD"]})
		c.succeeds(opID(m), 6*time.Minute, "install on the adopted cluster")
		waitFor(t, 3*time.Minute, addon+" Healthy", func() bool {
			i, _ := c.must(200, "GET", inst, nil)
			return i["health"] == "Healthy"
		})
		deployments := func() int {
			l, err := k2.AppsV1().Deployments(addon).List(bg, metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			return len(l.Items)
		}
		if deployments() != 1 {
			t.Fatalf("%d Deployments in %s on %s, want 1", deployments(), addon, t2)
		}
		l, _ := c.must(200, "GET", path+"/instances", nil)
		if items, _ := l["items"].([]any); len(items) != 1 || ad.app(brownfield+"-podinfo") != nil {
			t.Fatalf("instances = %v, want only %s: an adopt installs nothing", l["items"], addon)
		}
		same("after the install")

		for _, w := range [][2]string{{"POST", path + ":rotate-token"}, {"PUT", path + "/argocd-auth"}, {"PATCH", path + "/argocd-endpoint"}} {
			body := map[string]any{}
			if w[0] == "PATCH" {
				body["argocd_endpoint"] = map[string]any{"server": badServer}
			}
			code, m, _ := c.call(w[0], w[1], body, "If-Match", c.etag(path))
			if code != http.StatusConflict || !strings.Contains(fmt.Sprint(m["detail"]), "is adopted") {
				t.Fatalf("%s %s = %d %v, want 409", w[0], w[1], code, m)
			}
		}
		same("after the refused login changes")
		// The login refresh runs every 3s in this test. It skips the cluster.
		time.Sleep(10 * time.Second)
		same("after some login refreshes")
		if c.hasAudit(brownfield, "refresh-login") {
			t.Fatal("the login refresh wrote an adopted cluster")
		}

		released := func(when string) {
			t.Helper()
			if ad.hasProject(project) {
				t.Fatalf("%s: the AppProject %s is still there", when, project)
			}
			ad.wantServers(brownfield, ep2)
			if u := c.unmanaged(brownfield); u == nil || u["adoptable"] != true {
				t.Fatalf("%s: unmanaged record = %v, want it adoptable again", when, u)
			}
			same(when)
		}
		c.release(brownfield, "uninstall")
		waitFor(t, 3*time.Minute, addon+" gone from "+t2, func() bool { return deployments() == 0 })
		if ad.app(brownfield+"-"+addon) != nil {
			t.Fatalf("Application %s-%s is still in ArgoCD", brownfield, addon)
		}
		released("after the release")
		refused("after the release")

		adopt("the second adopt")
		c.release(brownfield, "orphan")
		released("after the second release")

		// runtime-manager never holds the owner's token.
		for _, where := range kubeconfigLeaks(t, env["E2E_DATABASE_URL"], [][]byte{o.token}) {
			t.Errorf("the owner's token is in %s", where)
		}
		waitFor(t, time.Minute, "the adopted and released events", func() bool {
			return hk.has("cluster.adopted", brownfield) && hk.has("cluster.released", brownfield)
		})
		if hk.has("cluster.onboarded", brownfield) || hk.has("cluster.offboarded", brownfield) {
			t.Fatal("an adopted cluster sent an event of an onboarded one")
		}
	})
	// ArgoCD lists the cluster it runs in without a Secret for it.
	ok = ok && t.Run("TestE2EAdoptInCluster", func(t *testing.T) {
		use(t)
		const name, server, ns = "in-cluster", "https://kubernetes.default.svc", "rm-e2e-in-cluster"
		path := clusterPath(name)
		secrets := func() int {
			l, err := kArgo.CoreV1().Secrets("argocd").List(bg, metav1.ListOptions{LabelSelector: "argocd.argoproj.io/secret-type=cluster"})
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, s := range l.Items {
				if string(s.Data["server"]) == server {
					n++
				}
			}
			return n
		}
		if n := secrets(); n != 0 {
			t.Fatalf("%d cluster Secrets at %s, want none", n, server)
		}
		u := c.unmanaged(name)
		if u == nil || u["adoptable"] != true || u["server"] != server {
			t.Fatalf("unmanaged %s = %v, want it adoptable at %s", name, u, server)
		}
		t.Logf("unmanaged record: %v", u)
		t.Cleanup(func() {
			c.releaseIfLive(t, name)
			if err := kArgo.CoreV1().Namespaces().Delete(bg, ns, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				t.Error(err)
			}
		})
		m, _ := c.must(201, "POST", path+":adopt", map[string]any{"argocd_instance": "a1", "labels": map[string]string{"env": "mgmt"}})
		if m["state"] != "READY" || m["origin"] != "adopted" || fmt.Sprint(m["labels"]) != "map[env:mgmt]" {
			t.Fatalf("adopt = %v", m)
		}
		if !ad.hasProject("addons-" + name) {
			t.Fatalf("no AppProject addons-%s", name)
		}
		// The built-in system-namespaces chart is small: it pulls no image.
		c.must(201, "PUT", path+"/namespaces/"+ns, map[string]any{"labels": map[string]string{"team": "e2e"}})
		waitFor(t, 3*time.Minute, "namespace "+ns+" on the ArgoCD cluster", func() bool {
			n, err := kArgo.CoreV1().Namespaces().Get(bg, ns, metav1.GetOptions{})
			return err == nil && n.Labels["team"] == "e2e"
		})
		c.release(name, "uninstall")
		if ad.hasProject("addons-"+name) || ad.app(name+"-namespaces") != nil {
			t.Fatal("the AppProject or the namespaces Application is still in ArgoCD")
		}
		if n, err := kArgo.CoreV1().Namespaces().Get(bg, ns, metav1.GetOptions{}); err != nil || n.DeletionTimestamp != nil {
			t.Fatalf("namespace %s after the release: %v err %v", ns, n, err)
		}
		ad.wantServers(name, server)
		if n := secrets(); n != 0 {
			t.Fatalf("%d cluster Secrets at %s after the release, want none", n, server)
		}
		if u := c.unmanaged(name); u == nil || u["adoptable"] != true {
			t.Fatalf("unmanaged %s after the release = %v", name, u)
		}
	})
	ok = ok && t.Run("TestE2EWebhookEvents", func(t *testing.T) {
		use(t)
		if gitInstallOp == "" {
			t.Fatal("no git install operation")
		}
		want := [][2]string{
			{"operation.running", gitInstallOp}, {"operation.succeeded", gitInstallOp},
			{"cluster.onboarded", t1}, {"cluster.onboarded", t2},
			{"catalog.synced", gitSource},
		}
		missing := func() (out []string) {
			for _, w := range want {
				if !hk.has(w[0], w[1]) {
					out = append(out, w[0]+" "+w[1])
				}
			}
			return out
		}
		deadline := time.Now().Add(time.Minute)
		for len(missing()) > 0 && time.Now().Before(deadline) {
			time.Sleep(time.Second)
		}
		miss := missing()
		hk.mu.Lock()
		calls, events, bodies, bad := hk.calls, append([]hookEvent(nil), hk.events...), append([][]byte(nil), hk.bodies...), append([]string(nil), hk.bad...)
		hk.mu.Unlock()
		types := map[string]int{}
		for _, e := range events {
			types[e.Type]++
		}
		t.Logf("the receiver got %d calls and took %d events: %v", calls, len(events), types)
		// Every call is signed with the sink secret.
		if len(bad) > 0 {
			t.Fatalf("calls that failed the checks: %v", bad)
		}
		if len(miss) > 0 {
			t.Fatalf("events not received after 1m: %v", miss)
		}
		// No body holds a secret.
		for _, b := range bodies {
			for _, s := range append(kc1Secrets, hookSecret, []byte(invToken), []byte(env["E2E_ARGOCD_TOKEN"])) {
				if bytes.Contains(b, s) {
					t.Fatalf("an event body holds a secret: %s", b)
				}
			}
		}
	})
	ok = ok && t.Run("TestE2ELogin", func(t *testing.T) {
		use(t)
		subject := "user:" + env["E2E_DEX_EMAIL"]
		// browser keeps cookies and follows redirects, like a browser. It
		// never sends a bearer token.
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		browser := &http.Client{Jar: jar, Timeout: 30 * time.Second}
		send := func(cl *http.Client, method, path string, body any, hdr ...string) (int, map[string]any) {
			t.Helper()
			var rd io.Reader
			if body != nil {
				b, _ := json.Marshal(body)
				rd = bytes.NewReader(b)
			}
			req, _ := http.NewRequest(method, c.url+path, rd)
			req.Header.Set("Content-Type", "application/json")
			for i := 0; i+1 < len(hdr); i += 2 {
				req.Header.Set(hdr[i], hdr[i+1])
			}
			resp, err := cl.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			defer resp.Body.Close()
			var m map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&m)
			return resp.StatusCode, m
		}

		if code, m := send(http.DefaultClient, "GET", "/v1/me", nil); code != 401 {
			t.Fatalf("GET /v1/me with no login = %d, want 401: %v", code, m)
		}

		// The login: runtime-manager -> Dex -> its mock connector -> Dex ->
		// /auth/callback -> return_to. The mock connector shows no form.
		resp, err := browser.Get(c.url + "/auth/login?return_to=/v1/me")
		if err != nil {
			t.Fatalf("login: %v", err)
		}
		var me map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&me)
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.Request.URL.String() != c.url+"/v1/me" {
			t.Fatalf("login ended at %s with %d, want %s/v1/me with 200: %v", resp.Request.URL, resp.StatusCode, c.url, me)
		}
		code, me := send(browser, "GET", "/v1/me", nil)
		csrf, _ := me["csrf_token"].(string)
		roles, _ := me["roles"].([]any)
		groups, _ := me["groups"].([]any)
		if code != 200 || me["subject"] != subject || csrf == "" || !slices.Contains(roles, any("admin")) || !slices.Contains(groups, any("authors")) {
			t.Fatalf("GET /v1/me with the session = %d %v, want 200, subject %s, a csrf_token, group authors and role admin", code, me, subject)
		}

		// A change with the cookie needs X-CSRF-Token, and an Origin, when
		// sent, must be external_url.
		addon := map[string]any{"name": "login-check", "category": "demo", "target_namespace": "login-check"}
		if code, m := send(browser, "POST", "/v1/addons", addon); code != 403 {
			t.Fatalf("POST /v1/addons with no X-CSRF-Token = %d, want 403: %v", code, m)
		}
		if code, m := send(browser, "POST", "/v1/addons", addon, "X-CSRF-Token", csrf, "Origin", "http://evil.example"); code != 403 {
			t.Fatalf("POST /v1/addons from Origin http://evil.example = %d, want 403: %v", code, m)
		}
		if code, m := send(browser, "POST", "/v1/addons", addon, "X-CSRF-Token", csrf, "Origin", c.url); code != 201 {
			t.Fatalf("POST /v1/addons with X-CSRF-Token = %d, want 201: %v", code, m)
		}
		m, _ := c.must(200, "GET", "/v1/audit?object=addon/login-check", nil)
		items, _ := m["items"].([]any)
		var actors []any
		for _, it := range items {
			if e, _ := it.(map[string]any); e["action"] == "create" {
				actors = append(actors, e["actor"])
			}
		}
		if len(actors) != 1 || actors[0] != subject {
			t.Fatalf("actors of the create audit row = %v, want [%s]", actors, subject)
		}

		// The mock connector has no password, so Dex does not allow the
		// password grant and the test cannot get an ID token to use as a
		// bearer. The unit tests cover bearer JWTs.
		t.Log("bearer step skipped: the Dex mockCallback connector has no password grant")

		// Log out, then the old cookie no longer works.
		apiURL, _ := url.Parse(c.url)
		var session string
		for _, ck := range jar.Cookies(apiURL) {
			if ck.Name == "rm_session" {
				session = ck.String()
			}
		}
		if session == "" {
			t.Fatalf("no rm_session cookie after the login: %v", jar.Cookies(apiURL))
		}
		if code, m := send(browser, "POST", "/auth/logout", nil, "X-CSRF-Token", csrf); code != 204 {
			t.Fatalf("POST /auth/logout = %d, want 204: %v", code, m)
		}
		if code, m := send(http.DefaultClient, "GET", "/v1/me", nil, "Cookie", session); code != 401 {
			t.Fatalf("GET /v1/me with the cookie after logout = %d, want 401: %v", code, m)
		}
		if code, m := send(browser, "GET", "/v1/me", nil); code != 401 {
			t.Fatalf("GET /v1/me from the browser after logout = %d, want 401: %v", code, m)
		}

		c.must(204, "DELETE", "/v1/addons/login-check", nil, "If-Match", c.etag("/v1/addons/login-check"))
	})
	// M5: the web UI in a real browser (web/e2e/ui.spec.ts). Every cluster is
	// OFFBOARDED here, so it onboards target 1 again first. Its labels do not
	// match env=test, so the browser installs itself. It installs its own
	// instance, podinfo-ui, in its own namespace, so it does not depend on the
	// state the earlier subtests left in podinfo. It offboards the
	// cluster at the end, so TestE2EDeleteArgoCD still finds every cluster
	// OFFBOARDED. The browser also adopts and releases a record that an owner
	// made at target 2. RM_E2E_SKIP_UI=1 skips it (setup.sh then installs no
	// browser); a skip is not a pass.
	ok = ok && t.Run("TestE2EUI", func(t *testing.T) {
		use(t)
		if os.Getenv("RM_E2E_SKIP_UI") == "1" {
			t.Skip("RM_E2E_SKIP_UI=1: the browser e2e did not run")
		}
		code, page, _ := c.raw("GET", "/", nil)
		if code != 200 || bytes.Contains(page, []byte("UI not built")) || !bytes.Contains(page, []byte(`name="rm-config"`)) {
			t.Fatalf("GET / = %d: the server does not serve the built UI. Run make web, then go test -tags e2e,ui (make e2e does both)", code)
		}
		m, _ := c.must(201, "POST", "/v1/clusters", map[string]any{
			"name": t1, "labels": map[string]string{"team": "ui"}, "argocd_instance": "a1",
			"argocd_endpoint": map[string]any{"server": ep1},
			"auth":            map[string]any{"strategy": "serviceaccount-token"},
			"access":          map[string]any{"kubeconfig_ref": ref("target1-admin", "kubeconfig")},
		})
		if auto, _ := m["auto_installs"].([]any); m["state"] != "READY" || len(auto) != 0 {
			t.Fatalf("onboard for the UI = %v, want READY with no auto-install", m)
		}
		// The UI installs its own addon, so its install is a fresh target.
		const uiAddon = "podinfo-ui"
		c.must(201, "POST", "/v1/addons", map[string]any{"name": uiAddon, "category": "demo", "target_namespace": uiAddon})
		c.must(201, "POST", "/v1/addons/"+uiAddon+"/versions", map[string]any{"version": env["E2E_CHART_OLD"], "artifact": art(env["E2E_CHART_OLD"]), "status": "default", "values_schema": schema})
		c.must(201, "POST", "/v1/addons/"+uiAddon+"/versions", map[string]any{"version": env["E2E_CHART_NEW"], "artifact": art(env["E2E_CHART_NEW"]), "values_schema": schema})
		uiGone := func() bool {
			l, err := k1.AppsV1().Deployments(uiAddon).List(bg, metav1.ListOptions{})
			return apierrors.IsNotFound(err) || (err == nil && len(l.Items) == 0)
		}
		// A failed run still offboards (best effort), so ArgoCD keeps no record
		// of the cluster.
		offboarded := false
		t.Cleanup(func() {
			if offboarded {
				return
			}
			if code, m, _ := c.call("DELETE", clusterPath(t1)+"?mode=uninstall", nil, "If-Match", c.etag(clusterPath(t1))); code == http.StatusAccepted {
				c.waitOp(opID(m), 10*time.Minute)
			}
		})

		o := newOwner(t, ad, k2, kArgo, brownUI, ep2, map[string]string{"env": "test"})
		t.Cleanup(func() { c.releaseIfLive(t, brownUI) })
		before := o.login(t)

		web, err := filepath.Abs(filepath.Join("..", "..", "web"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(bg, 25*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "npx", "--no-install", "playwright", "test")
		cmd.Dir = web
		cmd.Env = append(os.Environ(), "RM_BASE_URL="+c.url, "RM_E2E_CLUSTER="+t1, "RM_E2E_ADDON="+uiAddon, "RM_E2E_FIELD=replicaCount", "RM_E2E_ADOPT="+brownUI)
		out := &lineLog{t: t}
		cmd.Stdout, cmd.Stderr = out, out
		cmd.WaitDelay = 10 * time.Second
		start := time.Now()
		err = cmd.Run()
		out.flush()
		if err != nil {
			// Show what ArgoCD says about the Application, because the browser
			// only sees the Operation message.
			if a := ad.app(t1 + "-" + uiAddon); a == nil {
				t.Logf("ArgoCD has no Application %s-%s", t1, uiAddon)
			} else {
				st, _ := a["status"].(map[string]any)
				ops, _ := st["operationState"].(map[string]any)
				t.Logf("ArgoCD Application %s-%s: sync=%v health=%v conditions=%v operationState.message=%v",
					t1, uiAddon, st["sync"], st["health"], st["conditions"], ops["message"])
			}
			t.Fatalf("playwright test: %v after %s. Traces: %s. Report: %s (open it with: npx playwright show-report e2e-results/report, in web/)",
				err, time.Since(start).Round(time.Second), filepath.Join(web, "e2e-results", "traces"), filepath.Join(web, "e2e-results", "report"))
		}
		t.Logf("playwright test passed in %s", time.Since(start).Round(time.Second))

		// The browser made the changes: both Operations name the login user.
		subject := "user:" + env["E2E_DEX_EMAIL"]
		ops, _ := c.must(200, "GET", "/v1/operations?limit=500&cluster="+t1, nil)
		items, _ := ops["items"].([]any)
		byUser := map[string]bool{}
		for _, it := range items {
			if op, _ := it.(map[string]any); op["actor"] == subject && op["instance"] == uiAddon && op["state"] == "SUCCEEDED" {
				byUser[fmt.Sprint(op["kind"])] = true
			}
		}
		if !byUser["install"] || !byUser["uninstall"] {
			t.Fatalf("succeeded %s Operations by %s = %v, want install and uninstall", uiAddon, subject, byUser)
		}
		waitFor(t, 3*time.Minute, uiAddon+" gone from "+t1, uiGone)
		cl, _ := c.must(200, "GET", clusterPath(brownUI), nil)
		if cl["state"] != "OFFBOARDED" || cl["origin"] != "adopted" || fmt.Sprint(cl["labels"]) != "map[env:test provider:kind]" {
			t.Fatalf("the cluster the browser adopted and released = %v", cl)
		}
		o.unchanged(t, before, "after the browser's adopt and release")

		c.offboard(ad, t1, "uninstall", "offboard uninstall of the UI cluster")
		offboarded = true
		ad.wantServers(t1)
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

const (
	// chartArgoCD is the ArgoCD URL inside rm-argocd, where the chart runs.
	chartArgoCD = "http://argocd-server.argocd.svc"
	// chartTarget1Admin is the Secret (in secretNS) that test/e2e/chart.sh
	// makes: the admin kubeconfig of target 1 with the address it has on the
	// kind network, which a pod can reach.
	chartTarget1Admin = "target1-admin-internal"
)

// TestE2EChart runs the M1 flows against runtime-manager installed by the
// Helm chart in rm-argocd, with the image, PostgreSQL in the cluster and the
// documented Secret and values. Run it with make e2e-chart: test/e2e/chart.sh
// installs the chart and sets the RM_E2E_* env.
func TestE2EChart(t *testing.T) {
	if os.Getenv("RM_E2E_SERVER") != "chart" {
		t.Skip("RM_E2E_SERVER is not chart: make e2e-chart installs the chart in kind and runs this test")
	}
	env := loadEnv(t)
	ce := map[string]string{}
	for _, k := range []string{"RM_E2E_URL", "RM_E2E_OPS_URL", "RM_E2E_TOKEN", "RM_E2E_DATABASE_URL", "RM_E2E_NAMESPACE", "RM_E2E_RELEASE"} {
		if ce[k] = os.Getenv(k); ce[k] == "" {
			t.Fatalf("%s is not set: run make e2e-chart (test/e2e/chart.sh sets it)", k)
		}
	}
	c := &client{t: t, url: ce["RM_E2E_URL"], token: ce["RM_E2E_TOKEN"]}
	ad := &argo{t: t, url: env["E2E_ARGOCD_URL"], token: env["E2E_ARGOCD_ADMIN_TOKEN"]}
	kArgo := kubeClient(t, env["E2E_ARGOCD_KUBECONFIG"])

	// Review Focus 1: an install that never used the chart before.
	ok := t.Run("TestE2EChartInstall", func(t *testing.T) {
		chartInstalled(t, kArgo, ce)
	})
	// The server runs in rm-argocd, so it reaches ArgoCD by its Service and
	// target 1 by its address on the kind network. The kubeconfig is read
	// through the k8s-secret store in the cluster (no kubeconfig_path).
	ep1 := env["E2E_TARGET1_ENDPOINT"]
	m1 := &m1Flows{c: c, ad: ad, env: env, argoURL: chartArgoCD, targets: []m1Target{
		{name: t1, server: ep1, kube: kubeClient(t, env["E2E_TARGET1_KUBECONFIG"]), spec: target1Spec(ep1, ref(chartTarget1Admin, "kubeconfig"))},
	}}
	ok = ok && t.Run("TestE2EOnboard", func(t *testing.T) { flowOnboard(t, m1) })
	ok = ok && t.Run("TestE2ECapabilities", func(t *testing.T) { flowCapabilities(t, m1) })
	ok = ok && t.Run("TestE2EUpgrade", func(t *testing.T) { flowUpgrade(t, m1) })
	_ = ok && t.Run("TestE2EUninstallAndInstall", func(t *testing.T) { flowUninstallAndInstall(t, m1) })
}

// chartInstalled checks the install chart.sh made: the Deployment has the
// chart's 2 replicas and every pod is Ready and never restarted, /readyz is
// 200, the UI answers on the API port, and every migration ran once.
func chartInstalled(t *testing.T, kube kubernetes.Interface, ce map[string]string) {
	t.Helper()
	ns, sel := ce["RM_E2E_NAMESPACE"], "app.kubernetes.io/name=runtime-manager,app.kubernetes.io/instance="+ce["RM_E2E_RELEASE"]
	deps, err := kube.AppsV1().Deployments(ns).List(bg, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		t.Fatal(err)
	}
	if len(deps.Items) != 1 || deps.Items[0].Spec.Replicas == nil || *deps.Items[0].Spec.Replicas != 2 {
		t.Fatalf("Deployments %q in %s = %d, want 1 with 2 replicas: %v", sel, ns, len(deps.Items), deps.Items)
	}
	pods, err := kube.CoreV1().Pods(ns).List(bg, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		t.Fatal(err)
	}
	if len(pods.Items) != 2 {
		t.Fatalf("pods %q in %s = %d, want 2", sel, ns, len(pods.Items))
	}
	for _, p := range pods.Items {
		ready := false
		for _, cond := range p.Status.Conditions {
			if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
				ready = true
			}
		}
		restarts := int32(0)
		for _, cs := range p.Status.ContainerStatuses {
			restarts += cs.RestartCount
		}
		// A restart would mean a pod failed at start, for example on the
		// migrations the other pod was running.
		if !ready || restarts != 0 {
			t.Fatalf("pod %s: ready %v, restarts %d, want ready with no restart: %v", p.Name, ready, restarts, p.Status)
		}
	}

	r, err := http.Get(ce["RM_E2E_OPS_URL"] + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("/readyz = %d, want 200", r.StatusCode)
	}
	r, err = http.Get(ce["RM_E2E_URL"] + "/")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 || !strings.Contains(r.Header.Get("Content-Type"), "text/html") || !bytes.Contains(page, []byte(`id="root"`)) {
		t.Fatalf("GET / = %d %q, want the built UI: %.300s", r.StatusCode, r.Header.Get("Content-Type"), page)
	}

	files, err := filepath.Glob(filepath.Join("..", "..", "internal", "store", "migrations", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("migration files: %v %v", files, err)
	}
	conn, err := pgx.Connect(bg, ce["RM_E2E_DATABASE_URL"])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(bg)
	var rows, versions int
	if err := conn.QueryRow(bg, `SELECT count(*), count(DISTINCT version) FROM schema_migrations`).Scan(&rows, &versions); err != nil {
		t.Fatal(err)
	}
	if rows != len(files) || versions != len(files) {
		t.Fatalf("schema_migrations has %d rows (%d versions), want %d, one per file in internal/store/migrations", rows, versions, len(files))
	}
}
