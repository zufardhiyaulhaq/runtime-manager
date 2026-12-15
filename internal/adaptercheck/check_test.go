package adaptercheck_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercheck"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// service is a fake adapter service. answers maps "<method> <path and query>"
// to an answer. Any other call is answered 404.
type service struct {
	answers map[string]answer
	// handle, when set, answers in place of answers.
	handle http.HandlerFunc

	mu    sync.Mutex
	calls []call
}

type answer struct {
	status int
	body   string
}

type call struct{ line, auth, body string }

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	line := r.Method + " " + r.URL.RequestURI()
	s.mu.Lock()
	s.calls = append(s.calls, call{line, r.Header.Get("Authorization"), string(b)})
	s.mu.Unlock()
	r.Body = io.NopCloser(strings.NewReader(string(b))) // for handle
	if s.handle != nil {
		s.handle(w, r)
		return
	}
	a, ok := s.answers[line]
	if !ok {
		a = answer{404, "not here"}
	}
	w.WriteHeader(a.status)
	_, _ = io.WriteString(w, a.body)
}

// run checks s and gives the output, with the URL of s shown as URL.
func run(t *testing.T, kind string, s *service, o adaptercheck.Options) (out string, failed bool) {
	t.Helper()
	ts := httptest.NewServer(s)
	defer ts.Close()
	o.URL = ts.URL + "/rm/"
	var b strings.Builder
	failed, err := adaptercheck.Run(t.Context(), kind, o, &b)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(b.String(), ts.URL+"/rm", "URL"), failed
}

var kinds = []string{"access", "approval", "catalog", "events", "inventory"}

// options has what each kind needs to run.
func options(token string) adaptercheck.Options {
	return adaptercheck.Options{Token: token, Secret: []byte(secret), Request: []byte(request), CreateTicket: true}
}

// expect compares the whole output, so that a test also sees the other checks.
func expect(t *testing.T, out string, failed bool, want ...string) {
	t.Helper()
	if w := strings.Join(want, "\n") + "\n"; out != w {
		t.Errorf("output:\n%swant:\n%s", out, w)
	}
	if w := strings.Contains("\n"+out, "\nFAIL "); failed != w {
		t.Errorf("failed = %v, want %v", failed, w)
	}
}

const (
	clusterA = `{"name":"a","env":"prod","labels":{"team":"x"},"endpoint":{"server":"https://10.0.0.1:6443","ca_data":"Y2E="}}`
	clusterB = `{"name":"b","endpoint":{"server":"https://10.0.0.2:6443"}}`
)

func inventory(list string, more ...string) *service {
	s := &service{answers: map[string]answer{
		"GET /rm/clusters":   {200, `{"clusters":[` + list + `]}`},
		"GET /rm/clusters/a": {200, clusterA},
		"GET /rm/clusters/b": {200, clusterB},
	}}
	for i := 0; i < len(more); i += 2 {
		s.answers[more[i]] = answer{200, more[i+1]}
	}
	return s
}

func TestInventoryGood(t *testing.T) {
	s := inventory(clusterA + "," + clusterB)
	out, failed := run(t, "inventory", s, adaptercheck.Options{Token: "tok-1"})
	expect(t, out, failed, "PASS list", "PASS names", "PASS labels", "PASS get", "PASS not-found")
	for _, c := range s.calls {
		if c.auth != "Bearer tok-1" {
			t.Errorf("%s: Authorization = %q", c.line, c.auth)
		}
	}
}

// What works with runtime-manager today must not fail.
func TestInventoryTolerant(t *testing.T) {
	for name, s := range map[string]*service{
		"201 with another content type": {handle: func(w http.ResponseWriter, r *http.Request) {
			body := map[string]string{"/rm/clusters": `{"clusters":[` + clusterA + `]}`, "/rm/clusters/a": clusterA}[r.URL.Path]
			w.Header().Set("Content-Type", "text/plain")
			if body == "" {
				w.WriteHeader(404)
				return
			}
			w.WriteHeader(201)
			_, _ = io.WriteString(w, body)
		}},
		"text after the JSON": inventory(clusterA, "GET /rm/clusters", `{"clusters":[`+clusterA+`]} bye`),
		"an endpoint with a slash at the end, null and unknown fields": inventory(clusterA, "GET /rm/clusters/a",
			`{"name":"a","env":"prod","provider":null,"labels":{"team":"x"},"size":3,"endpoint":{"server":"https://10.0.0.1:6443/","ca_data":"Y2E=","proxy_url":null}}`),
	} {
		t.Run(name, func(t *testing.T) {
			out, failed := run(t, "inventory", s, adaptercheck.Options{})
			expect(t, out, failed, "PASS list", "PASS names", "PASS labels", "PASS get", "PASS not-found")
		})
	}
}

// runtime-manager reads the other clusters of such a list, so labels and get
// still run. The name is escaped in the path.
func TestInventoryNameIsNotADNSLabel(t *testing.T) {
	odd := `{"name":"b/c d","endpoint":{"server":"https://10.0.0.2:6443"}}`
	s := inventory(clusterA+","+odd, "GET /rm/clusters/b%2Fc%20d", odd)
	out, failed := run(t, "inventory", s, adaptercheck.Options{})
	expect(t, out, failed, "PASS list",
		`FAIL names: cluster "b/c d": runtime-manager cannot onboard this cluster: a cluster name must be a DNS label`,
		"PASS labels", "PASS get", "PASS not-found")
}

// The list can change while the clusters are read one by one.
func TestInventoryChangesDuringTheCheck(t *testing.T) {
	list := func(clusters ...string) string { return `{"clusters":[` + strings.Join(clusters, ",") + `]}` }
	newA := strings.Replace(clusterA, "prod", "dev", 1)
	differs := []string{"PASS list", "PASS names", "PASS labels", `FAIL get: cluster "a": not the same as in the list: env`, "PASS not-found"}
	good := []string{"PASS list", "PASS names", "PASS labels", "PASS get", "PASS not-found"}
	for name, c := range map[string]struct {
		first, second string
		a             answer // of GET /clusters/a
		lists         int
		want          []string
	}{
		"no change":                 {list(clusterA, clusterB), "", answer{200, clusterA}, 1, good},
		"changed":                   {list(clusterA, clusterB), list(clusterB, newA), answer{200, newA}, 2, good},
		"changed and gone":          {list(clusterA, clusterB), list(clusterB), answer{200, newA}, 2, good},
		"gone":                      {list(clusterA, clusterB), list(clusterB), answer{404, ""}, 2, good},
		"still differs":             {list(clusterA, clusterB), list(clusterA, clusterB), answer{200, newA}, 2, differs},
		"the second list is broken": {list(clusterA, clusterB), `{}`, answer{200, newA}, 2, differs},
		"still in the list": {list(clusterA, clusterB), list(clusterA, clusterB), answer{404, ""}, 2,
			[]string{"PASS list", "PASS names", "PASS labels", `FAIL get: cluster "a": GET URL/clusters/<name> answered 404: not found`, "PASS not-found"}},
		// The server refuses this answer, whatever is in the list.
		"another name and gone": {list(clusterA, clusterB), list(clusterB), answer{200, clusterB}, 1,
			[]string{"PASS list", "PASS names", "PASS labels", `FAIL get: cluster "a": the answer has the name "b"`, "PASS not-found"}},
	} {
		t.Run(name, func(t *testing.T) {
			lists := 0
			s := &service{handle: func(w http.ResponseWriter, r *http.Request) {
				a := answer{404, ""}
				switch r.URL.Path {
				case "/rm/clusters":
					a = answer{200, c.first}
					if lists++; lists > 1 {
						a.body = c.second
					}
				case "/rm/clusters/a":
					a = c.a
				case "/rm/clusters/b":
					a = answer{200, clusterB}
				}
				w.WriteHeader(a.status)
				_, _ = io.WriteString(w, a.body)
			}}
			out, failed := run(t, "inventory", s, adaptercheck.Options{})
			expect(t, out, failed, c.want...)
			if lists != c.lists {
				t.Errorf("the list was read %d times, want %d", lists, c.lists)
			}
		})
	}
}

