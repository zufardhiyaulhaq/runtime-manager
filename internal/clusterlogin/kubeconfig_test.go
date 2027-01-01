package clusterlogin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// fakeInventories answers every call with kc and err, and saves what it was asked.
type fakeInventories struct {
	kc    string
	err   error
	asked []string
}

func (f *fakeInventories) Kubeconfig(_ context.Context, inventory, cluster string) ([]byte, error) {
	f.asked = append(f.asked, inventory+"/"+cluster)
	if f.err != nil || f.kc == "" {
		return nil, f.err
	}
	return []byte(f.kc), nil
}

// The first source that is there gives the kubeconfig. One that is there and fails
// stops: the next one is not asked.
func TestKubeconfigOrder(t *testing.T) {
	creds := dbCreds(t)
	if err := creds.Put(ctx, "db://k/c1", []byte("from-ref")); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		request, ref, inventory string
		inv                     fakeInventories
		want                    string
		asked                   int
		status                  int
		text                    string
	}{
		"request first":              {request: "from-request", ref: "db://k/c1", inventory: "cmdb", inv: fakeInventories{kc: "from-inv"}, want: "from-request"},
		"then the ref":               {ref: "db://k/c1", inventory: "cmdb", inv: fakeInventories{kc: "from-inv"}, want: "from-ref"},
		"then the inventory":         {inventory: "cmdb", inv: fakeInventories{kc: "from-inv"}, want: "from-inv", asked: 1},
		"a ref that fails stops":     {ref: "db://k/none", inventory: "cmdb", inv: fakeInventories{kc: "from-inv"}, status: 422, text: "db://k/none"},
		"an inventory that is down":  {inventory: "cmdb", inv: fakeInventories{err: errors.New("inventory cmdb: it is down")}, asked: 1, status: 502, text: "admin kubeconfig: inventory cmdb: it is down"},
		"an inventory that is gone":  {inventory: "cmdb", inv: fakeInventories{err: fmt.Errorf("inventory \"cmdb\": %w", clusterlogin.ErrUnknownInventory)}, asked: 1, status: 422, text: "no such inventory"},
		"an inventory with none":     {inventory: "cmdb", asked: 1},
		"builtin asks no inventory":  {inventory: "builtin", inv: fakeInventories{kc: "from-inv"}},
		"no inventory in an old row": {inv: fakeInventories{kc: "from-inv"}},
	} {
		t.Run(name, func(t *testing.T) {
			cl := store.Cluster{Name: "c1", InventorySource: c.inventory, AccessConfig: json.RawMessage(`{}`)}
			if c.ref != "" {
				cl.AccessConfig, _ = json.Marshal(map[string]string{"kubeconfig_ref": c.ref})
			}
			d := clusterlogin.Deps{Creds: creds, Inventory: &c.inv}
			got, err := d.Kubeconfig(ctx, cl, clusterlogin.Input{Kubeconfig: []byte(c.request)})
			var le *clusterlogin.Error
			switch {
			case c.status == 0 && (err != nil || string(got) != c.want):
				t.Errorf("got %q, err %v, want %q", got, err, c.want)
			case c.status != 0 && (strings.Contains(err.Error(), "send ") || !errors.As(err, &le) || le.Status != c.status || !strings.Contains(le.Msg, c.text) || got != nil):
				t.Errorf("got %q, err %v, want %d with %q", got, err, c.status, c.text)
			}
			if len(c.inv.asked) != c.asked || (c.asked == 1 && c.inv.asked[0] != "cmdb/c1") {
				t.Errorf("asked %v, want %d calls", c.inv.asked, c.asked)
			}
		})
	}
}
