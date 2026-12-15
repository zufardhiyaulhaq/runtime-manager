package adaptercheck

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"k8s.io/client-go/rest"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	acchttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/http"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/kubeconfig"
)

func checkAccess(ctx context.Context, c *checker) error {
	p, err := acchttp.New(acchttp.Options{Name: name, URL: c.o.URL, Token: c.o.Token, Client: c.client(acchttp.Timeout)})
	if err != nil {
		return errors.New(c.text(err))
	}
	if c.o.Request == nil {
		return errors.New("access needs --request with a file: the request body for a cluster that the service knows")
	}

	cluster, reasons := accessRequest(c.o.Request)
	if !c.result("request", reasons) {
		c.skip("needs request", "kubeconfig", "not-found")
		return nil
	}

	kc, err := p.AdminKubeconfig(ctx, cluster)
	reasons = c.answer(err, http.MethodPost, "/kubeconfig")
	if len(reasons) == 0 {
		reasons = checkKubeconfig(kc)
	}
	c.result("kubeconfig", reasons)

	var config map[string]any // the contract says that it is an object
	_ = json.Unmarshal(cluster.AccessConfig, &config)
	cluster.Name, cluster.Endpoint.Server = missing, "https://adapter-check.invalid"
	_, err = p.AdminKubeconfig(ctx, cluster)
	if c.status/100 == 2 && len(config) > 0 {
		c.skip("the service answered for an unknown cluster; it may find the kubeconfig by access_config", "not-found")
		return nil
	}
	c.notFound(err, acchttp.ErrNoKubeconfig)
	return nil
}

// accessRequest reads the cluster of a request body, and says where the body
// is not as in the contract.
func accessRequest(body []byte) (adapter.ClusterInfo, []string) {
	if !json.Valid(body) {
		return adapter.ClusterInfo{}, []string{"body: not valid JSON"}
	}
	if err := adaptercontract.ValidateRequest("access", contractCall(http.MethodPost, "/kubeconfig"), body); err != nil {
		return adapter.ClusterInfo{}, clean(err)
	}
	var r struct {
		Cluster struct {
			Name         string            `json:"name"`
			Env          string            `json:"env"`
			Provider     string            `json:"provider"`
			Labels       map[string]string `json:"labels"`
			Endpoint     adapter.Endpoint  `json:"endpoint"`
			AccessConfig json.RawMessage   `json:"access_config"`
		} `json:"cluster"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return adapter.ClusterInfo{}, []string{"body: not valid"} // the error can quote the body
	}
	cl := r.Cluster
	return adapter.ClusterInfo{Name: cl.Name, Env: cl.Env, Provider: cl.Provider, Labels: cl.Labels,
		Endpoint: cl.Endpoint, AccessConfig: cl.AccessConfig}, nil
}

// checkKubeconfig makes a client from kc, as a login does, and drops it. It
// calls no cluster. A kubeconfig with no login gives a client too, so the login
// is checked on its own.
func checkKubeconfig(kc []byte) []string {
	rc, err := kubeconfig.RESTConfig(kc)
	if err != nil {
		var ke *kubeconfig.Error
		if errors.As(err, &ke) {
			return []string{ke.Msg} // it never holds text of the kubeconfig
		}
		return []string{"it cannot be used"}
	}
	if !rest.IsConfigTransportTLS(*rc) {
		return []string{"cluster.server must start with https://, or the login is not sent"} // by client-go
	}
	if rc.BearerToken == "" && (len(rc.CertData) == 0 || len(rc.KeyData) == 0) && (rc.Username == "" || rc.Password == "") {
		return []string{"the user of current-context has no token, client certificate or password"}
	}
	if _, err := kubeconfig.Clientset(kc, acchttp.Timeout); err != nil {
		return []string{"no client can be made from it: check the certificates and the key"}
	}
	return nil
}