func TestInventoryEmpty(t *testing.T) {
	out, failed := run(t, "inventory", inventory(""), adaptercheck.Options{})
	expect(t, out, failed, "PASS list", "PASS names", "PASS labels", "SKIP get: the list has no cluster", "PASS not-found")
}

func TestInventoryBad(t *testing.T) {
	listFails := func(reason string) []string {
		return []string{"FAIL list: " + reason, "SKIP names: needs list", "SKIP labels: needs list", "SKIP get: needs list", "PASS not-found"}
	}
	cluster := func(endpoint string) string { return `{"name":"a","endpoint":` + endpoint + `}` }
	badLabel := `{"name":"a","labels":{"Bad Key":"x"},"endpoint":{"server":"https://10.0.0.1:6443"}}`
	get := func(reason string) []string {
		return []string{"PASS list", "PASS names", "PASS labels", "FAIL get: " + reason, "PASS not-found"}
	}
	for name, c := range map[string]struct {
		s    *service
		want []string
	}{
		"no endpoint":    {inventory(clusterB + `,{"name":"a"}`), listFails("/clusters/1/endpoint: required")},
		"no server":      {inventory(cluster(`{}`)), listFails("/clusters/0/endpoint/server: required")},
		"no list":        {inventory("", "GET /rm/clusters", `{}`), listFails("/clusters: required")},
		"not JSON":       {inventory("", "GET /rm/clusters", `<html>`), listFails("GET URL/clusters: the answer is not the expected JSON")},
		"too large":      {inventory("", "GET /rm/clusters", `{"clusters":[], "x":"`+strings.Repeat("x", 8<<20)+`"}`), listFails("GET URL/clusters: the answer is larger than 8 MiB")},
		"2 wrong types":  {inventory(`{"name":"a","env":5,"endpoint":{"server":7}}`), listFails("/clusters/0/endpoint/server: type; /clusters/0/env: type")},
		"server not URL": {inventory(cluster(`{"server":"10.0.0.1"}`)), listFails(`cluster "a": endpoint.server must be an http or https URL with a host`)},
		"password in the server": {inventory(cluster(`{"server":"https://u:CANARY@10.0.0.1"}`)),
			listFails(`cluster "a": endpoint.server must not hold a user or a password: every viewer can read it`)},
		"proxy not URL": {inventory(cluster(`{"server":"https://10.0.0.1","proxy_url":"ftp://10.0.0.9"}`)),
			listFails(`cluster "a": endpoint.proxy_url must be an http, https or socks5 URL with a host`)},
		"CA not base64": {inventory(cluster(`{"server":"https://10.0.0.1","ca_data":"-----BEGIN"}`)), listFails(`cluster "a": endpoint.ca_data is not base64`)},
		"duplicate names": {inventory(clusterA + "," + clusterA), []string{"PASS list",
			`FAIL names: the list has cluster "a" more than once`, "PASS labels", "SKIP get: needs names", "PASS not-found"}},
		"bad label": {inventory(badLabel, "GET /rm/clusters/a", badLabel), []string{"PASS list", "PASS names",
			`FAIL labels: cluster "a": label key "Bad Key" is not valid: name part must consist of alphanumeric characters, '-', '_' or '.', and must start and end with an alphanumeric character (e.g. 'MyName',  or 'my.name',  or '123-abc', regex used for validation is '([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9]')`,
			"PASS get", "PASS not-found"}},
		"get differs": {inventory(clusterA, "GET /rm/clusters/a", `{"name":"a","env":"dev","provider":"p","endpoint":{"server":"https://10.0.0.9:6443"}}`),
			get(`cluster "a": not the same as in the list: env, provider, labels, endpoint`)},
		"get of another cluster": {inventory(clusterA, "GET /rm/clusters/a", clusterB), get(`cluster "a": the answer has the name "b"`)},
		"get breaks the file":    {inventory(clusterA, "GET /rm/clusters/a", `{"name":"a","endpoint":{}}`), get(`cluster "a": /endpoint/server: required`)},
		"get does not know it":   {inventory(`{"name":"z","endpoint":{"server":"https://10.0.0.1"}}`), get(`cluster "z": GET URL/clusters/<name> answered 404: not found`)},
		"unknown name answers 200": {inventory(clusterA, "GET /rm/clusters/adapter-check-missing", clusterA), []string{"PASS list", "PASS names", "PASS labels", "PASS get",
			"FAIL not-found: the service answered 200 for a cluster that it does not know, want 404"}},
	} {
		t.Run(name, func(t *testing.T) {
			out, failed := run(t, "inventory", c.s, adaptercheck.Options{})
			expect(t, out, failed, c.want...)
		})
	}
}

// 20 clusters of the list are read, and the missing one.
func TestInventoryGetsAtMost20(t *testing.T) {
	var list []string
	s := inventory("")
	for i := range 50 {
		c := fmt.Sprintf(`{"name":"c%d","endpoint":{"server":"https://10.0.0.%d"}}`, i, i)
		list = append(list, c)
		s.answers[fmt.Sprintf("GET /rm/clusters/c%d", i)] = answer{200, c}
	}
	s.answers["GET /rm/clusters"] = answer{200, `{"clusters":[` + strings.Join(list, ",") + `]}`}
	out, failed := run(t, "inventory", s, adaptercheck.Options{})
	expect(t, out, failed, "PASS list", "PASS names", "PASS labels", "PASS get", "PASS not-found")
	gets := 0
	for _, c := range s.calls {
		if strings.HasPrefix(c.line, "GET /rm/clusters/c") {
			gets++
		}
	}
	if gets != 20 {
		t.Errorf("%d clusters were read, want 20", gets)
	}
}

// A text of the service cannot forge a line or fill the terminal.
func TestServiceTextIsQuotedAndCut(t *testing.T) {
	name, _ := json.Marshal("a\nPASS names\x1b[2J" + strings.Repeat("x", 5000))
	c := `{"name":` + string(name) + `,"endpoint":{"server":"https://10.0.0.1"}}`
	out, _ := run(t, "inventory", inventory(c+","+c), adaptercheck.Options{})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[1], `FAIL names: the list has cluster "a\nPASS names\x1b[2Jxxx`) ||
		!strings.Contains(lines[1], `x" more than once; cluster "a\nPASS names\x1b[2Jxxx`) ||
		!strings.HasSuffix(lines[1], "a cluster name must be a DNS label") || len(lines[1]) > 1000 {
		t.Errorf("output:\n%.2000s", out)
	}

	var many []string
	for i := range 30 {
		many = append(many, fmt.Sprintf(`{"name":"c%d"}`, i))
	}
	out, _ = run(t, "inventory", inventory(strings.Join(many, ",")), adaptercheck.Options{})
	if line, _, _ := strings.Cut(out, "\n"); strings.Count(line, "required") != 10 || !strings.HasSuffix(line, "; and 20 more") {
		t.Errorf("line: %s", line)
	}
}

const request = `{"cluster":{"name":"a","env":"prod","provider":"","labels":{"team":"x"},"endpoint":{"server":"https://10.0.0.1:6443","ca_data":"Y2E="},"access_config":{"kubeconfig_ref":"db://k/a"}}}`

// kubeconfig is a kubeconfig with these fields of the user (a YAML flow map).
func kubeconfig(user string) string {
	return `apiVersion: v1
kind: Config
current-context: main
contexts:
- {name: main, context: {cluster: c, user: u}}
clusters:
- {name: c, cluster: {server: "https://10.0.0.1:6443"}}
users:
- {name: u, user: ` + user + `}
`
}

func kubeconfigAnswer(kc string) answer {
	return answer{200, `{"kubeconfig":"` + base64.StdEncoding.EncodeToString([]byte(kc)) + `"}`}
}

