package inventory_test

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/inventory"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

var bg = context.Background()

// fakeInventory is an in-memory inventory. extra items are added to every
// List answer as they are (for empty or repeated names).
type fakeInventory struct {
	mu       sync.Mutex
	name     string
	clusters map[string]adapter.InventoryCluster
	extra    []adapter.InventoryCluster
	err      error
	getName  string
}

func newFake(name string) *fakeInventory {
	return &fakeInventory{name: name, clusters: map[string]adapter.InventoryCluster{}}
}

func (f *fakeInventory) Name() string { return f.name }

func (f *fakeInventory) Get(_ context.Context, name string) (adapter.InventoryCluster, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return adapter.InventoryCluster{}, f.err
	}
	c, ok := f.clusters[name]
	if !ok {
		return adapter.InventoryCluster{}, fmt.Errorf("fake %s: %w", f.name, adapter.ErrNotFound)
	}
	if f.getName != "" {
		c.Name = f.getName
	}
	return c, nil
}

func (f *fakeInventory) List(context.Context) ([]adapter.InventoryCluster, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := []adapter.InventoryCluster{}
	for _, c := range f.clusters {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return append(out, f.extra...), nil
}

func (f *fakeInventory) set(c adapter.InventoryCluster) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clusters[c.Name] = c
}

func (f *fakeInventory) remove(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.clusters, name)
}

func (f *fakeInventory) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

const server1 = "https://10.0.0.10:6443"

// seed adds ArgoCD instance a1 and a cluster owned by source in state, with
// labels {"team": "x"} and endpoint server1.
func seed(t *testing.T, s *store.Store, name, source, state string) {
	t.Helper()
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com') ON CONFLICT DO NOTHING`)
	storetest.Exec(t, s, `INSERT INTO clusters (name, labels, argocd_instance, argocd_endpoint, auth_strategy, inventory_source, state)
		VALUES ($1, '{"team": "x"}', 'a1', $2::jsonb, 'serviceaccount-token', $3, $4)`,
		name, `{"server": "`+server1+`"}`, source, state)
}

// listed is the inventory form of a seeded cluster.
func listed(name string) adapter.InventoryCluster {
	return adapter.InventoryCluster{Name: name, Labels: map[string]string{"team": "x"},
		Endpoint: adapter.Endpoint{Server: server1}}
}

type env struct {
	t   *testing.T
	st  *store.Store
	inv *fakeInventory
	svc *inventory.Service
	now time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st := storetest.New(t)
	inv := newFake("inv1")
	e := &env{t: t, st: st, inv: inv, now: time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)}
	e.svc = &inventory.Service{Store: st, Inventories: map[string]adapter.ClusterInventory{"inv1": inv, "inv2": newFake("inv2")},
		Types: map[string]string{"inv1": "http", "inv2": "http"}, Now: func() time.Time { return e.now }}
	return e
}

