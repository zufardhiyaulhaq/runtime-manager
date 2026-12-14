package kubeconfig_test

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/kubeconfig"
)

// canary is in every refused value: no error may show it.
const canary = "CANARY"

// config is a kubeconfig whose current context uses these cluster and user
// fields (YAML flow maps).
func config(cluster, user string) string {
	return `apiVersion: v1
kind: Config
current-context: main
contexts:
- {name: main, context: {cluster: c, user: u}}
clusters:
- {name: c, cluster: ` + cluster + `}
users:
- {name: u, user: ` + user + `}
`
}

const server = `{server: "https://10.0.0.1:6443"}`

func TestRESTConfigRefuses(t *testing.T) {
	file := filepath.Join(t.TempDir(), canary)
	if err := os.WriteFile(file, []byte("content-"+canary), 0o600); err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString([]byte("x"))
	for name, c := range map[string]struct{ in, field string }{
		"exec":          {config(server, `{exec: {apiVersion: client.authentication.k8s.io/v1, command: `+file+`, interactiveMode: Never}}`), "user.exec"},
		"auth-provider": {config(server, `{auth-provider: {name: `+canary+`, config: {a: `+canary+`}}}`), "user.auth-provider"},
		"tokenFile":     {config(server, `{tokenFile: `+file+`}`), "user.tokenFile"},
		// The inline form wins in client-go, but the file form is refused too.
		"tokenFile and token":   {config(server, `{token: t, tokenFile: `+file+`}`), "user.tokenFile"},
		"client-certificate":    {config(server, `{client-certificate: `+file+`, client-key-data: `+b64+`}`), "user.client-certificate"},
		"client-key":            {config(server, `{client-certificate-data: `+b64+`, client-key: `+file+`}`), "user.client-key"},
		"certificate-authority": {config(`{server: "https://10.0.0.1:6443", certificate-authority: `+file+`}`, `{token: t}`), "cluster.certificate-authority"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := kubeconfig.RESTConfig([]byte(c.in))
			var ke *kubeconfig.Error
			if !errors.As(err, &ke) || !strings.HasPrefix(ke.Msg, c.field+" is not allowed") {
				t.Fatalf("err = %v, want one that starts with %q", err, c.field+" is not allowed")
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("the error shows the value: %v", err)
			}
		})
	}
}

// The client puts the server in its errors, so it must hold no secret.
func TestRESTConfigRefusesSecretsInServer(t *testing.T) {
	for in, want := range map[string]string{
		"https://CANARY:CANARY@10.0.0.1:6443": "cluster.server must not hold a user or a password",
		"https://CANARY@10.0.0.1:6443":        "cluster.server must not hold a user or a password",
		"CANARY:CANARY@10.0.0.1:6443":         "cluster.server must not hold a user or a password",
		"https://10.0.0.1:6443?token=CANARY":  "cluster.server must not hold a query or a fragment",
		"https://10.0.0.1:6443#CANARY":        "cluster.server must not hold a query or a fragment",
	} {
		_, err := kubeconfig.RESTConfig([]byte(config(`{server: "`+in+`"}`, `{token: t}`)))
		var ke *kubeconfig.Error
		if !errors.As(err, &ke) || ke.Msg != want {
			t.Errorf("%s: err = %v, want %q", in, err, want)
		}
	}
	for _, in := range []string{"10.0.0.1:6443", "https://[2001:db8::1]:6443", "https://proxy.example.com/k8s/c-1"} {
		if _, err := kubeconfig.RESTConfig([]byte(config(`{server: "`+in+`"}`, `{token: t}`))); err != nil {
			t.Errorf("%s: %v, want it accepted", in, err)
		}
	}
}

// The client sends its token again to wherever a redirect points, so it must not
// follow one.
func TestClientsetFollowsNoRedirect(t *testing.T) {
	var hits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer second.Close()
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, second.URL+r.URL.Path, code)
		}))
		defer first.Close()
		cs, err := kubeconfig.Clientset([]byte(config(`{server: "`+first.URL+`"}`, `{token: t}`)), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cs.CoreV1().Secrets("x").Get(t.Context(), "y", metav1.GetOptions{}); err == nil {
			t.Errorf("%d: get worked", code)
		}
		if _, err := cs.CoreV1().Secrets("x").Create(t.Context(), &corev1.Secret{}, metav1.CreateOptions{}); err == nil {
			t.Errorf("%d: create worked", code)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the second server got %d requests, want none", n)
	}
	if http.DefaultClient.CheckRedirect != nil {
		t.Error("the default client changed")
	}
}