// access answers a for the cluster of request, and missing for any other.
func access(a, missing answer) *service {
	return &service{handle: func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		out := missing
		if strings.Contains(string(b), `"name":"a"`) {
			out = a
		}
		w.WriteHeader(out.status)
		_, _ = io.WriteString(w, out.body)
	}}
}

func TestAccessGood(t *testing.T) {
	s := access(kubeconfigAnswer(kubeconfig(`{token: t}`)), answer{404, ""})
	out, failed := run(t, "access", s, adaptercheck.Options{Token: "tok-1", Request: []byte(request)})
	expect(t, out, failed, "PASS request", "PASS kubeconfig", "PASS not-found")

	// The calls are the ones of the server.
	missing := strings.NewReplacer(`"name":"a"`, `"name":"adapter-check-missing"`, "https://10.0.0.1:6443", "https://adapter-check.invalid").Replace(request)
	want := []call{{"POST /rm/kubeconfig", "Bearer tok-1", request}, {"POST /rm/kubeconfig", "Bearer tok-1", missing}}
	if len(s.calls) != 2 || s.calls[0] != want[0] || s.calls[1] != want[1] {
		t.Errorf("calls = %q\nwant %q", s.calls, want)
	}
}

// A service can find the kubeconfig by access_config and not look at the name.
func TestAccessFindsByAccessConfig(t *testing.T) {
	for _, status := range []int{200, 201} {
		good := kubeconfigAnswer(kubeconfig(`{username: u, password: p}`))
		good.status = status
		out, failed := run(t, "access", access(good, good), adaptercheck.Options{Request: []byte(request)})
		expect(t, out, failed, "PASS request", "PASS kubeconfig",
			"SKIP not-found: the service answered for an unknown cluster; it may find the kubeconfig by access_config")
	}
}

// A client certificate with its key is a login too.
func TestAccessClientCertificate(t *testing.T) {
	cert, key := clientCertificate(t)
	kc := kubeconfig(`{client-certificate-data: ` + cert + `, client-key-data: ` + key + `}`)
	out, failed := run(t, "access", access(kubeconfigAnswer(kc), answer{404, ""}), adaptercheck.Options{Request: []byte(request)})
	expect(t, out, failed, "PASS request", "PASS kubeconfig", "PASS not-found")
}

// clientCertificate gives a new certificate and its key, as a kubeconfig has
// them.
func clientCertificate(t *testing.T) (cert, key string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	c, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	enc := func(typ string, b []byte) string {
		return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: b}))
	}
	return enc("CERTIFICATE", c), enc("PRIVATE KEY", kb)
}

func TestAccessBad(t *testing.T) {
	good, none := kubeconfigAnswer(kubeconfig(`{token: t}`)), answer{404, ""}
	const noLogin = "the user of current-context has no token, client certificate or password"
	const noTLS = "cluster.server must start with https://, or the login is not sent"
	noConfig := strings.Replace(request, `,"access_config":{"kubeconfig_ref":"db://k/a"}`, "", 1)
	kc := func(reason string) []string {
		return []string{"PASS request", "FAIL kubeconfig: " + reason, "PASS not-found"}
	}
	for name, c := range map[string]struct {
		request string
		s       *service
		want    []string
	}{
		"request without env": {strings.Replace(request, `"env":"prod",`, "", 1), access(good, none),
			[]string{"FAIL request: /cluster/env: required", "SKIP kubeconfig: needs request", "SKIP not-found: needs request"}},
		"request not JSON": {"CANARY", access(good, none),
			[]string{"FAIL request: body: not valid JSON", "SKIP kubeconfig: needs request", "SKIP not-found: needs request"}},
		"request with text at the end": {request + " CANARY", access(good, none),
			[]string{"FAIL request: body: not valid JSON", "SKIP kubeconfig: needs request", "SKIP not-found: needs request"}},
		"a file": {request, access(kubeconfigAnswer(kubeconfig(`{client-certificate: /x}`)), none),
			kc("user.client-certificate is not allowed: put the content in user.client-certificate-data")},
		"not a kubeconfig": {request, access(kubeconfigAnswer("CANARY: ["), none), kc("it cannot be parsed as a kubeconfig")},
		// The server cannot make a client from it, so a PASS would be wrong.
		"a broken certificate": {request, access(kubeconfigAnswer(kubeconfig(`{client-certificate-data: Q0FOQVJZ, client-key-data: Q0FOQVJZ}`)), none),
			kc("no client can be made from it: check the certificates and the key")},
		"not base64": {request, access(answer{200, `{"kubeconfig":"CANARY: x"}`}, none), kc("POST URL/kubeconfig: the kubeconfig is not base64")},
		"empty":      {request, access(answer{200, `{"kubeconfig":""}`}, none), kc("/kubeconfig: minLength")},
		"no field":   {request, access(answer{200, `{"CANARY":"CANARY"}`}, none), kc("/kubeconfig: required")},
		"unknown":    {request, access(none, none), kc("POST URL/kubeconfig answered 404: no kubeconfig for this cluster")},
		"the missing cluster has one": {noConfig, access(good, good), []string{"PASS request", "PASS kubeconfig",
			"FAIL not-found: the service answered 200 for a cluster that it does not know, want 404"}},
		"the missing cluster has one, with an empty access_config": {strings.Replace(request, `{"kubeconfig_ref":"db://k/a"}`, "{}", 1), access(good, good),
			[]string{"PASS request", "PASS kubeconfig", "FAIL not-found: the service answered 200 for a cluster that it does not know, want 404"}},
		"no login":                  {request, access(kubeconfigAnswer(kubeconfig(`{}`)), none), kc(noLogin)},
		"a key with no certificate": {request, access(kubeconfigAnswer(kubeconfig(`{client-key-data: Q0FOQVJZ}`)), none), kc(noLogin)},
		// client-go sends no login to it.
		"a server with http":          {request, access(kubeconfigAnswer(strings.Replace(kubeconfig(`{token: CANARY}`), "https:", "http:", 1)), none), kc(noTLS)},
		"a server with no scheme":     {request, access(kubeconfigAnswer(strings.Replace(kubeconfig(`{token: CANARY}`), "https://", "", 1)), none), kc(noTLS)},
		"a username with no password": {request, access(kubeconfigAnswer(kubeconfig(`{username: CANARY}`)), none), kc(noLogin)},
		"the missing cluster is an error": {request, access(good, answer{500, "CANARY"}), []string{"PASS request", "PASS kubeconfig",
			"FAIL not-found: the service answered 500 for a cluster that it does not know, want 404"}},
	} {
		t.Run(name, func(t *testing.T) {
			out, failed := run(t, "access", c.s, adaptercheck.Options{Request: []byte(c.request)})
			expect(t, out, failed, c.want...)
			if strings.Contains(out, "CANARY") || strings.Contains(out, "Q0FOQVJZ") {
				t.Errorf("the output shows a value: %s", out)
			}
		})
	}
}

// Every text of kubeconfig.Error is shown, so none may hold a value.
func TestAccessShowsNoValueOfAKubeconfig(t *testing.T) {
	base := kubeconfig(`{token: CANARY}`)
	for name, kc := range map[string]string{
		"context":       strings.Replace(base, "current-context: main", "current-context: CANARY", 1),
		"cluster":       strings.Replace(base, "{cluster: c,", "{cluster: CANARY,", 1),
		"user":          strings.Replace(base, "user: u}", "user: CANARY}", 1),
		"server":        strings.Replace(base, "https://10.0.0.1:6443", "https://CANARY:CANARY@10.0.0.1", 1),
		"server query":  strings.Replace(base, "https://10.0.0.1:6443", "https://10.0.0.1?x=CANARY", 1),
		"proxy":         strings.Replace(base, `:6443"`, `:6443", proxy-url: "CANARY://CANARY"`, 1),
		"CA file":       strings.Replace(base, `:6443"`, `:6443", certificate-authority: /CANARY`, 1),
		"CA data":       strings.Replace(base, `:6443"`, `:6443", certificate-authority-data: CANARY`, 1),
		"token file":    kubeconfig(`{tokenFile: /CANARY}`),
		"exec":          kubeconfig(`{exec: {apiVersion: client.authentication.k8s.io/v1, command: CANARY, interactiveMode: Never}}`),
		"auth provider": kubeconfig(`{auth-provider: {name: CANARY}}`),
		"2 logins":      kubeconfig(`{token: CANARY, username: CANARY, password: CANARY}`),
	} {
		t.Run(name, func(t *testing.T) {
			out, failed := run(t, "access", access(kubeconfigAnswer(kc), answer{404, ""}), adaptercheck.Options{Request: []byte(request)})
			if !failed || !strings.Contains(out, "FAIL kubeconfig: ") || strings.Contains(out, "CANARY") {
				t.Errorf("output:\n%s", out)
			}
		})
	}
}

