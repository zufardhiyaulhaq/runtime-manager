// Package kubeconfig reads kubeconfigs that came from outside: from a request,
// a credential ref or an access provider. A kubeconfig can name files to read
// and commands to run. In the runtime-manager process these would be its own
// files, such as the token of its pod, so only inline data is accepted. Every
// auth strategy that gets a kubeconfig reads it with Clientset or RESTConfig.
package kubeconfig

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Error means the kubeconfig is refused or cannot be used. It names a field,
// and never holds text of the kubeconfig. The API answers 422 for it.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(format string, a ...any) error { return &Error{Msg: fmt.Sprintf(format, a...)} }

// RESTConfig is the client config of the current context of kubeconfig b. Only
// the cluster and the user of that context are looked at. A field that names a
// file or runs a command gives an *Error, as does a kubeconfig that cannot be
// used.
func RESTConfig(b []byte) (*rest.Config, error) {
	// The errors of client-go can hold parts of the input, so none is passed on.
	cfg, err := clientcmd.Load(b)
	if err != nil {
		return nil, fail("it cannot be parsed as a kubeconfig")
	}
	if cfg.CurrentContext == "" {
		return nil, fail("it has no current-context")
	}
	kctx := cfg.Contexts[cfg.CurrentContext]
	if kctx == nil {
		return nil, fail("its current-context is not in contexts")
	}
	cluster, user := cfg.Clusters[kctx.Cluster], cfg.AuthInfos[kctx.AuthInfo]
	if cluster == nil {
		return nil, fail("the cluster of its current context is not in clusters")
	}
	if user == nil {
		return nil, fail("the user of its current context is not in users")
	}
	if err := inlineOnly(cluster, user); err != nil {
		return nil, err
	}
	if cluster.Server == "" {
		return nil, fail("cluster.server is required")
	}
	rc, err := clientcmd.NewDefaultClientConfig(*cfg, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return nil, fail("its current context cannot be used: check cluster.proxy-url, and that the user has one complete login")
	}
	// The client shows the server in its errors.
	u, _, err := rest.DefaultServerUrlFor(rc)
	switch {
	case err != nil:
		return nil, fail("cluster.server is not a valid URL")
	case u.User != nil:
		return nil, fail("cluster.server must not hold a user or a password")
	case strings.ContainsAny(cluster.Server, "?#"):
		return nil, fail("cluster.server must not hold a query or a fragment")
	}
	return rc, nil
}

// Clientset is a client for the current context of kubeconfig b (see
// RESTConfig). timeout bounds each request. It does not follow a redirect: the
// client would send its login to wherever the redirect points.
func Clientset(b []byte, timeout time.Duration) (kubernetes.Interface, error) {
	rc, err := RESTConfig(b)
	if err != nil {
		return nil, err
	}
	rc.Timeout = timeout
	// NewForConfigAndClient does not add it to a client that exists already.
	rc.UserAgent = rest.DefaultKubernetesUserAgent()
	shared, err := rest.HTTPClientFor(rc)
	if err != nil {
		return nil, err
	}
	hc := *shared // it can be http.DefaultClient
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return kubernetes.NewForConfigAndClient(rc, &hc)
}

// inlineOnly refuses every field that makes the client read a file or run a
// command.
func inlineOnly(cluster *clientcmdapi.Cluster, user *clientcmdapi.AuthInfo) error {
	const token = "use a kubeconfig with a token or with client-certificate-data"
	for _, f := range []struct {
		set         bool
		field, hint string
	}{
		{user.Exec != nil, "user.exec", token},
		{user.AuthProvider != nil, "user.auth-provider", token},
		{user.TokenFile != "", "user.tokenFile", "put the token in user.token"},
		{user.ClientCertificate != "", "user.client-certificate", "put the content in user.client-certificate-data"},
		{user.ClientKey != "", "user.client-key", "put the content in user.client-key-data"},
		{cluster.CertificateAuthority != "", "cluster.certificate-authority", "put the content in cluster.certificate-authority-data"},
	} {
		if f.set {
			return fail("%s is not allowed: %s", f.field, f.hint)
		}
	}
	return nil
}