// The audit log of the cluster shows who called: the same name as without our
// own HTTP client.
func TestClientsetSendsUserAgent(t *testing.T) {
	var agent atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent.Store(r.UserAgent())
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	cs, err := kubeconfig.Clientset([]byte(config(`{server: "`+srv.URL+`"}`, `{token: t}`)), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = cs.CoreV1().Secrets("x").Get(t.Context(), "y", metav1.GetOptions{})
	if got := agent.Load(); got != rest.DefaultKubernetesUserAgent() {
		t.Errorf("User-Agent = %v, want %q", got, rest.DefaultKubernetesUserAgent())
	}
}

// A kubeconfig that cannot be used gives a plain error, with nothing of the
// input in it: the input is a secret.
func TestRESTConfigErrorsHoldNoInput(t *testing.T) {
	for name, in := range map[string]string{
		"empty":            "",
		"plain text":       canary,
		"broken yaml":      "apiVersion: v1\n" + canary + ": [",
		"other kind":       "apiVersion: v1\nkind: " + canary + "\n",
		"wrong type":       "apiVersion: v1\nkind: Config\nclusters: " + canary + "\n",
		"bad base64":       config(`{server: "https://10.0.0.1:6443", certificate-authority-data: "`+canary+`!"}`, `{token: t}`),
		"no context":       strings.Replace(config(server, `{token: t}`), "current-context: main", "", 1),
		"unknown context":  strings.Replace(config(server, `{token: t}`), "current-context: main", "current-context: "+canary, 1),
		"unknown cluster":  strings.Replace(config(server, `{token: t}`), "cluster: c,", "cluster: "+canary+",", 1),
		"unknown user":     strings.Replace(config(server, `{token: t}`), "user: u}", "user: "+canary+"}", 1),
		"no server":        config(`{tls-server-name: `+canary+`}`, `{token: t}`),
		"bad server":       config(`{server: "https://`+canary+`:pw@h:port"}`, `{token: t}`),
		"server no scheme": config(`{server: "`+canary+`/path"}`, `{token: t}`),
		"bad proxy":        config(`{server: "https://10.0.0.1:6443", proxy-url: "ftp://`+canary+`:pw@h"}`, `{token: t}`),
		"broken proxy":     config(`{server: "https://10.0.0.1:6443", proxy-url: "http://`+canary+`:p w@h"}`, `{token: t}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := kubeconfig.RESTConfig([]byte(in))
			var ke *kubeconfig.Error
			if !errors.As(err, &ke) {
				t.Fatalf("err = %v, want a *kubeconfig.Error", err)
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("the error shows the input: %v", err)
			}
		})
	}
}

func TestRESTConfigAccepts(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString([]byte("pem"))
	in := config(`{server: "https://10.0.0.1:6443/k8s", certificate-authority-data: `+b64+`, tls-server-name: api.example.com, proxy-url: "http://proxy.example.com:3128"}`,
		`{token: tok, client-certificate-data: `+b64+`, client-key-data: `+b64+`}`)
	// Only the current context counts: the others are not read.
	in = strings.Replace(in, "contexts:\n", "contexts:\n- {name: other, context: {cluster: oc, user: ou}}\n", 1)
	in = strings.Replace(in, "clusters:\n", "clusters:\n- {name: oc, cluster: {server: \"https://10.0.0.2\", certificate-authority: /x}}\n", 1)
	in = strings.Replace(in, "users:\n", "users:\n- {name: ou, user: {exec: {apiVersion: client.authentication.k8s.io/v1, command: x}}}\n", 1)
	cfg, err := kubeconfig.RESTConfig([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "https://10.0.0.1:6443/k8s" || cfg.BearerToken != "tok" || cfg.ServerName != "api.example.com" || cfg.Proxy == nil ||
		string(cfg.CAData) != "pem" || string(cfg.CertData) != "pem" || string(cfg.KeyData) != "pem" {
		t.Errorf("config = %+v", cfg)
	}
	if cfg.ExecProvider != nil || cfg.AuthProvider != nil || cfg.BearerTokenFile != "" || cfg.CAFile != "" || cfg.CertFile != "" || cfg.KeyFile != "" {
		t.Errorf("config reads a file or runs a command: %+v", cfg)
	}

	cfg, err = kubeconfig.RESTConfig([]byte(config(server, `{username: admin, password: pw}`)))
	if err != nil || cfg.Username != "admin" || cfg.Password != "pw" {
		t.Errorf("basic auth: %+v, %v", cfg, err)
	}
}