const addon = `{"name":"ingress","target_namespace":"ingress","versions":[{"version":"1.0","artifact":{"repo_url":"https://charts.example.com","chart":"c","target_revision":"1.0"}}],"overlays":[]}`

func catalogBody(rev, addons string) string {
	return `{"revision":"` + rev + `","addons":[` + addons + `]}`
}

func TestCatalogGood(t *testing.T) {
	unchanged := map[string]string{
		"only the revision": `{"revision":"a&b c"}`,
		"ignores since":     catalogBody("a&b c", addon),
	}
	for name, second := range unchanged {
		t.Run(name, func(t *testing.T) {
			s := &service{answers: map[string]answer{
				"GET /rm/catalog":               {200, catalogBody("a&b c", addon)},
				"GET /rm/catalog?since=a%26b+c": {200, second},
			}}
			out, failed := run(t, "catalog", s, adaptercheck.Options{Token: "tok-1"})
			expect(t, out, failed, "PASS fetch", "PASS files", "PASS unchanged")
		})
	}
}

// A catalog that changes between 2 calls is not a mistake.
func TestCatalogChangesDuringTheCheck(t *testing.T) {
	s := &service{answers: map[string]answer{
		"GET /rm/catalog":          {200, catalogBody("r1", addon)},
		"GET /rm/catalog?since=r1": {200, catalogBody("r2", addon)},
		"GET /rm/catalog?since=r2": {200, `{"revision":"r2"}`},
	}}
	out, failed := run(t, "catalog", s, adaptercheck.Options{})
	expect(t, out, failed, "PASS fetch", "PASS files", "PASS unchanged")
}

func TestCatalogBad(t *testing.T) {
	// Each call with since gives the revision of since.
	catalog := func(body string) *service {
		return &service{handle: func(w http.ResponseWriter, r *http.Request) {
			if since := r.URL.Query().Get("since"); since != "" {
				body = `{"revision":"` + since + `"}`
			}
			_, _ = io.WriteString(w, body)
		}}
	}
	fetch := func(reason string) []string {
		return []string{"FAIL fetch: " + reason, "SKIP files: needs fetch", "SKIP unchanged: needs fetch"}
	}
	files := func(reason string) []string { return []string{"PASS fetch", "FAIL files: " + reason, "PASS unchanged"} }
	with := func(old, new string) *service { return catalog(catalogBody("r1", strings.Replace(addon, old, new, 1))) }
	n := 0
	for name, c := range map[string]struct {
		s    *service
		want []string
	}{
		"no revision": {catalog(`{"addons":[` + addon + `]}`), fetch(`GET URL/catalog: the answer has no "revision"`)},
		"no overlays": {with(`,"overlays":[]`, ""), fetch(`GET URL/catalog: addon "ingress": has no "overlays" list; an empty list means none`)},
		"304":         {&service{handle: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(304) }}, fetch("GET URL/catalog: the service answered 304")},

		"unknown field": {with(`"versions"`, `"colour":"CANARY","versions"`),
			files(`addon "ingress", file "addon.yaml": unknown field "colour"; /addons/0: properties`)},
		// The schema lets this one pass, the server does not.
		"unknown field in the artifact": {with(`"chart"`, `"colour":"CANARY","chart"`), files(`addon "ingress", file "versions/1.0.yaml": unknown field "colour"`)},
		"wrong type":                    {with(`"chart":"c"`, `"chart":7`), files(`addon "ingress", file "versions/1.0.yaml": the field "artifact.chart" has a wrong type; /addons/0/versions/0/artifact/chart: type`)},
		"no chart":                      {with(`"chart":"c"`, `"chart":""`), files(`addon "ingress", file "versions/1.0.yaml": version and artifact.repo_url, chart, target_revision are required`)},
		"namespace":                     {with(`"target_namespace":"ingress"`, `"target_namespace":"CANARY_"`), files(`addon "ingress", file "addon.yaml": target_namespace must be a DNS label`)},
		"type":                          {with(`"versions"`, `"type":"CANARY","versions"`), files(`addon "ingress", file "addon.yaml": type must be argocd-helm`)},
		"install_selector":              {with(`"versions"`, `"install_selector":"CANARY in CANARY","versions"`), files(`addon "ingress", file "addon.yaml": install_selector is not a valid label selector`)},
		"values_schema":                 {with(`"artifact"`, `"values_schema":{"type":"CANARY"},"artifact"`), files(`addon "ingress", file "versions/1.0.yaml": values_schema is not a valid JSON Schema`)},
		"default_values": {with(`"artifact"`, `"default_values":{"password":"CANARY"},"values_schema":{"properties":{"password":{"type":"integer","enum":[1]}}},"artifact"`),
			files(`addon "ingress", file "versions/1.0.yaml": default_values do not match values_schema`)},
		"overlay": {with(`"overlays":[]`, `"overlays":[{"name":"o/CANARY"}]`),
			fetch(`GET URL/catalog: addon "ingress": overlay 1 of the list has the "name" "o/CANARY"; it must not hold "/" and must not be "." or ".."`)},
		"overlay name":     {with(`"overlays":[]`, `"overlays":[{"name":"Big"}]`), files(`addon "ingress", file "overlays/Big.yaml": overlay name must be a DNS label`)},
		"overlay selector": {with(`"overlays":[]`, `"overlays":[{"name":"o","selector":"CANARY in CANARY"}]`), files(`addon "ingress", file "overlays/o.yaml": selector is not a valid label selector`)},
		"overlay priority": {with(`"overlays":[]`, `"overlays":[{"name":"o","priority":2147483648}]`),
			files(`addon "ingress", file "overlays/o.yaml": priority must be from -2147483648 to 2147483647; /addons/0/overlays/0/priority: maximum`)},
		"2 defaults": {with(`"versions":[`, `"versions":[{"version":"2.0","status":"default","artifact":{"repo_url":"u","chart":"c","target_revision":"2"}},{"version":"3.0","status":"default","artifact":{"repo_url":"u","chart":"c","target_revision":"3"}},`),
			files(`addon "ingress": more than one default version`)},
		"status": {with(`"artifact"`, `"status":"CANARY","artifact"`), files(`addon "ingress", file "versions/1.0.yaml": status is not valid here; /addons/0/versions/0/status: enum`)},

		"always a new revision": {&service{handle: func(w http.ResponseWriter, _ *http.Request) {
			n++
			_, _ = io.WriteString(w, catalogBody(fmt.Sprintf("r%d", n), addon))
		}}, []string{"PASS fetch", "PASS files", "FAIL unchanged: the service gave a new revision again when it was asked with its newest one"}},
		"since is an error": {&service{answers: map[string]answer{"GET /rm/catalog": {200, catalogBody("r1", addon)}, "GET /rm/catalog?since=r1": {500, ""}}},
			[]string{"PASS fetch", "PASS files", "FAIL unchanged: GET URL/catalog: the service answered 500"}},
	} {
		t.Run(name, func(t *testing.T) {
			out, failed := run(t, "catalog", c.s, adaptercheck.Options{})
			expect(t, out, failed, c.want...)
			if name != "overlay" && strings.Contains(out, "CANARY") {
				t.Errorf("the output shows a value: %s", out)
			}
		})
	}
}

