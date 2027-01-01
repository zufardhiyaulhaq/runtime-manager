package inventory_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/inventory"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/db"
)

// cmdb is an http inventory. It counts the calls for a kubeconfig.
type cmdb struct {
	*httptest.Server
	mu       sync.Mutex
	clusters []map[string]any
	code     int
	during   func() // runs once, while a call waits for its answer
	auth     []string
	asked    int
}

func item(name, team string) map[string]any {
	return map[string]any{"name": name, "labels": map[string]string{"team": team}, "has_kubeconfig": true, "endpoint": map[string]string{"server": server1}}
}

func newCMDB(t *testing.T, clusters ...map[string]any) *cmdb {
	t.Helper()
	c := &cmdb{clusters: clusters, code: 200}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		during, code := c.during, c.code
		c.during = nil
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		var body any = map[string]any{"clusters": c.clusters}
		if strings.HasSuffix(r.URL.Path, "/kubeconfig") {
			c.asked++
			body = map[string][]byte{"kubeconfig": []byte("kc")}
		}
		raw, _ := json.Marshal(body)
		c.mu.Unlock()
		if during != nil {
			during()
		}
		w.WriteHeader(code)
		_, _ = w.Write(raw)
	}))
	t.Cleanup(c.Close)
	return c
}

func (e *env) add(i store.Inventory) store.Inventory {
	e.t.Helper()
	if i.IntervalSeconds == 0 {
		i.IntervalSeconds = 3600
	}
	if err := e.st.InTx(bg, func(tx *store.Tx) (err error) { i, err = tx.CreateInventory(i); return err }); err != nil {
		e.t.Fatal(err)
	}
	return i
}

func (e *env) drop(i store.Inventory) {
	e.t.Helper()
	if err := e.st.InTx(bg, func(tx *store.Tx) error {
		if err := tx.DeleteInventory(i.Name, i.RV); err != nil {
			return err
		}
		_, _, err := tx.ReleaseInventoryClusters(i.Name)
		return err
	}); err != nil {
		e.t.Error(err)
	}
}

func TestStoredInventory(t *testing.T) {
	e := newEnv(t)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	creds, err := db.New(e.st.Pool(), key)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Creds = creds
	if err := creds.Put(bg, "db://ref", []byte("t0ken")); err != nil {
		t.Fatal(err)
	}
	srv := newCMDB(t, item("c1", "y"))
	seed(t, e.st, "c1", "cmdb", store.ClusterReady)
	e.add(store.Inventory{Name: "cmdb", URL: srv.URL, TokenRef: "db://ref"})
	if err := e.resync("cmdb"); err != nil {
		t.Fatal(err)
	}
	if c := e.cluster("c1"); c.Labels["team"] != "y" {
		t.Errorf("labels = %v", c.Labels)
	}
	if kc, err := e.svc.Kubeconfig(bg, "cmdb", "c1"); err != nil || string(kc) != "kc" {
		t.Errorf("kubeconfig = %q, %v", kc, err)
	}
	for _, a := range srv.auth {
		if a != "Bearer t0ken" {
			t.Error("a call had not the token")
		}
	}
	// A token that cannot be read is an error, and the service is not called.
	e.add(store.Inventory{Name: "broken", URL: srv.URL, TokenRef: "db://gone"})
	n := len(srv.auth)
	if err := e.resync("broken"); err == nil || !strings.Contains(e.status("broken").Error, "cannot read the stored token") {
		t.Errorf("resync = %v, status %q", err, e.status("broken").Error)
	}
	if _, err := e.svc.Kubeconfig(bg, "broken", "c1"); err == nil {
		t.Error("a kubeconfig came with no token")
	}
	if len(srv.auth) != n {
		t.Error("the service was called without its token")
	}
}

// A failed lookup is never "no such inventory": an onboarding would say 422, and an
// offboard would leave the ServiceAccount.
func TestStoredInventoryLookupFails(t *testing.T) {
	e := newEnv(t)
	storetest.Exec(t, e.st, `ALTER TABLE inventories RENAME TO away`)
	if _, err := e.svc.Lookup(bg, "cmdb", "c1"); err == nil || errors.Is(err, inventory.ErrUnknown) {
		t.Errorf("Lookup = %v, want the database error", err)
	}
	if _, err := e.svc.Kubeconfig(bg, "cmdb", "c1"); err == nil {
		t.Error("Kubeconfig hid the database error")
	}
	if _, err := e.svc.Statuses(bg); err == nil {
		t.Error("Statuses hid the database error")
	}
	if _, err := e.svc.Loops(bg); err == nil {
		t.Error("Loops hid the database error")
	}
}

