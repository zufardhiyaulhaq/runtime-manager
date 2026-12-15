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
		reasons = eachCluster(clusters, checkEndpoint)
	}
	if c.result("list", reasons) {
		reasons = nil
		if err := inventory.CheckNames(clusters); err != nil {
			reasons = []string{err.Error()}
		}
		namesOK := c.result("names", reasons)
		c.result("labels", eachCluster(clusters, func(cl adapter.InventoryCluster) error { return validate.Labels(cl.Labels) }))
		switch {
		case !namesOK:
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
func eachCluster(clusters []adapter.InventoryCluster, check func(adapter.InventoryCluster) error) []string {
	var reasons []string
	for _, cl := range clusters {
		if err := check(cl); err != nil {
			reasons = append(reasons, fmt.Sprintf("cluster %.100q: %v", cl.Name, err))
		}
	}
	return reasons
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

// getEach reads each cluster and compares it with its entry in the list.
func (c *checker) getEach(ctx context.Context, inv *invhttp.Inventory, clusters []adapter.InventoryCluster) []string {
	var reasons []string
	for _, want := range clusters {
		got, err := inv.Get(ctx, want.Name)
		bad := c.answer(err, http.MethodGet, "/clusters/x")
		if len(bad) == 0 {
			bad = differences(got, want)
		}
		if len(bad) > 0 {
			reasons = append(reasons, fmt.Sprintf("cluster %.100q: %s", want.Name, strings.Join(bad, ", ")))
		}
	}
	return reasons
}

// differences says how the answer got differs from the entry want of the list.
func differences(got, want adapter.InventoryCluster) []string {
	if got.Name != want.Name {
		return []string{fmt.Sprintf("the answer has the name %.100q", got.Name)}
	}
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