// The limit also holds for the time to read the body.
func TestSlowAnswerFails(t *testing.T) {
	for name, partial := range map[string]string{"no headers": "", "half a body": `{"clusters":[`} {
		t.Run(name, func(t *testing.T) {
			s := &service{handle: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/rm/clusters" {
					w.WriteHeader(404)
					return
				}
				if partial != "" {
					_, _ = io.WriteString(w, partial)
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}}
			start := time.Now()
			out, failed := run(t, "inventory", s, adaptercheck.Options{Client: &http.Client{Timeout: 200 * time.Millisecond}})
			if !failed || !strings.HasPrefix(out, "FAIL list: GET URL/clusters: no full answer in time, the limit is 200ms") {
				t.Errorf("output:\n%s", out)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("it took %s", d)
			}
		})
	}
}

// No check line holds a token, a kubeconfig or the body of an answer, also
// when the service puts them in every place it has.
func TestOutputHoldsNoSecret(t *testing.T) {
	// Longer than the cut of a name, so that a part of it would stay.
	token := "eyJ" + strings.Repeat("tOkEn-5", 30)
	full := kubeconfig(`{token: ` + token + `, client-key-data: "-----BEGIN CERTIFICATE-----"}`)
	quoted, _ := json.Marshal(full)
	tok := `"` + token + `"`
	entry := `{"name":` + tok + `,"env":` + tok + `,"labels":{` + tok + `:` + tok + `},"endpoint":{"server":"https://10.0.0.1"}}`
	var refs atomic.Int64
	fakes := map[string]http.HandlerFunc{
		"a failing status": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500); _, _ = io.WriteString(w, token+full) },
		"not JSON":         func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, full) },
		"every field": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"name":`+tok+`,"env":`+string(quoted)+`,"endpoint":{"server":`+tok+`},"kubeconfig":`+string(quoted)+`,"revision":`+tok+`,"ref":`+tok+`,"state":`+tok+`,"message":`+tok+`,
				"addons":[{"name":`+tok+`,`+tok+`:1,"target_namespace":`+string(quoted)+`}],"clusters":[`+entry+`,`+entry+`]}`)
		},
		"a kubeconfig that is refused": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, kubeconfigAnswer(full).body)
		},
		"a broken addon": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"revision":`+tok+`,"addons":[{"name":`+tok+`,"versions":[],"overlays":[{"name":`+tok+`,`+tok+`:`+string(quoted)+`}]}]}`)
		},
		"a new ref each time": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"ref":"%d-%s","state":"pending"}`, refs.Add(1), token)
		},
		"a bad Location": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "://"+token)
			w.WriteHeader(302)
		},
		"a bad status line": func(w http.ResponseWriter, _ *http.Request) { raw(w, token+"\r\n\r\n") },
		"a bad header":      func(w http.ResponseWriter, _ *http.Request) { raw(w, "HTTP/1.1 200 OK\r\n"+token+"\r\n\r\n") },
	}
	for name, h := range fakes {
		for _, kind := range kinds {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				o := options(token)
				o.Secret = []byte(token)
				out, failed := run(t, kind, &service{handle: h}, o)
				if !failed {
					t.Errorf("no check failed:\n%s", out)
				}
				for _, secret := range []string{token[:12], "tOkEn-5tOkEn", "BEGIN CERTIFICATE", "client-key-data", "token:"} {
					if strings.Contains(out, secret) {
						t.Errorf("the output holds %q:\n%s", secret, out)
					}
				}
			})
		}
	}
}

// raw writes an answer that is not HTTP.
func raw(w http.ResponseWriter, s string) {
	c, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		panic(err)
	}
	_, _ = io.WriteString(c, s)
	_ = c.Close()
}

// The token goes only to the URL that the user gave.
func TestFollowsNoRedirect(t *testing.T) {
	other := &service{}
	ts := httptest.NewServer(other)
	defer ts.Close()
	for _, kind := range kinds {
		s := &service{handle: func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, ts.URL+r.URL.Path, http.StatusTemporaryRedirect)
		}}
		out, failed := run(t, kind, s, options("tok-1"))
		if !failed || !strings.Contains(out, "answered 307") {
			t.Errorf("%s: output:\n%s", kind, out)
		}
	}
	if len(other.calls) != 0 {
		t.Errorf("the other host got %q", other.calls)
	}
}

// A run that cannot start is an error, makes no call and shows no secret.
func TestRunErrors(t *testing.T) {
	s := &service{}
	ts := httptest.NewServer(s)
	defer ts.Close()
	withUser := strings.Replace(ts.URL, "://", "://u:CANARY@", 1)
	for name, c := range map[string]struct {
		kind, want string
		o          adaptercheck.Options
	}{
		"unknown kind":         {"CANARY", "unknown kind, use one of: access, approval, catalog, events, inventory", adaptercheck.Options{URL: ts.URL}},
		"approval without url": {"approval", "url must be an http or https URL with a host", adaptercheck.Options{CreateTicket: true}},
		"events without url":   {"events", "url must be an http or https URL with a host", adaptercheck.Options{Secret: []byte("CANARY")}},
		"no url":               {"inventory", "url must be an http or https URL with a host", adaptercheck.Options{}},
		"access without url":   {"access", "url must be an http or https URL with a host", adaptercheck.Options{Request: []byte(request)}},
		"access without file":  {"access", "access needs --request", adaptercheck.Options{URL: ts.URL}},
		"catalog with user":    {"catalog", "url must not hold a user or password", adaptercheck.Options{URL: withUser}},
		"catalog with query":   {"catalog", "url must not hold a query or a fragment", adaptercheck.Options{URL: ts.URL + "?t=CANARY"}},
		"token with a newline": {"inventory", "the token holds a control character", adaptercheck.Options{URL: ts.URL, Token: "CANARY\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			failed, err := adaptercheck.Run(t.Context(), c.kind, c.o, &out)
			if err == nil || !strings.HasPrefix(err.Error(), c.want) || strings.Contains(err.Error(), "CANARY") {
				t.Errorf("err = %v, want %q", err, c.want)
			}
			if failed || out.Len() != 0 {
				t.Errorf("failed = %v, output %q", failed, out.String())
			}
		})
	}
	if len(s.calls) != 0 {
		t.Errorf("calls = %v", s.calls)
	}
}

// The inventory client takes a URL with a user, so the checker does too. The
// output does not show it.
func TestInventoryURLWithUser(t *testing.T) {
	s := &service{}
	ts := httptest.NewServer(s)
	defer ts.Close()
	var out strings.Builder
	_, err := adaptercheck.Run(t.Context(), "inventory", adaptercheck.Options{URL: strings.Replace(ts.URL, "://", "://u:CANARY@", 1)}, &out)
	if err != nil || strings.Contains(out.String(), "CANARY") || !strings.Contains(out.String(), ts.URL+"/clusters answered 404") {
		t.Errorf("err = %v, output:\n%s", err, out.String())
	}
	if len(s.calls) == 0 || !strings.HasPrefix(s.calls[0].auth, "Basic ") {
		t.Errorf("calls = %v", s.calls)
	}
}

func TestServiceIsDown(t *testing.T) {
	down := httptest.NewServer(nil)
	down.Close()
	untrusted := httptest.NewUnstartedServer(nil)
	untrusted.Config.ErrorLog = log.New(io.Discard, "", 0)
	untrusted.StartTLS()
	defer untrusted.Close()
	for url, want := range map[string]string{
		down.URL:      "connection refused",
		untrusted.URL: "/catalog: the TLS certificate is not accepted: \"",
		strings.Replace(untrusted.URL, "https", "http", 1): "FAIL fetch: ",
	} {
		var out strings.Builder
		failed, err := adaptercheck.Run(t.Context(), "catalog", adaptercheck.Options{URL: url}, &out)
		if err != nil || !failed || !strings.Contains(out.String(), want) {
			t.Errorf("failed = %v, err = %v, output:\n%s", failed, err, out.String())
		}
	}
}

// The examples of the contract files pass the checks.
func TestContractExamplesPass(t *testing.T) {
	examples, err := adaptercontract.Examples("access", "POST", "/kubeconfig", 200)
	if err != nil || len(examples) == 0 {
		t.Fatal(len(examples), err)
	}
	for _, ex := range examples {
		out, failed := run(t, "access", access(answer{200, string(ex)}, answer{404, ""}), adaptercheck.Options{Request: []byte(request)})
		expect(t, out, failed, "PASS request", "PASS kubeconfig", "PASS not-found")
	}

	tickets, err := adaptercontract.Examples("approval", "POST", "/", 200)
	if err != nil || len(tickets) == 0 {
		t.Fatal(len(tickets), err)
	}
	decisions, err := adaptercontract.Examples("approval", "GET", "/{ref}", 200)
	if err != nil || len(decisions) == 0 {
		t.Fatal(len(decisions), err)
	}
	for _, d := range decisions {
		s := &service{handle: func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(map[string][]byte{"POST": tickets[0], "GET": d}[r.Method])
		}}
		out, failed := run(t, "approval", s, adaptercheck.Options{CreateTicket: true})
		expect(t, out, failed, "PASS request", "PASS same-ref", "PASS status", "SKIP decision: --wait not set")
	}
}

// gate is a good approval service. It keeps one ticket for each operation_id,
// and state gives the answer to the nth GET of a ticket, from 1.
func gate(state func(n int) answer) *service {
	var mu sync.Mutex
	tickets, gets := map[string]string{}, 0
	return &service{handle: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		a := answer{404, ""}
		switch {
		case r.Method == "POST" && r.URL.Path == "/rm":
			var in struct {
				ID string `json:"operation_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if tickets[in.ID] == "" {
				tickets[in.ID] = fmt.Sprintf("T/%d", len(tickets)+1)
			}
			a = answer{200, `{"ref":"` + tickets[in.ID] + `"}`}
		case r.Method == "GET" && r.URL.EscapedPath() == "/rm/T%2F1" && len(tickets) == 1:
			gets++
			a = state(gets)
		}
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
	}}
}

