package catalog_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/db"
)

// catalogServer is a catalog service: it answers with one addon of each name.
type catalogServer struct {
	*httptest.Server
	mu     sync.Mutex
	rev    string
	addons []string
	during func() // runs once, while a call waits for its answer
	auth   []string
}

func newCatalogServer(t *testing.T, addons ...string) *catalogServer {
	t.Helper()
	c := &catalogServer{rev: "r1", addons: addons}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		during := c.during
		c.during = nil
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		list := []map[string]any{}
		for _, a := range c.addons {
			list = append(list, map[string]any{"name": a, "target_namespace": a, "overlays": []any{}, "versions": []any{map[string]any{
				"version": "1.0.0", "status": "default", "artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": a, "target_revision": "1.0.0"}}}})
		}
		body, _ := json.Marshal(map[string]any{"revision": c.rev, "addons": list})
		c.mu.Unlock()
		if during != nil {
			during()
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(c.Close)
	return c
}

func (e *syncEnv) creds() *db.Store {
	e.t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	c, err := db.New(e.st.Pool(), key)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func (e *syncEnv) addSource(c store.CatalogSource) store.CatalogSource {
	e.t.Helper()
	if c.Type == "" {
		c.Type = "http"
	}
	if c.IntervalSeconds == 0 {
		c.IntervalSeconds = 300
	}
	if err := e.st.InTx(bg, func(tx *store.Tx) (err error) { c, err = tx.CreateCatalogSource(c); return err }); err != nil {
		e.t.Fatal(err)
	}
	return c
}

func (e *syncEnv) editSource(c store.CatalogSource) {
	e.t.Helper()
	if err := e.st.InTx(bg, func(tx *store.Tx) error { _, err := tx.UpdateCatalogSource(c, c.RV); return err }); err != nil {
		e.t.Error(err)
	}
}

func (e *syncEnv) dropSource(c store.CatalogSource) {
	e.t.Helper()
	if err := e.st.InTx(bg, func(tx *store.Tx) error { return tx.DeleteCatalogSource(c.Name, c.RV) }); err != nil {
		e.t.Error(err)
	}
}

func TestUISourceSyncs(t *testing.T) {
	e := newSyncEnv(t)
	creds := e.creds()
	e.sy.Creds = creds
	srv := newCatalogServer(t, "web")
	if err := creds.Put(bg, "db://ref", []byte("t0ken")); err != nil {
		t.Fatal(err)
	}
	e.addSource(store.CatalogSource{Name: "ui", URL: srv.URL, TokenRef: "db://ref"})
	if ok, err := e.sy.Has(bg, "ui"); err != nil || !ok {
		t.Errorf("Has = %v, %v", ok, err)
	}
	if ok, err := e.sy.Has(bg, "nope"); err != nil || ok {
		t.Errorf("Has of an unknown source = %v, %v", ok, err)
	}
	if err := e.sy.Sync(bg, "ui", true); err != nil {
		t.Fatal(err)
	}
	if a := e.addon("web"); a.Source != "ui" {
		t.Errorf("web = %+v, want source ui", a)
	}
	if len(srv.auth) != 1 || srv.auth[0] != "Bearer t0ken" {
		t.Errorf("the service got %d calls, and not the token", len(srv.auth))
	}
	// git1 of the config does not take an addon of a UI source.
	e.src.set("r1", folder("web", "", map[string]string{"1.0.0": "default"}))
	e.sync()
	if a := e.addon("web"); a.Source != "ui" {
		t.Errorf("web = %+v; a source took the addon of a UI source", a)
	}
	if st := e.status(); st.Errors["web"] != "owned by ui" {
		t.Errorf("errors = %v", st.Errors)
	}
}

// A token that cannot be read is an error of the source, with no ref and no key
// problem in the text of the token.
func TestUISourceTokenUnreadable(t *testing.T) {
	e := newSyncEnv(t)
	e.sy.Creds = e.creds()
	srv := newCatalogServer(t, "web")
	e.addSource(store.CatalogSource{Name: "ui", URL: srv.URL, TokenRef: "db://gone"})
	if err := e.sy.Sync(bg, "ui", true); err == nil {
		t.Fatal("Sync worked with no token")
	}
	st, err := e.st.GetSyncStatus(bg, store.SyncCatalog, "ui")
	if err != nil || !strings.Contains(st.Error, "cannot read the stored token") {
		t.Errorf("status = %+v, %v", st, err)
	}
	if len(srv.auth) != 0 {
		t.Error("the source was called without its token")
	}
}

func TestStatusesListBothKinds(t *testing.T) {
	e := newSyncEnv(t)
	e.sy.Infos = map[string]catalog.Info{"git1": {URL: "https://git.example.com/c.git", Branch: "main", Path: "p", Interval: 10 * time.Minute, HasToken: true}}
	e.src.set("r1", folder("web", "", map[string]string{"1.0.0": "default"}))
	e.sync()
	e.addSource(store.CatalogSource{Name: "a-ui", URL: "https://c.example.com", TokenRef: "db://x", IntervalSeconds: 60})
	e.addSource(store.CatalogSource{Name: "git1", URL: "https://hidden.example.com"})
	list, err := e.sy.Statuses(bg)
	if err != nil || len(list) != 3 {
		t.Fatalf("Statuses = %+v, %v", list, err)
	}
	ui, conf, hidden := list[0], list[1], list[2]
	if ui.Name != "a-ui" || ui.ManagedIn != "api" || ui.Type != "http" || ui.URL != "https://c.example.com" || ui.IntervalSeconds != 60 || !ui.HasToken || ui.Hidden || ui.Errors == nil {
		t.Errorf("ui = %+v", ui)
	}
	if conf.Name != "git1" || conf.ManagedIn != "config" || conf.URL != "https://git.example.com/c.git" || conf.Branch != "main" || conf.Path != "p" ||
		conf.IntervalSeconds != 600 || !conf.HasToken || conf.Hidden || conf.Revision != "r1" {
		t.Errorf("config = %+v", conf)
	}
	// The sync status of the name belongs to the config source.
	if hidden.Name != "git1" || hidden.ManagedIn != "api" || !hidden.Hidden || hidden.Revision != "" || hidden.LastAttemptAt != nil {
		t.Errorf("hidden = %+v", hidden)
	}
	// The config wins: a sync of the name reads the config source.
	e.src.set("r2", folder("web", "category: new\n", map[string]string{"1.0.0": "default"}))
	e.sync()
	if a := e.addon("web"); a.Category != "new" {
		t.Errorf("web = %+v", a)
	}

	var log bytes.Buffer
	e.sy.Log = slog.New(slog.NewTextHandler(&log, nil))
	e.sy.WarnHidden(bg)
	if s := log.String(); strings.Count(s, "level=WARN") != 1 || !strings.Contains(s, "source=git1") {
		t.Errorf("log = %q, want one warning for git1", s)
	}
}

// A change of the row while its sync reads the source: the sync writes no addon
// and no status, because what it read belongs to a source that is not there.
func TestLateSyncWritesNothing(t *testing.T) {
	for name, change := range map[string]func(*syncEnv, store.CatalogSource){
		"edit":   func(e *syncEnv, c store.CatalogSource) { e.editSource(c) },
		"delete": func(e *syncEnv, c store.CatalogSource) { e.dropSource(c) },
		"delete and make again": func(e *syncEnv, c store.CatalogSource) {
			e.dropSource(c)
			e.addSource(store.CatalogSource{Name: c.Name, URL: "https://other.example.com"})
		},
	} {
		for _, answer := range []string{"good", "bad"} {
			t.Run(name+", "+answer+" answer", func(t *testing.T) {
				e := newSyncEnv(t)
				srv := newCatalogServer(t, "web")
				if answer == "bad" {
					srv.addons = nil // a new revision with no addons is an error
				}
				c := e.addSource(store.CatalogSource{Name: "ui", URL: srv.URL})
				srv.during = func() { change(e, c) }
				if err := e.sy.Sync(bg, "ui", true); err != nil && answer == "good" {
					t.Errorf("Sync = %v, want no error: the source did not fail", err)
				}
				if n := e.count(`SELECT count(*) FROM addons`); n != 0 {
					t.Errorf("addons = %d, want 0", n)
				}
				if n := e.count(`SELECT count(*) FROM sync_status`); n != 0 {
					t.Errorf("status rows = %d, want 0", n)
				}
				if n := e.count(`SELECT count(*) FROM audit_log`) + e.count(`SELECT count(*) FROM events WHERE type LIKE 'catalog.%'`); n != 0 {
					t.Errorf("audit rows and events = %d, want 0", n)
				}
			})
		}
	}
}

// When the names of the sources cannot be read, a sync must fail. If it went on, an
// addon of a UI source would look released, and git1 would take it over.
func TestSyncFailsWhenSourcesCannotBeRead(t *testing.T) {
	e := newSyncEnv(t)
	if err := e.st.InTx(bg, func(tx *store.Tx) error {
		_, err := tx.CreateAddon(store.Addon{Name: "web", TargetNamespace: "web", Source: "ui"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.addSource(store.CatalogSource{Name: "ui", URL: "https://c.example.com"})
	e.src.set("r1", folder("web", "", map[string]string{"1.0.0": "default"}))
	if _, err := e.st.Pool().Exec(bg, `ALTER TABLE catalog_sources RENAME TO away`); err != nil {
		t.Fatal(err)
	}
	if err := e.sy.Sync(bg, "git1", true); err == nil {
		t.Error("Sync worked, but the sources could not be read")
	}
	if a := e.addon("web"); a.Source != "ui" {
		t.Errorf("web = %+v; it was taken over", a)
	}
	if _, err := e.sy.Has(bg, "ui"); err == nil || errors.Is(err, catalog.ErrUnknownSource) {
		t.Errorf("Has = %v, want the database error", err)
	}
	if _, err := e.sy.Statuses(bg); err == nil {
		t.Error("Statuses hid the database error")
	}
}

func TestLoops(t *testing.T) {
	e := newSyncEnv(t)
	e.sy.Infos = map[string]catalog.Info{"git1": {Interval: 10 * time.Minute}}
	c := e.addSource(store.CatalogSource{Name: "ui", URL: "https://c.example.com", IntervalSeconds: 60})
	e.addSource(store.CatalogSource{Name: "git1", URL: "https://c.example.com", IntervalSeconds: 60})
	loops := func() map[string]catalog.Loop {
		t.Helper()
		l, err := e.sy.Loops(bg)
		if err != nil || len(l) != 2 {
			t.Fatalf("Loops = %v, %v", l, err)
		}
		return l
	}
	first := loops()
	if first["git1"] != (catalog.Loop{Every: 10 * time.Minute, Key: "config"}) || first["ui"].Every != time.Minute {
		t.Errorf("Loops = %+v", first)
	}
	if again := loops(); again["ui"] != first["ui"] {
		t.Errorf("the key changed with no change: %+v, %+v", first["ui"], again["ui"])
	}
	e.editSource(c)
	edited := loops()["ui"]
	c, err := e.st.GetCatalogSource(bg, "ui")
	if err != nil {
		t.Fatal(err)
	}
	e.dropSource(c)
	e.addSource(store.CatalogSource{Name: "ui", URL: "https://c.example.com", IntervalSeconds: 60})
	if k := loops()["ui"]; edited == first["ui"] || k == first["ui"] || k == edited {
		t.Errorf("keys: first %+v, edited %+v, made again %+v; want 3 different ones", first["ui"], edited, k)
	}
}

// A source that an admin adds while another source applies its addons owns its
// addons from then on.
func TestSourceAddedDuringASync(t *testing.T) {
	e := newSyncEnv(t)
	if err := e.st.InTx(bg, func(tx *store.Tx) error {
		for n, s := range map[string]string{"aaa": "git1", "web": "ui"} {
			if _, err := tx.CreateAddon(store.Addon{Name: n, TargetNamespace: n, Source: s}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.src.set("r1", merge(folder("aaa", "", map[string]string{"1.0.0": "default"}), folder("web", "", map[string]string{"1.0.0": "default"})))
	tx, err := e.st.Pool().Begin(bg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(bg) }()
	var pid int
	if err := tx.QueryRow(bg, `SELECT pg_backend_pid() FROM addons WHERE name = 'aaa' FOR UPDATE`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.sy.Sync(bg, "git1", true) }()
	waiting := func() bool {
		var n int
		if err := e.st.Pool().QueryRow(bg, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, pid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	for end := time.Now().Add(10 * time.Second); !waiting(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the sync does not wait for the first addon")
		}
	}
	e.addSource(store.CatalogSource{Name: "ui", URL: "https://c.example.com"})
	_ = tx.Rollback(bg)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if a := e.addon("web"); a.Source != "ui" {
		t.Errorf("web belongs to %s, want ui", a.Source)
	}
}