// What a re-read got from an inventory that changed or went away in between is not
// written.
func TestLateResyncWritesNothing(t *testing.T) {
	for name, change := range map[string]func(*env, store.Inventory){
		"edit": func(e *env, i store.Inventory) {
			if err := e.st.InTx(bg, func(tx *store.Tx) error { _, err := tx.UpdateInventory(i, i.RV); return err }); err != nil {
				e.t.Error(err)
			}
		},
		"delete": func(e *env, i store.Inventory) { e.drop(i) },
		"delete and make again": func(e *env, i store.Inventory) {
			e.drop(i)
			e.add(store.Inventory{Name: i.Name, URL: "https://other.example.com"})
		},
	} {
		for _, code := range []int{200, 500} {
			t.Run(fmt.Sprintf("%s, answer %d", name, code), func(t *testing.T) {
				e := newEnv(t)
				srv := newCMDB(t, item("c1", "late"))
				srv.code = code
				seed(t, e.st, "c1", "cmdb", store.ClusterReady)
				seed(t, e.st, "c2", "cmdb", store.ClusterReady) // not in the list
				i := e.add(store.Inventory{Name: "cmdb", URL: srv.URL})
				srv.during = func() { change(e, i) }
				if err := e.resync("cmdb"); err != nil && code == 200 {
					t.Errorf("resync = %v, want no error: the inventory did not fail", err)
				}
				if c := e.cluster("c1"); c.Labels["team"] != "x" {
					t.Errorf("labels = %v, want the old ones", c.Labels)
				}
				if e.cluster("c2").InventoryMissing {
					t.Error("c2 is marked missing")
				}
				var n int
				if err := e.st.Pool().QueryRow(bg, `SELECT count(*) FROM sync_status`).Scan(&n); err != nil || n != 0 {
					t.Errorf("status rows = %d, %v, want 0", n, err)
				}
			})
		}
	}
}

func TestStoredStatusesAndLoops(t *testing.T) {
	e := newEnv(t)
	e.svc.Infos = map[string]inventory.Info{"inv1": {URL: "https://user:CANARY@c.example.com/rm?token=CANARY", Interval: 10 * time.Minute, HasToken: true}}
	if err := e.resync("inv1"); err != nil {
		t.Fatal(err)
	}
	ui := e.add(store.Inventory{Name: "a-ui", URL: "https://cmdb.example.com", TokenRef: "db://x", IntervalSeconds: 60})
	e.add(store.Inventory{Name: "inv1", URL: "https://hidden.example.com"})
	list, err := e.svc.Statuses(bg)
	if err != nil || len(list) != 4 {
		t.Fatalf("Statuses = %+v, %v", list, err)
	}
	if s := list[0]; s.Name != "a-ui" || s.ManagedIn != "api" || s.Type != "http" || s.URL != "https://cmdb.example.com" || s.IntervalSeconds != 60 || !s.HasToken || s.Hidden || s.Errors == nil {
		t.Errorf("ui = %+v", s)
	}
	// Every viewer reads this, so a login in the URL of the config is not in it.
	if s := list[1]; s.Name != "inv1" || s.ManagedIn != "config" || s.URL != "https://c.example.com/rm" || s.IntervalSeconds != 600 || !s.HasToken || s.Hidden || s.LastSuccessAt == nil {
		t.Errorf("config = %+v", s)
	}
	if s := list[2]; s.Name != "inv1" || s.ManagedIn != "api" || !s.Hidden || s.LastAttemptAt != nil {
		t.Errorf("hidden = %+v", s)
	}

	loops, err := e.svc.Loops(bg)
	if err != nil || len(loops) != 3 || loops["inv1"] != (store.SyncLoop{Every: 10 * time.Minute, Key: "config"}) || loops["a-ui"].Every != time.Minute {
		t.Errorf("Loops = %+v, %v", loops, err)
	}
	if err := e.st.InTx(bg, func(tx *store.Tx) error { _, err := tx.UpdateInventory(ui, ui.RV); return err }); err != nil {
		t.Fatal(err)
	}
	if again, _ := e.svc.Loops(bg); again["a-ui"] == loops["a-ui"] {
		t.Error("the key is the same after an edit")
	}

	var log bytes.Buffer
	e.svc.Log = slog.New(slog.NewTextHandler(&log, nil))
	e.svc.WarnHidden(bg)
	if s := log.String(); strings.Count(s, "level=WARN") != 1 || !strings.Contains(s, "inventory=inv1") {
		t.Errorf("log = %q, want one warning for inv1", s)
	}
}

func TestSpecCheck(t *testing.T) {
	for u, want := range map[string]string{
		"":                            "url is required",
		"file:///etc":                 "url must start with http:// or https://",
		"https://":                    "url needs a host",
		"https://u:CANARY@c.example":  "url must not hold a user or password; use the token field",
		"https://c.example?t=CANARY":  "url must not hold a query or a fragment",
		"https://c.example/#CANARY":   "url must not hold a query or a fragment",
		"https://c.example.com/rm///": "",
	} {
		s := inventory.Spec{Name: "cmdb", URL: u}
		if err := s.Check(); (err == nil) != (want == "") || err != nil && err.Error() != want {
			t.Errorf("%q: %v, want %q", u, err, want)
		} else if err == nil && s.URL != "https://c.example.com/rm" {
			t.Errorf("url = %q", s.URL)
		}
	}
	s := inventory.Spec{Name: "cmdb", URL: "https://c.example.com", Token: "a\n"}
	if err := s.Check(); err == nil || !strings.Contains(err.Error(), "control character") {
		t.Errorf("token with a newline: %v", err)
	}
}