// states gives each of these states once, and then the last one again.
func states(list ...string) func(int) answer {
	return func(n int) answer { return answer{200, `{"state":"` + list[min(n, len(list))-1] + `"}`} }
}

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestApprovalNeedsCreateTicket(t *testing.T) {
	s := &service{}
	ts := httptest.NewServer(s)
	defer ts.Close()
	var out strings.Builder
	failed, err := adaptercheck.Run(t.Context(), "approval", adaptercheck.Options{URL: ts.URL}, &out)
	if err == nil || !strings.Contains(err.Error(), "--create-ticket") || failed || out.Len() != 0 {
		t.Errorf("failed = %v, err = %v, output %q", failed, err, out.String())
	}
	if len(s.calls) != 0 {
		t.Errorf("calls = %q", s.calls)
	}
}

func TestApprovalGood(t *testing.T) {
	s := gate(states("pending"))
	out, failed := run(t, "approval", s, adaptercheck.Options{Token: "tok-1", CreateTicket: true})
	expect(t, out, failed, "PASS request", "PASS same-ref", "PASS status", "SKIP decision: --wait not set")

	if len(s.calls) != 3 || s.calls[0].line != "POST /rm" || s.calls[1] != s.calls[0] || s.calls[2].line != "GET /rm/T%2F1" {
		t.Fatalf("calls = %q", s.calls)
	}
	for _, c := range s.calls {
		if c.auth != "Bearer tok-1" {
			t.Errorf("%s: Authorization = %q", c.line, c.auth)
		}
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(s.calls[0].body), &got); err != nil {
		t.Fatal(err)
	}
	id := got["operation_id"]
	if !uuidV4.MatchString(id) {
		t.Errorf("operation_id = %q, want a UUID as the server sends", id)
	}
	if ref := got["approval_ref"]; !strings.HasPrefix(ref, "adapter-check-") || len(ref) < len("adapter-check-")+16 {
		t.Errorf("approval_ref = %q", ref)
	}
	if !strings.Contains(got["summary"], "test") {
		t.Errorf("summary = %q", got["summary"])
	}
	want := map[string]string{"operation_id": id, "kind": "install", "cluster": "adapter-check", "instance": "adapter-check",
		"actor": "adapter-check", "approval_ref": got["approval_ref"], "summary": got["summary"], "callback_url": ""}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v\nwant %v", got, want)
	}

	// The next run opens its own ticket.
	s2 := gate(states("pending"))
	run(t, "approval", s2, adaptercheck.Options{CreateTicket: true})
	if s2.calls[0].body == s.calls[0].body {
		t.Error("2 runs have the same operation_id")
	}
}

// What works with runtime-manager today must not fail.
func TestApprovalTolerant(t *testing.T) {
	s := &service{handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(201)
		_, _ = io.WriteString(w, map[string]string{"POST": `{"ref":"T-1","more":1}`, "GET": `{"state":"approved","message":null,"by":"bob"}`}[r.Method])
	}}
	out, failed := run(t, "approval", s, adaptercheck.Options{CreateTicket: true})
	expect(t, out, failed, "PASS request", "PASS same-ref", "PASS status", "SKIP decision: --wait not set")
}

func TestApprovalNewRefEachTime(t *testing.T) {
	n := 0
	s := &service{handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			_, _ = io.WriteString(w, `{"state":"pending"}`)
			return
		}
		n++
		_, _ = fmt.Fprintf(w, `{"ref":"T-%d\nPASS decision"}`, n)
	}}
	out, failed := run(t, "approval", s, adaptercheck.Options{CreateTicket: true})
	expect(t, out, failed, "PASS request",
		`FAIL same-ref: the same request got another ref: first "T-1\nPASS decision", then "T-2\nPASS decision"`,
		"PASS status", "SKIP decision: --wait not set")
}