func (e *env) cluster(name string) store.Cluster {
	e.t.Helper()
	c, err := e.st.GetCluster(bg, name)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func (e *env) resync(name string) error {
	e.t.Helper()
	e.now = e.now.Add(time.Minute)
	return e.svc.Resync(bg, name)
}

func (e *env) status(name string) store.SyncStatus {
	e.t.Helper()
	list, err := e.st.ListSyncStatus(bg, store.SyncInventory)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, s := range list {
		if s.Name == name {
			return s
		}
	}
	e.t.Fatalf("no sync status for %s", name)
	return store.SyncStatus{}
}

func (e *env) audit(actor string) []store.AuditEntry {
	e.t.Helper()
	rows, _, err := e.st.ListAudit(bg, store.AuditFilter{Actor: actor}, store.Page{})
	if err != nil {
		e.t.Fatal(err)
	}
	return rows
}

func (e *env) events(typ string) int {
	e.t.Helper()
	var n int
	if err := e.st.Pool().QueryRow(bg, `SELECT count(*) FROM events WHERE type = $1`, typ).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// same reports whether 2 rows have the same labels, endpoint, state,
// flags and rv.
func same(a, b store.Cluster) bool {
	return fmt.Sprint(a.Labels, a.Endpoint, a.State, a.InventoryMissing, a.InventoryNote, a.RV) ==
		fmt.Sprint(b.Labels, b.Endpoint, b.State, b.InventoryMissing, b.InventoryNote, b.RV)
}

func TestResyncUpdatesLabels(t *testing.T) {
	e := newEnv(t)
	seed(t, e.st, "c1", "inv1", store.ClusterReady)
	before := e.cluster("c1")

	// Listen as the leader does: a changed row must wake the workers.
	conn, err := pgx.ConnectConfig(bg, e.st.ConnConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(bg)
	if _, err := conn.Exec(bg, `LISTEN runtime_manager`); err != nil {
		t.Fatal(err)
	}

	c := listed("c1")
	c.Labels = map[string]string{"team": "y", "tier": "1"}
	e.inv.set(c)
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	after := e.cluster("c1")
	if after.Labels["team"] != "y" || after.Labels["tier"] != "1" || len(after.Labels) != 2 {
		t.Fatalf("cluster = %+v", after)
	}
	if after.RV != before.RV+1 {
		t.Errorf("rv = %d, want %d", after.RV, before.RV+1)
	}
	if after.InventoryMissing || after.InventoryNote != "" {
		t.Errorf("flags = %v %q", after.InventoryMissing, after.InventoryNote)
	}
	rows := e.audit("inventory:inv1")
	if len(rows) != 1 || rows[0].ObjectKind != "cluster" || rows[0].ObjectKey != "c1" {
		t.Fatalf("audit = %+v", rows)
	}
	wctx, cancel := context.WithTimeout(bg, 5*time.Second)
	defer cancel()
	// The channel is shared by every test schema, so skip payloads of other
	// tests and wait for the "a1" this change sends.
	for {
		n, err := conn.WaitForNotification(wctx)
		if err != nil {
			t.Fatalf("no notification with payload a1: %v", err)
		}
		if n.Payload == "a1" {
			break
		}
	}

	// The same answer again changes nothing.
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	if again := e.cluster("c1"); again.RV != after.RV {
		t.Errorf("rv = %d after an unchanged re-read, want %d", again.RV, after.RV)
	}
	if rows := e.audit("inventory:inv1"); len(rows) != 1 {
		t.Errorf("audit rows = %d after an unchanged re-read, want 1", len(rows))
	}
	st := e.status("inv1")
	if st.Error != "" || st.LastSuccessAt == nil || st.LastAttemptAt == nil || !st.LastSuccessAt.Equal(e.now) {
		t.Errorf("status = %+v", st)
	}
}

func TestResyncEndpointOnlyNotes(t *testing.T) {
	e := newEnv(t)
	seed(t, e.st, "c1", "inv1", store.ClusterReady)
	before := e.cluster("c1")
	c := listed("c1")
	c.Endpoint = adapter.Endpoint{Server: "https://10.0.0.99:6443/", CAData: "Y2E="}
	e.inv.set(c)
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	after := e.cluster("c1")
	want := "inventory reports endpoint https://10.0.0.99:6443; move it with PATCH /v1/clusters/c1/argocd-endpoint"
	if after.InventoryNote != want {
		t.Errorf("note = %q, want %q", after.InventoryNote, want)
	}
	if after.Endpoint != before.Endpoint || after.RV != before.RV {
		t.Errorf("endpoint %+v rv %d, want %+v rv %d", after.Endpoint, after.RV, before.Endpoint, before.RV)
	}
	if rows := e.audit("inventory:inv1"); len(rows) != 0 {
		t.Errorf("audit = %+v, want none", rows)
	}

	// A trailing "/" alone is no difference; the same endpoint clears the note.
	c.Endpoint = adapter.Endpoint{Server: server1 + "/"}
	e.inv.set(c)
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	if n := e.cluster("c1").InventoryNote; n != "" {
		t.Errorf("note = %q after the endpoints match, want empty", n)
	}
}

func TestResyncMissingFlag(t *testing.T) {
	e := newEnv(t)
	seed(t, e.st, "c1", "inv1", store.ClusterReady)
	e.inv.set(listed("other"))
	before := e.cluster("c1")
	for i := 0; i < 2; i++ {
		if err := e.resync("inv1"); err != nil {
			t.Fatal(err)
		}
	}
	got := e.cluster("c1")
	if !got.InventoryMissing {
		t.Fatal("inventory_missing is false for a cluster the list does not have")
	}
	if got.RV != before.RV || got.State != store.ClusterReady || fmt.Sprint(got.Labels) != fmt.Sprint(before.Labels) {
		t.Errorf("cluster changed: %+v", got)
	}
	if n := e.events("cluster.inventory_missing"); n != 1 {
		t.Errorf("cluster.inventory_missing events = %d, want 1", n)
	}

	e.inv.set(listed("c1"))
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	if e.cluster("c1").InventoryMissing {
		t.Error("inventory_missing is still true after the cluster came back")
	}
	if n := e.events("cluster.inventory_missing"); n != 1 {
		t.Errorf("cluster.inventory_missing events = %d, want 1", n)
	}
}

// TestInventoryErrorOrEmptyChangesNothing is Review Focus 3: an inventory
// that is down changes nothing but the status error; one that answers an
// empty list only sets inventory_missing.
func TestInventoryErrorOrEmptyChangesNothing(t *testing.T) {
	e := newEnv(t)
	seed(t, e.st, "c1", "inv1", store.ClusterReady)
	seed(t, e.st, "c2", "inv1", store.ClusterOnboarding)
	e.inv.set(listed("c1"))
	e.inv.set(listed("c2"))
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	good := e.status("inv1")
	c1, c2 := e.cluster("c1"), e.cluster("c2")

	t.Run("down", func(t *testing.T) {
		e.inv.fail(errors.New(`inventory http "inv1": GET https://inv.example.com/clusters answered 503`))
		defer e.inv.fail(nil)
		if err := e.resync("inv1"); err == nil {
			t.Fatal("Resync of a down inventory gave no error")
		}
		if !same(e.cluster("c1"), c1) || !same(e.cluster("c2"), c2) {
			t.Errorf("clusters changed: %+v %+v", e.cluster("c1"), e.cluster("c2"))
		}
		st := e.status("inv1")
		if !strings.Contains(st.Error, "503") || st.LastSuccessAt == nil || !st.LastSuccessAt.Equal(*good.LastSuccessAt) || !st.LastAttemptAt.Equal(e.now) {
			t.Errorf("status = %+v (last good %v)", st, good.LastSuccessAt)
		}
	})

	t.Run("bad list", func(t *testing.T) {
		for name, extra := range map[string][]adapter.InventoryCluster{
			"empty name":     {{Name: "", Endpoint: adapter.Endpoint{Server: server1}}},
			"duplicate name": {listed("c1")},
		} {
			e.inv.mu.Lock()
			e.inv.extra = extra
			e.inv.mu.Unlock()
			// An empty list next to the bad item: a bad answer must not set
			// inventory_missing either.
			e.inv.remove("c2")
			if err := e.resync("inv1"); err == nil {
				t.Errorf("%s: Resync gave no error", name)
			}
			if !same(e.cluster("c1"), c1) || !same(e.cluster("c2"), c2) {
				t.Errorf("%s: clusters changed", name)
			}
			if st := e.status("inv1"); st.Error == "" {
				t.Errorf("%s: status has no error", name)
			}
			e.inv.set(listed("c2"))
		}
		e.inv.mu.Lock()
		e.inv.extra = nil
		e.inv.mu.Unlock()
	})

	t.Run("success clears the error", func(t *testing.T) {
		if err := e.resync("inv1"); err != nil {
			t.Fatal(err)
		}
		if st := e.status("inv1"); st.Error != "" || !st.LastSuccessAt.Equal(e.now) {
			t.Errorf("status = %+v", st)
		}
	})

	t.Run("empty", func(t *testing.T) {
		e.inv.remove("c1")
		e.inv.remove("c2")
		if err := e.resync("inv1"); err != nil {
			t.Fatal(err)
		}
		for _, want := range []store.Cluster{c1, c2} {
			got := e.cluster(want.Name)
			if !got.InventoryMissing {
				t.Errorf("%s: inventory_missing is false", want.Name)
			}
			got.InventoryMissing = false
			if !same(got, want) {
				t.Errorf("%s changed beyond the flag: %+v", want.Name, got)
			}
		}
		if rows := e.audit("inventory:inv1"); len(rows) != 0 {
			t.Errorf("audit = %+v, want none", rows)
		}
	})
}

func TestResyncIgnoresOtherSources(t *testing.T) {
	e := newEnv(t)
	seed(t, e.st, "b1", "builtin", store.ClusterReady)
	seed(t, e.st, "o1", "inv2", store.ClusterReady)
	seed(t, e.st, "off1", "inv1", store.ClusterOffboarding)
	seed(t, e.st, "off2", "inv1", store.ClusterOffboarded)
	before := map[string]store.Cluster{}
	for _, n := range []string{"b1", "o1", "off1", "off2"} {
		before[n] = e.cluster(n)
		c := listed(n)
		c.Labels = map[string]string{"team": "changed"}
		c.Endpoint.Server = "https://10.0.0.77:6443"
		e.inv.set(c)
	}
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	// And a list without them: still nothing (no missing flag).
	for n := range before {
		e.inv.remove(n)
	}
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	for n, want := range before {
		if got := e.cluster(n); !same(got, want) {
			t.Errorf("%s changed: %+v", n, got)
		}
	}
	if rows := e.audit("inventory:inv1"); len(rows) != 0 {
		t.Errorf("audit = %+v, want none", rows)
	}
}

func TestResyncSkipsInvalidItem(t *testing.T) {
	e := newEnv(t)
	seed(t, e.st, "c1", "inv1", store.ClusterReady)
	seed(t, e.st, "c2", "inv1", store.ClusterReady)
	c1 := e.cluster("c1")
	bad := listed("c1")
	bad.Labels = map[string]string{"bad key!": "x"}
	e.inv.set(bad)
	good := listed("c2")
	good.Labels = map[string]string{"team": "y"}
	e.inv.set(good)
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	if got := e.cluster("c1"); !same(got, c1) {
		t.Errorf("c1 changed: %+v", got)
	}
	if got := e.cluster("c2"); got.Labels["team"] != "y" {
		t.Errorf("c2 labels = %v", got.Labels)
	}
	st := e.status("inv1")
	if st.Error != "" || !strings.Contains(st.Errors["c1"], "bad key!") || len(st.Errors) != 1 || st.LastSuccessAt == nil {
		t.Errorf("status = %+v", st)
	}
}

func TestResyncUnknownInventory(t *testing.T) {
	e := newEnv(t)
	if err := e.resync("nope"); !errors.Is(err, inventory.ErrUnknown) {
		t.Fatalf("err = %v, want ErrUnknown", err)
	}
}

func TestLookup(t *testing.T) {
	e := newEnv(t)
	c := listed("c1")
	c.Endpoint.Server = server1 + "/"
	e.inv.set(c)
	got, err := e.svc.Lookup(bg, "inv1", "c1")
	if err != nil || got.Labels["team"] != "x" || got.Endpoint.Server != server1+"/" {
		t.Fatalf("Lookup = %+v, %v", got, err)
	}
	if _, err := e.svc.Lookup(bg, "nope", "c1"); !errors.Is(err, inventory.ErrUnknown) {
		t.Errorf("unknown inventory: %v", err)
	}
	if _, err := e.svc.Lookup(bg, "inv1", "c9"); !errors.Is(err, adapter.ErrNotFound) {
		t.Errorf("unknown cluster: %v", err)
	}
	for name, mutate := range map[string]func(*fakeInventory){
		"other name": func(f *fakeInventory) { f.getName = "c2" },
		"bad label": func(f *fakeInventory) {
			b := listed("c1")
			b.Labels = map[string]string{"x": "bad value!"}
			f.clusters["c1"] = b
		},
		"no server":      func(f *fakeInventory) { b := listed("c1"); b.Endpoint.Server = ""; f.clusters["c1"] = b },
		"inventory down": func(f *fakeInventory) { f.err = errors.New("GET answered 500") },
	} {
		inv := newFake("inv1")
		inv.set(listed("c1"))
		mutate(inv)
		e.svc.Inventories["inv1"] = inv
		_, err := e.svc.Lookup(bg, "inv1", "c1")
		if err == nil || errors.Is(err, adapter.ErrNotFound) || errors.Is(err, inventory.ErrUnknown) || !strings.Contains(err.Error(), "inv1") {
			t.Errorf("%s: err = %v, want a bad-answer error naming inv1", name, err)
		}
	}
}

func TestStatuses(t *testing.T) {
	e := newEnv(t)
	list, err := e.svc.Statuses(bg)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "inv1" || list[0].Type != "http" || list[1].Name != "inv2" ||
		list[0].LastAttemptAt != nil || list[0].Errors == nil {
		t.Fatalf("statuses = %+v", list)
	}
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	list, _ = e.svc.Statuses(bg)
	if list[0].LastSuccessAt == nil || list[1].LastSuccessAt != nil {
		t.Errorf("statuses = %+v", list)
	}
}

// An entry with a password in a URL is refused and reported without the value,
// and the other clusters of the inventory go on.
func TestResyncRefusesBadURLs(t *testing.T) {
	const badProxy, badServer = "http://svc:CANARY@proxy.example.com:3128", "https://svc:CANARY@10.0.0.11:6443"
	e := newEnv(t)
	for _, name := range []string{"c1", "c2", "c3", "c4"} {
		seed(t, e.st, name, "inv1", store.ClusterReady)
		c := listed(name)
		c.Labels = map[string]string{"team": "y"}
		switch name {
		case "c1":
			c.Endpoint.ProxyURL = badProxy
		case "c2":
			c.Endpoint.Server = badServer
		case "c3":
			// An older build stored it: the endpoint does not change, so the
			// other fields still follow the inventory.
			c.Endpoint.ProxyURL = badProxy
			storetest.Exec(t, e.st, `UPDATE clusters SET argocd_endpoint = argocd_endpoint || jsonb_build_object('proxy_url', $1::text) WHERE name = 'c3'`, badProxy)
		}
		e.inv.set(c)
	}
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	for name, team := range map[string]string{"c1": "x", "c2": "x", "c3": "y", "c4": "y"} {
		c := e.cluster(name)
		if c.Labels["team"] != team || c.InventoryNote != "" {
			t.Errorf("%s: labels = %v, note = %q, want team %s and no note", name, c.Labels, c.InventoryNote, team)
		}
	}
	st := e.status("inv1")
	if st.Error != "" || st.LastSuccessAt == nil || len(st.Errors) != 2 ||
		!strings.HasPrefix(st.Errors["c1"], "endpoint.proxy_url must not") || !strings.HasPrefix(st.Errors["c2"], "endpoint.server must not") ||
		strings.Contains(st.Errors["c1"]+st.Errors["c2"], "CANARY") {
		t.Errorf("status = %+v", st)
	}
}

// plain is an inventory that has no kubeconfigs.
type plain struct{ adapter.ClusterInventory }

type withKubeconfigs struct {
	plain
	kc  []byte
	err error
}

func (w withKubeconfigs) Kubeconfig(context.Context, string) ([]byte, error) { return w.kc, w.err }

func TestKubeconfig(t *testing.T) {
	down := errors.New("it is down")
	svc := &inventory.Service{Store: storetest.New(t), Inventories: map[string]adapter.ClusterInventory{
		"plain": plain{}, "has": withKubeconfigs{kc: []byte("kc")}, "down": withKubeconfigs{err: down},
		"none": withKubeconfigs{err: fmt.Errorf("404: %w", adapter.ErrNotFound)},
	}}
	for name, want := range map[string]string{"plain": "", "has": "kc", "none": ""} {
		if kc, err := svc.Kubeconfig(bg, name, "c1"); string(kc) != want || err != nil {
			t.Errorf("%s: %q, %v, want %q", name, kc, err, want)
		}
	}
	if kc, err := svc.Kubeconfig(bg, "unknown", "c1"); kc != nil || !errors.Is(err, inventory.ErrUnknown) {
		t.Errorf("unknown: %q, %v", kc, err)
	}
	if kc, err := svc.Kubeconfig(bg, "down", "c1"); kc != nil || !errors.Is(err, down) || err.Error() != "inventory down: it is down" {
		t.Errorf("down: %q, %v", kc, err)
	}
}
