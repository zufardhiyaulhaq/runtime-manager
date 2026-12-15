package adaptercheck

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/inventory"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	invhttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/inventory/http"
)

// maxGets is how many clusters of the list are read one by one.
const maxGets = 20

func checkInventory(ctx context.Context, c *checker) error {
	inv, err := invhttp.New(invhttp.Options{Name: name, URL: c.o.URL, Token: c.o.Token, Client: c.client(invhttp.Timeout)})
	if err != nil {
		return errors.New(c.text(err))
	}

	clusters, err := inv.List(ctx)
	reasons := c.answer(err, http.MethodGet, "/clusters")
	if len(reasons) == 0 {
		reasons = c.eachCluster(clusters, checkEndpoint)
	}
	if c.result("list", reasons) {
		reasons = c.eachCluster(clusters, checkName)
		// With no name, or one name twice, a cluster cannot be read by its name.
		unique := inventory.CheckNames(clusters)
		if unique != nil {
			reasons = append([]string{unique.Error()}, reasons...)
		}
		c.result("names", reasons)
		c.result("labels", c.eachCluster(clusters, func(cl adapter.InventoryCluster) error { return validate.Labels(cl.Labels) }))
		switch {
		case unique != nil:
			c.skip("needs names", "get")
		case len(clusters) == 0:
			c.skip("the list has no cluster", "get")
		default:
			c.result("get", c.getEach(ctx, inv, clusters[:min(len(clusters), maxGets)]))
		}
	} else {
		c.skip("needs list", "names", "labels", "get")
	}

	_, err = inv.Get(ctx, missing)
	c.notFound(err, adapter.ErrNotFound)
	return nil
}

// eachCluster gives the errors of check, each with the name of its cluster.
func (c *checker) eachCluster(clusters []adapter.InventoryCluster, check func(adapter.InventoryCluster) error) []string {
	var reasons []string
	for _, cl := range clusters {
		if err := check(cl); err != nil {
			reasons = append(reasons, fmt.Sprintf("cluster %s: %v", c.quote(cl.Name, 100), err))
		}
	}
	return reasons
}

// checkName checks the name as an onboarding does. A re-read does not: it
// reads the other clusters of the list.
func checkName(cl adapter.InventoryCluster) error {
	if !validate.DNSLabel(cl.Name) {
		return errors.New("runtime-manager cannot onboard this cluster: a cluster name must be a DNS label")
	}
	return nil
}

// checkEndpoint checks what the schema does not: the URLs and the CA, as an
// onboarding does.
func checkEndpoint(cl adapter.InventoryCluster) error {
	err := validate.Endpoint(clusterlogin.TrimServer(cl.Endpoint.Server), cl.Endpoint.ProxyURL)
	if err == nil {
		_, err = clusterlogin.DecodeCA(cl.Endpoint.CAData)
	}
	if err != nil {
		return fmt.Errorf("endpoint.%w", err)
	}
	return nil
}

// getEach reads each cluster and compares it with its entry in the list. The
// inventory can change in between, so when a cluster differs or is gone, the
// list is read once more and counts in place of the first one.
func (c *checker) getEach(ctx context.Context, inv *invhttp.Inventory, clusters []adapter.InventoryCluster) []string {
	type read struct {
		got     adapter.InventoryCluster
		gone    bool // the answer was 404
		differs bool
		bad     []string
	}
	reads, again := make([]read, len(clusters)), false
	for i, want := range clusters {
		got, err := inv.Get(ctx, want.Name)
		r := read{got: got, gone: errors.Is(err, adapter.ErrNotFound), bad: c.answer(err, http.MethodGet, "/clusters/x")}
		switch {
		case len(r.bad) > 0:
		case got.Name != want.Name:
			r.bad = []string{"the answer has the name " + c.quote(got.Name, 100)}
		default:
			r.bad = differences(got, want)
			r.differs = len(r.bad) > 0
		}
		reads[i], again = r, again || r.gone || r.differs
	}

	if again {
		list, err := inv.List(ctx)
		if len(c.answer(err, http.MethodGet, "/clusters")) == 0 {
			now := map[string]adapter.InventoryCluster{}
			for _, cl := range list {
				now[cl.Name] = cl
			}
			for i, r := range reads {
				want, listed := now[clusters[i].Name]
				switch {
				case !r.gone && !r.differs:
				case !listed:
					reads[i].bad = nil
				case r.differs:
					reads[i].bad = differences(r.got, want)
				}
			}
		}
	}

	var reasons []string
	for i, r := range reads {
		if len(r.bad) > 0 {
			reasons = append(reasons, fmt.Sprintf("cluster %s: %s", c.quote(clusters[i].Name, 100), strings.Join(r.bad, ", ")))
		}
	}
	return reasons
}

// differences says how the answer got differs from the entry want of the list.
func differences(got, want adapter.InventoryCluster) []string {
	var fields []string
	for _, f := range []struct {
		name string
		same bool
	}{
		{"env", got.Env == want.Env},
		{"provider", got.Provider == want.Provider},
		{"labels", maps.Equal(got.Labels, want.Labels)},
		{"endpoint", inventory.SameEndpoint(got.Endpoint, want.Endpoint)},
	} {
		if !f.same {
			fields = append(fields, f.name)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return []string{"not the same as in the list: " + strings.Join(fields, ", ")}
}