func TestApprovalBad(t *testing.T) {
	// post answers the nth POST, from 1.
	fake := func(post func(n int) answer, get answer) *service {
		n := 0
		return &service{handle: func(w http.ResponseWriter, r *http.Request) {
			a := get
			if r.Method == "POST" {
				n++
				a = post(n)
			}
			w.WriteHeader(a.status)
			_, _ = io.WriteString(w, a.body)
		}}
	}
	always := func(a answer) func(int) answer { return func(int) answer { return a } }
	good, pending := answer{200, `{"ref":"T-1"}`}, answer{200, `{"state":"pending"}`}
	request := func(reason string) []string {
		return []string{"FAIL request: " + reason, "SKIP same-ref: needs request", "SKIP status: needs request", "SKIP decision: needs request"}
	}
	status := func(reason string) []string {
		return []string{"PASS request", "PASS same-ref", "FAIL status: " + reason, "SKIP decision: needs status"}
	}
	for name, c := range map[string]struct {
		s     *service
		want  []string
		calls int
	}{
		"request is an error": {fake(always(answer{500, "CANARY"}), pending), request("POST URL answered 500"), 1},
		"request not JSON":    {fake(always(answer{200, "<CANARY>"}), pending), request("POST URL: the answer is not valid JSON"), 1},
		// The gate reads the whole answer as one JSON value.
		"text after the JSON": {fake(always(answer{200, `{"ref":"T-1"} CANARY`}), pending), request("POST URL: the answer is not valid JSON"), 1},
		"request no body":     {fake(always(answer{204, ""}), pending), request("POST URL: the answer is not valid JSON"), 1},
		"too large":           {fake(always(answer{200, `{"ref":"T-1","x":"` + strings.Repeat("x", 1<<20) + `"}`}), pending), request("POST URL: the answer is larger than 1 MiB"), 1},
		"no ref":              {fake(always(answer{200, `{"CANARY":"CANARY"}`}), pending), request("/ref: required"), 1},
		"empty ref":           {fake(always(answer{200, `{"ref":""}`}), pending), request("/ref: minLength"), 1},
		"ref is a number":     {fake(always(answer{200, `{"ref":7}`}), pending), request("/ref: type"), 1},
		"ref with a NUL":      {fake(always(answer{200, `{"ref":"CANARY\u0000"}`}), pending), request("/ref: it holds a NUL character, which runtime-manager cannot store"), 1},
		"the second request is an error": {fake(func(n int) answer {
			if n > 1 {
				return answer{409, "CANARY"}
			}
			return good
		}, pending), []string{"PASS request", "FAIL same-ref: POST URL answered 409", "PASS status", "SKIP decision: --wait not set"}, 3},
		"status is an error":   {fake(always(good), answer{404, "CANARY"}), status("GET URL/<ref> answered 404"), 3},
		"unknown state":        {fake(always(good), answer{200, `{"state":"CANARY"}`}), status("/state: enum"), 3},
		"no state":             {fake(always(good), answer{200, `{}`}), status("/state: required"), 3},
		"message is an object": {fake(always(good), answer{200, `{"state":"pending","message":{"CANARY":1}}`}), status("/message: type"), 3},
		"message with a NUL": {fake(always(good), answer{200, `{"state":"rejected","message":"CANARY\u0000"}`}),
			status("/message: it holds a NUL character, which runtime-manager cannot store"), 3},
		"a redirect": {&service{handle: func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/CANARY", 302) }},
			request("POST URL answered 302, a redirect: the service must answer itself, or the token and the ticket go to another address"), 1},
		"a closed connection": {&service{handle: func(w http.ResponseWriter, r *http.Request) { raw(w, "") }},
			request("POST URL: the connection closed before the end of the answer"), 1},
	} {
		t.Run(name, func(t *testing.T) {
			out, failed := run(t, "approval", c.s, adaptercheck.Options{CreateTicket: true})
			expect(t, out, failed, c.want...)
			if strings.Contains(out, "CANARY") {
				t.Errorf("the output shows a value: %s", out)
			}
			if len(c.s.calls) != c.calls {
				t.Errorf("%d calls, want %d", len(c.s.calls), c.calls)
			}
		})
	}
}

func TestApprovalWait(t *testing.T) {
	adaptercheck.SetPollInterval(t, 10*time.Millisecond)
	down := func(n int, at ...int) bool {
		for _, i := range at {
			if i == n {
				return true
			}
		}
		return false
	}
	for name, c := range map[string]struct {
		wait  time.Duration
		state func(n int) answer
		gets  int // 0 means that it depends on the time
		want  string
	}{
		"approved after 2 polls": {time.Minute, states("pending", "pending", "approved"), 4, "PASS decision"},
		"rejected":               {time.Minute, states("pending", "rejected"), 3, "PASS decision"},
		"decided already":        {time.Minute, states("approved"), 2, "PASS decision"},
		// The server asks again after a failure, so one is no mistake.
		"an error in between": {time.Minute, func(n int) answer {
			if down(n, 2) {
				return answer{503, "CANARY"}
			}
			return states("pending", "pending", "approved")(n)
		}, 4, "PASS decision"},
		"stays pending": {50 * time.Millisecond, states("pending"), 0, "FAIL decision: no decision within 50ms"},
		"errors until the end": {50 * time.Millisecond, func(n int) answer {
			if n > 1 {
				return answer{503, "CANARY"}
			}
			return states("pending")(n)
		}, 0, "FAIL decision: no decision within 50ms; the last call: GET URL/<ref> answered 503"},
		"back to pending": {time.Minute, states("pending", "approved", "pending"), 3,
			"FAIL decision: the state was approved, and the next call gave pending: a decision must stay"},
		"another decision": {time.Minute, states("rejected", "approved"), 2,
			"FAIL decision: the state was rejected, and the next call gave approved: a decision must stay"},
		"gone after the decision": {time.Minute, func(n int) answer {
			if n > 1 {
				return answer{404, "CANARY"}
			}
			return states("approved")(n)
		}, 2, "FAIL decision: after the decision: GET URL/<ref> answered 404"},
	} {
		t.Run(name, func(t *testing.T) {
			s := gate(c.state)
			out, failed := run(t, "approval", s, adaptercheck.Options{CreateTicket: true, Wait: c.wait})
			expect(t, out, failed, "PASS request", "PASS same-ref", "PASS status", c.want)
			if gets := len(s.calls) - 2; c.gets != 0 && gets != c.gets {
				t.Errorf("%d GET calls, want %d", gets, c.gets)
			}
		})
	}
}

// A cancelled run does not wait for the next poll.
func TestApprovalWaitIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := gate(func(int) answer {
		time.AfterFunc(50*time.Millisecond, cancel)
		return states("pending")(1)
	})
	ts := httptest.NewServer(s)
	defer ts.Close()
	start := time.Now()
	var out strings.Builder
	failed, err := adaptercheck.Run(ctx, "approval", adaptercheck.Options{URL: ts.URL + "/rm", CreateTicket: true, Wait: time.Hour}, &out)
	if err != nil || !failed || !strings.HasSuffix(out.String(), "FAIL decision: the run was stopped before a decision\n") {
		t.Errorf("failed = %v, err = %v, output:\n%s", failed, err, out.String())
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("it took %s", d)
	}
}

// The service knows the secret of the callback, and can send it back in a ref.
func TestApprovalShowsNoSecretOfTheService(t *testing.T) {
	n := 0
	s := &service{handle: func(w http.ResponseWriter, _ *http.Request) {
		n++
		_, _ = fmt.Fprintf(w, `{"ref":"%d %s","state":"pending"}`, n, secret)
	}}
	out, failed := run(t, "approval", s, adaptercheck.Options{Secret: []byte(secret), CreateTicket: true})
	expect(t, out, failed, "PASS request", `FAIL same-ref: the same request got another ref: first "1 ***", then "2 ***"`,
		"PASS status", "SKIP decision: --wait not set")
}

// A long name is cut. No part of a token may stay when the cut goes through it.
func TestOutputHoldsNoPartOfACutToken(t *testing.T) {
	for what, token := range map[string]string{"long": "tOkEn-0123456789-abcdef", "short": "tOkEn",
		// The last letter is also the first one.
		"same ends": "s3cr3ts", "same ends 2": "hunter2h"} {
		for pad := 100 - len(token); pad <= 100; pad++ {
			name := strings.Repeat("x", pad) + token
			n := 0
			for kind, body := range map[string]string{
				"approval":  `{"ref":"%d` + name[1:] + `","state":"pending"}`,
				"inventory": `{"clusters":[{"name":"` + name + `","endpoint":{"server":"https://10.0.0.1"}}]}`,
				"catalog":   `{"revision":"r","addons":[{"name":"` + name + `","versions":[]}]}`,
				"files":     catalogBody("r", strings.Replace(addon, `"name":"ingress"`, `"more":1,"name":"`+name+`"`, 1)),
			} {
				s := &service{handle: func(w http.ResponseWriter, _ *http.Request) {
					n++
					_, _ = io.WriteString(w, strings.Replace(body, "%d", strconv.Itoa(n%10), 1))
				}}
				if kind == "files" {
					kind = "catalog"
				}
				out, failed := run(t, kind, s, options(token))
				if !failed || !strings.Contains(out, "xxxx") || strings.Contains(out, "x"+token[:1]) {
					t.Errorf("%s token, %s, %d characters before it:\n%s", what, kind, pad, out)
				}
			}
		}
	}
}