// messy is a list with each kind of entry.
func messy() []map[string]any {
	bad := item("c3", "x")
	bad["labels"] = map[string]string{"not valid!": "x"}
	secret := item("c4", "x")
	secret["endpoint"] = map[string]string{"server": "https://u:CANARY@10.0.0.4"}
	none := item("c2", "x")
	delete(none, "has_kubeconfig")
	return []map[string]any{none, item("c1", "x"), bad, secret, item("Bad_Name", "x")}
}

func TestClustersOfAnInventory(t *testing.T) {
	e := newEnv(t)
	srv := newCMDB(t, messy()...)
	seed(t, e.st, "c1", "inv1", store.ClusterReady)
	e.add(store.Inventory{Name: "cmdb", URL: srv.URL})
	got, err := e.svc.Clusters(bg, "cmdb")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, c := range got {
		lines = append(lines, fmt.Sprintf("%s %s %v %s %t", c.Name, c.Server, c.HasKubeconfig, c.State, c.Error != ""))
		if strings.Contains(fmt.Sprint(c), "CANARY") {
			t.Errorf("%+v shows a login", c)
		}
	}
	want := []string{"Bad_Name " + server1 + " true  true", "c1 " + server1 + " true READY false", "c2 " + server1 + " false  false",
		"c3 " + server1 + " true  true", "c4  true  true"}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("clusters = %q, want %q", lines, want)
	}
	if srv.asked != 0 {
		t.Errorf("the list asked for %d kubeconfigs", srv.asked)
	}
	if _, err := e.svc.Clusters(bg, "nope"); !errors.Is(err, inventory.ErrUnknown) {
		t.Errorf("unknown inventory: %v", err)
	}
	srv.code = 503
	var unreadable *inventory.UnreadableError
	if _, err := e.svc.Clusters(bg, "cmdb"); !errors.As(err, &unreadable) || !strings.Contains(err.Error(), "503") {
		t.Errorf("a service that is down: %v", err)
	}
	// An inventory of the config works the same.
	e.inv.set(listed("c9"))
	if got, err := e.svc.Clusters(bg, "inv1"); err != nil || len(got) != 1 || got[0].Name != "c9" {
		t.Errorf("config inventory = %+v, %v", got, err)
	}
}

func TestTestOfAnInventory(t *testing.T) {
	e := newEnv(t)
	srv := newCMDB(t, messy()...)
	seed(t, e.st, "c1", "cmdb", store.ClusterReady)
	seed(t, e.st, "gone", "cmdb", store.ClusterReady)
	seed(t, e.st, "off", "cmdb", store.ClusterOffboarded)
	got, err := e.svc.Test(bg, "cmdb", inventory.Spec{Name: "cmdb", URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	for _, b := range got.Errors {
		bad = append(bad, b.Name)
	}
	if got.Clusters != 5 || got.WithKubeconfig != 4 || !reflect.DeepEqual(bad, []string{"Bad_Name", "c3", "c4"}) || !reflect.DeepEqual(got.Gone, []string{"gone"}) {
		t.Errorf("test = %+v", got)
	}
	if srv.asked != 0 || strings.Contains(fmt.Sprint(got), "CANARY") {
		t.Errorf("asked %d kubeconfigs; result %+v", srv.asked, got)
	}
	if got, err := e.svc.Test(bg, "", inventory.Spec{Name: "new", URL: srv.URL}); err != nil || len(got.Gone) != 0 || got.Gone == nil {
		t.Errorf("a new inventory = %+v, %v", got, err)
	}
	srv.clusters = append(srv.clusters, item("c1", "y"))
	var unreadable *inventory.UnreadableError
	if _, err := e.svc.Test(bg, "", inventory.Spec{Name: "new", URL: srv.URL}); !errors.As(err, &unreadable) || !strings.Contains(err.Error(), "more than once") {
		t.Errorf("a name twice: %v", err)
	}
}

// Hold keeps an inventory until the cluster that uses it is written.
func TestHold(t *testing.T) {
	e := newEnv(t)
	i := e.add(store.Inventory{Name: "cmdb", URL: "https://cmdb.example.com"})
	hold := func(name string) error {
		return e.st.InTx(bg, func(tx *store.Tx) error { return e.svc.Hold(tx, name) })
	}
	if err := errors.Join(hold("inv1"), hold("cmdb")); err != nil {
		t.Error(err)
	}
	e.drop(i)
	if err := hold("cmdb"); !errors.Is(err, inventory.ErrUnknown) {
		t.Errorf("hold after the delete = %v, want ErrUnknown", err)
	}
}

var _ adapter.KubeconfigSource = withKubeconfigs{}