// The gate takes a URL with a user and a query, so the checker does too. The
// output does not show them.
func TestApprovalShowsNoSecretOfTheURL(t *testing.T) {
	s := &service{}
	ts := httptest.NewServer(s)
	defer ts.Close()
	for _, url := range []string{ts.URL, "http://127.0.0.1:1"} {
		var out strings.Builder
		_, err := adaptercheck.Run(t.Context(), "approval", adaptercheck.Options{
			URL: strings.Replace(url, "://", "://u:CANARY@", 1) + "/a?t=CANARY", CreateTicket: true}, &out)
		if err != nil || strings.Contains(out.String(), "CANARY") || !strings.Contains(out.String(), "FAIL request: POST "+url+"/a") {
			t.Errorf("err = %v, output:\n%s", err, out.String())
		}
	}
}

const secret = "s3cret-of-the-sink"

// event is a call that a receiver got.
type event struct {
	header http.Header
	body   string
}

// signed says whether the signature of e is right for the secret.
func (e event) signed() bool {
	m := hmac.New(sha256.New, []byte(secret))
	_, _ = io.WriteString(m, e.header.Get("X-Event-Timestamp")+"."+e.body)
	return e.header.Get("X-Event-Signature") == "sha256="+hex.EncodeToString(m.Sum(nil))
}

// age is how old the timestamp of e is.
func (e event) age() time.Duration {
	n, _ := strconv.ParseInt(e.header.Get("X-Event-Timestamp"), 10, 64)
	return time.Since(time.Unix(n, 0))
}

// receiver answers the nth event, from 1, with the status of handle. 0 closes
// the connection.
func receiver(handle func(n int, e event) int) (*service, *[]event) {
	var got []event
	return &service{handle: func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		e := event{r.Header.Clone(), string(b)}
		got = append(got, e)
		status := handle(len(got), e)
		if status == 0 {
			raw(w, "")
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "CANARY")
	}}, &got
}

// checked is a good receiver.
func checked(_ int, e event) int {
	if !e.signed() || e.age().Abs() > 5*time.Minute {
		return 401
	}
	return 202
}

func TestEventsNeedSecret(t *testing.T) {
	var out strings.Builder
	failed, err := adaptercheck.Run(t.Context(), "events", adaptercheck.Options{URL: "http://127.0.0.1:1"}, &out)
	if err == nil || !strings.Contains(err.Error(), "--secret-env") || failed || out.Len() != 0 {
		t.Errorf("failed = %v, err = %v, output %q", failed, err, out.String())
	}
}

func TestEventsGood(t *testing.T) {
	s, got := receiver(checked)
	out, failed := run(t, "events", s, adaptercheck.Options{Secret: []byte(secret), Token: "tok-1"})
	expect(t, out, failed, "PASS signed", "PASS repeat", "PASS bad-signature", "PASS old-timestamp")
	if len(*got) != 4 {
		t.Fatalf("%d events, want 4", len(*got))
	}
	ids := map[string]bool{}
	for i, e := range *got {
		if s.calls[i].line != "POST /rm" || s.calls[i].auth != "" {
			t.Errorf("event %d: %q", i, s.calls[i])
		}
		r := httptest.NewRequest("POST", "/", nil)
		r.Header = e.header
		if err := adaptercontract.ValidateRequest("events", r, []byte(e.body)); err != nil {
			t.Errorf("event %d: %s", i, adaptercontract.Clean(err))
		}
		var ev adapter.Event
		if err := json.Unmarshal([]byte(e.body), &ev); err != nil {
			t.Fatal(err)
		}
		if err := adaptercontract.ValidateEvent(ev); err != nil {
			t.Errorf("event %d: %s", i, adaptercontract.Clean(err))
		}
		if ev.Type != "adapter.check" || e.header.Get("X-Event-Type") != ev.Type || e.header.Get("X-Event-Id") != ev.ID ||
			!uuidV4.MatchString(ev.ID) || ev.Subject != (adapter.EventSubject{Kind: "adapter_check", Key: "adapter-check"}) ||
			string(ev.Data) != `{"message":"test event from runtime-manager adapter-check"}` || time.Since(ev.Time).Abs() > time.Minute {
			t.Errorf("event %d: %v %s", i, e.header, e.body)
		}
		ids[ev.ID] = true
	}
	e := *got
	if e[1].body != e[0].body || len(ids) != 3 {
		t.Errorf("repeat must send the event of signed, the others their own: %v", ids)
	}
	if e[2].signed() || e[2].age() > time.Minute {
		t.Error("bad-signature must have only a bad signature")
	}
	if age := e[3].age(); !e[3].signed() || age < 9*time.Minute || age > 11*time.Minute {
		t.Errorf("old-timestamp: signed = %v, age = %s", e[3].signed(), age)
	}
}

// runtime-manager signs a repeated event with a new timestamp, so a receiver
// may refuse a signature that it has seen.
func TestEventsRepeatHasANewSignature(t *testing.T) {
	seen := map[string]bool{}
	s, _ := receiver(func(n int, e event) int {
		sig := e.header.Get("X-Event-Signature")
		if seen[sig] {
			return 401
		}
		seen[sig] = true
		return checked(n, e)
	})
	out, failed := run(t, "events", s, adaptercheck.Options{Secret: []byte(secret)})
	expect(t, out, failed, "PASS signed", "PASS repeat", "PASS bad-signature", "PASS old-timestamp")
}

const (
	takesBadSignature = "FAIL bad-signature: the service answered 200 to an event with a bad signature, so anybody can send it events"
	takesOldTimestamp = "FAIL old-timestamp: the service answered 200 to an event with a timestamp of 10 minutes ago, so an old call can be sent again"
)

func TestEventsTakesBadSignature(t *testing.T) {
	s, _ := receiver(func(_ int, e event) int {
		if e.age() > 5*time.Minute {
			return 400
		}
		return 200
	})
	out, failed := run(t, "events", s, adaptercheck.Options{Secret: []byte(secret)})
	expect(t, out, failed, "PASS signed", "PASS repeat", takesBadSignature, "PASS old-timestamp")
}

func TestEventsTakesOldTimestamp(t *testing.T) {
	s, _ := receiver(func(_ int, e event) int {
		if !e.signed() {
			return 400
		}
		return 200
	})
	out, failed := run(t, "events", s, adaptercheck.Options{Secret: []byte(secret)})
	expect(t, out, failed, "PASS signed", "PASS repeat", "PASS bad-signature", takesOldTimestamp)

	s, _ = receiver(func(int, event) int { return 200 })
	out, failed = run(t, "events", s, adaptercheck.Options{Secret: []byte(secret)})
	expect(t, out, failed, "PASS signed", "PASS repeat", takesBadSignature, takesOldTimestamp)
}

func TestEventsBad(t *testing.T) {
	down := func(reason string) []string {
		return []string{"FAIL signed: " + reason, "SKIP repeat: needs signed", "SKIP bad-signature: needs signed", "SKIP old-timestamp: needs signed"}
	}
	const closed = "POST URL: the connection closed before the end of the answer"
	for name, c := range map[string]struct {
		handle func(n int, e event) int
		want   []string
		events int
	}{
		// It refuses all events, also the bad ones. That is no PASS.
		"always an error": {func(int, event) int { return 500 }, down("POST URL answered 500"), 1},
		"always closes":   {func(int, event) int { return 0 }, down(closed), 1},
		"refuses a repeated event": {func(n int, e event) int { return map[bool]int{true: 409, false: checked(n, e)}[n == 2] },
			[]string{"PASS signed", "FAIL repeat: POST URL answered 409", "PASS bad-signature", "PASS old-timestamp"}, 4},
		"closes in place of a refusal": {func(n int, e event) int { return checked(n, e) % 401 },
			[]string{"PASS signed", "PASS repeat",
				"FAIL bad-signature: the service must answer with an error status, such as 401: " + closed,
				"FAIL old-timestamp: the service must answer with an error status, such as 401: " + closed}, 4},
	} {
		t.Run(name, func(t *testing.T) {
			s, got := receiver(c.handle)
			out, failed := run(t, "events", s, adaptercheck.Options{Secret: []byte(secret)})
			expect(t, out, failed, c.want...)
			if len(*got) != c.events {
				t.Errorf("%d events, want %d", len(*got), c.events)
			}
		})
	}
}
