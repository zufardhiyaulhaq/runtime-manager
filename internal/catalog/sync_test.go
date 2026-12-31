package catalog_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract/contracttest"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authz/roles"
	cathttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/http"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/driver/argocdhelm"
)

var bg = context.Background()

// fakeSource serves a catalog the test sets. It answers "unchanged" when
// since is the current revision, as a real source does.
type fakeSource struct {
	mu      sync.Mutex
	rev     string
	files   map[string]string
	err     error
	fetches int
	sinces  []string
}

func (f *fakeSource) Name() string { return "fake" }

func (f *fakeSource) Fetch(_ context.Context, since string) (adapter.CatalogSnapshot, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches++
	f.sinces = append(f.sinces, since)
	if f.err != nil {
		return adapter.CatalogSnapshot{}, false, f.err
	}
	if since == f.rev {
		return adapter.CatalogSnapshot{Revision: f.rev}, false, nil
	}
	return snapshot(f.rev, f.files), true, nil
}

func (f *fakeSource) set(rev string, files map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rev, f.files, f.err = rev, files, nil
}

func (f *fakeSource) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

type syncEnv struct {
	t   *testing.T
	st  *store.Store
	src *fakeSource
	sy  *catalog.Syncer
	now time.Time
}

func newSyncEnv(t *testing.T) *syncEnv {
	t.Helper()
	e := &syncEnv{t: t, st: storetest.New(t), src: &fakeSource{}, now: time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)}
	e.sy = &catalog.Syncer{Store: e.st, Sources: map[string]adapter.CatalogSource{"git1": e.src}, Types: map[string]string{"git1": "git"},
		Now: func() time.Time { return e.now }}
	return e
}

// sync runs one sync of git1 and fails the test on an error.
func (e *syncEnv) sync() {
	e.t.Helper()
	e.now = e.now.Add(time.Minute)
	if err := e.sy.Sync(bg, "git1", false); err != nil {
		e.t.Fatal(err)
	}
}

func (e *syncEnv) status() store.SyncStatus {
	e.t.Helper()
	list, err := e.st.ListSyncStatus(bg, store.SyncCatalog)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, s := range list {
		if s.Name == "git1" {
			return s
		}
	}
	e.t.Fatal("no sync status for git1")
	return store.SyncStatus{}
}

func (e *syncEnv) addon(name string) store.Addon {
	e.t.Helper()
	a, err := e.st.GetAddon(bg, name)
	if err != nil {
		e.t.Fatalf("addon %s: %v", name, err)
	}
	return a
}

func (e *syncEnv) version(addon, v string) store.AddonVersion {
	e.t.Helper()
	out, err := e.st.GetAddonVersion(bg, addon, v)
	if err != nil {
		e.t.Fatalf("version %s/%s: %v", addon, v, err)
	}
	return out
}

func (e *syncEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.st.Pool().QueryRow(bg, sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// events counts the events of one type. It checks each one, as the sinks get
// it, against api/adapters/events.yaml.
func (e *syncEnv) events(typ string) int {
	e.t.Helper()
	rows, err := e.st.Pool().Query(bg, `SELECT id::text AS id, seq, type, subject_kind, subject_key, at, data FROM events WHERE type = $1`, typ)
	if err != nil {
		e.t.Fatal(err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByName[store.Event])
	if err != nil {
		e.t.Fatal(err)
	}
	for _, ev := range list {
		contracttest.CheckEvent(e.t, adapter.Event{ID: ev.ID, Type: ev.Type, Time: ev.At, Subject: adapter.EventSubject{Kind: ev.SubjectKind, Key: ev.SubjectKey}, Data: ev.Data})
	}
	return len(list)
}

// folder returns the files of one addon folder: versions maps a version to
// its status ("" = available), overlays are names with selector env=<name>.
func folder(addon string, extra string, versions map[string]string, overlays ...string) map[string]string {
	files := map[string]string{"addons/" + addon + "/addon.yaml": "target_namespace: " + addon + "\n" + extra}
	for v, status := range versions {
		body := "artifact: {repo_url: \"https://charts.example.com\", chart: " + addon + ", target_revision: \"" + v + "\"}\n"
		if status != "" {
			body += "status: " + status + "\n"
		}
		files["addons/"+addon+"/versions/"+v+".yaml"] = body
	}
	for _, o := range overlays {
		files["addons/"+addon+"/overlays/"+o+".yaml"] = "selector: env=" + o + "\nvalues: {replicas: 3}\n"
	}
	return files
}

func merge(ms ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range ms {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func TestSyncCreatesAddon(t *testing.T) {
	e := newSyncEnv(t)
	e.src.set("r1", folder("web", "category: apps\n", map[string]string{"1.0.0": "default", "0.9.0": ""}, "prod"))
	e.sync()
	a := e.addon("web")
	if a.Source != "git1" || a.TargetNamespace != "web" || a.Category != "apps" {
		t.Errorf("addon = %+v", a)
	}
	if v := e.version("web", "1.0.0"); v.Status != "default" || v.Artifact.Chart != "web" {
		t.Errorf("1.0.0 = %+v", v)
	}
	if v := e.version("web", "0.9.0"); v.Status != "available" {
		t.Errorf("0.9.0 = %+v", v)
	}
	o, err := e.st.GetOverlay(bg, "web", "prod")
	if err != nil || o.Source != "git1" || o.Selector != "env=prod" {
		t.Errorf("overlay = %+v, %v", o, err)
	}
	st := e.status()
	if st.Revision != "r1" || st.Error != "" || len(st.Errors) != 0 || st.LastSuccessAt == nil || st.LastAttemptAt == nil || !st.LastSuccessAt.Equal(e.now) {
		t.Errorf("status = %+v", st)
	}
}

// Review Focus 1: one broken addon in a good commit.
func TestSyncBrokenAddonKeepsLastGood(t *testing.T) {
	e := newSyncEnv(t)
	e.src.set("r1", merge(folder("web", "", map[string]string{"1.0.0": "default"}), folder("db", "", map[string]string{"1.0.0": "default"}, "prod")))
	e.sync()
	dbBefore, verBefore := e.addon("db"), e.version("db", "1.0.0")

	files := merge(folder("web", "category: changed\n", map[string]string{"1.0.0": "default"}),
		folder("db", "category: changed\n", map[string]string{"1.0.0": "default", "2.0.0": ""}))
	files["addons/db/versions/2.0.0.yaml"] += "foo: bar\n"
	e.src.set("r2", files)
	e.sync()

	if a := e.addon("web"); a.Category != "changed" {
		t.Errorf("web = %+v; a good addon next to a broken one must apply", a)
	}
	if a := e.addon("db"); a.RV != dbBefore.RV || a.Category != "" {
		t.Errorf("db = %+v; a broken addon keeps its last good state", a)
	}
	if v := e.version("db", "1.0.0"); v.RV != verBefore.RV || v.Status != "default" {
		t.Errorf("db 1.0.0 = %+v", v)
	}
	if _, err := e.st.GetAddonVersion(bg, "db", "2.0.0"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("db 2.0.0: %v, want not found", err)
	}
	if _, err := e.st.GetOverlay(bg, "db", "prod"); err != nil {
		t.Errorf("db overlay prod: %v; a broken addon keeps its overlays", err)
	}
	st := e.status()
	if st.Revision != "r2" || st.Error != "" || len(st.Errors) != 1 || !strings.Contains(st.Errors["db"], `unknown field "foo"`) {
		t.Errorf("status = %+v", st)
	}
	// GET /v1/catalog-sources reads the same.
	list, err := e.sy.Statuses(bg)
	if err != nil || len(list) != 1 || list[0].Type != "git" || list[0].Errors["db"] == "" {
		t.Errorf("statuses = %+v, %v", list, err)
	}
}

// A priority that the database cannot store breaks its own addon, and not the
// addons after it.
func TestSyncOverlayPriorityOutOfRange(t *testing.T) {
	for _, priority := range []string{"2147483648", "-2147483649"} {
		e := newSyncEnv(t)
		files := merge(folder("db", "", map[string]string{"1.0.0": "default"}, "prod"), folder("web", "", map[string]string{"1.0.0": "default"}, "prod"))
		files["addons/db/overlays/prod.yaml"] = "priority: " + priority + "\n"
		files["addons/web/overlays/prod.yaml"] = "priority: 2147483647\n"
		e.src.set("r1", files)
		if err := e.sy.Sync(bg, "git1", false); err != nil {
			t.Fatalf("priority %s: the sync failed: %v", priority, err)
		}
		if o, err := e.st.GetOverlay(bg, "web", "prod"); err != nil || o.Priority != 2147483647 {
			t.Errorf("web overlay = %+v, %v", o, err)
		}
		if _, err := e.st.GetAddon(bg, "db"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("db: %v, want not found", err)
		}
		if st := e.status(); st.Revision != "r1" || st.Error != "" || len(st.Errors) != 1 || !strings.Contains(st.Errors["db"], "priority") {
			t.Errorf("status = %+v", st)
		}
	}
}

// Review Focus 2: the version a running instance uses goes from git.
func TestVersionGoneKeepsRunningInstance(t *testing.T) {
	e := newSyncEnv(t)
	e.src.set("r1", folder("web", "", map[string]string{"1.0.0": "default"}, "prod"))
	e.sync()
	storetest.Exec(t, e.st, `INSERT INTO argocd_instances (name, url, token_ref) VALUES ('a1', 'https://argocd.example.com', 'db://x')`)
	storetest.Exec(t, e.st, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state, labels) VALUES ('c1', 'a1', 'serviceaccount-token', 'READY', '{"env":"prod"}')`)
	storetest.Exec(t, e.st, `INSERT INTO instances (cluster, instance, addon, namespace, version, state, observed_generation) VALUES ('c1', 'web', 'web', 'web', '1.0.0', 'SYNCED', 1)`)
	before, err := e.st.GetInstance(bg, "c1", "web")
	if err != nil {
		t.Fatal(err)
	}
	ops := e.count(`SELECT count(*) FROM operations`)

	e.src.set("r2", folder("web", "", map[string]string{"2.0.0": "default"}, "prod"))
	e.sync()

	if v := e.version("web", "1.0.0"); v.Status != "missing" {
		t.Errorf("1.0.0 = %s, want missing (row kept)", v.Status)
	}
	if v := e.version("web", "2.0.0"); v.Status != "default" {
		t.Errorf("2.0.0 = %s", v.Status)
	}
	after, err := e.st.GetInstance(bg, "c1", "web")
	if err != nil {
		t.Fatal(err)
	}
	if after.RV != before.RV || after.Version != "1.0.0" || after.Generation != before.Generation || !after.Desired {
		t.Errorf("instance before %+v after %+v; a sync must not touch it", before, after)
	}
	if n := e.count(`SELECT count(*) FROM operations`); n != ops {
		t.Errorf("operations = %d, want %d", n, ops)
	}
	svc := &instances.Service{Store: e.st, Drivers: map[string]adapter.Driver{"argocd-helm": argocdhelm.New()}, Authorizer: roles.New([]string{"admins"}, nil, nil)}
	cl, err := e.st.GetCluster(bg, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.Desired(bg, cl, after, "argocd"); err != nil {
		t.Errorf("Desired: %v; the running instance must still render", err)
	}
	admin := adapter.Principal{Subject: "test", Groups: []string{"admins"}}
	_, _, _, err = svc.Put(bg, admin, "c1", "web2", instances.PutRequest{Addon: "web", Version: "1.0.0"}, nil, instances.PutOptions{})
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("install of a missing version: %v, want refused", err)
	}
}

func TestVersionBackFromMissing(t *testing.T) {
	e := newSyncEnv(t)
	e.src.set("r1", folder("web", "", map[string]string{"1.0.0": "default", "0.9.0": ""}))
	e.sync()
	e.src.set("r2", folder("web", "", map[string]string{"1.0.0": "default"}))
	e.sync()
	if v := e.version("web", "0.9.0"); v.Status != "missing" {
		t.Fatalf("0.9.0 = %s, want missing", v.Status)
	}
	e.src.set("r3", folder("web", "", map[string]string{"1.0.0": "default", "0.9.0": "deprecated"}))
	e.sync()
	if v := e.version("web", "0.9.0"); v.Status != "deprecated" {
		t.Errorf("0.9.0 = %s, want deprecated", v.Status)
	}
}

func TestOverlayGoneDeleted(t *testing.T) {
	e := newSyncEnv(t)
	e.src.set("r1", folder("web", "", map[string]string{"1.0.0": "default"}, "prod", "dev"))
	e.sync()
	prod, _ := e.st.GetOverlay(bg, "web", "prod")
	e.src.set("r2", folder("web", "", map[string]string{"1.0.0": "default"}, "prod"))
	e.sync()
	if _, err := e.st.GetOverlay(bg, "web", "dev"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("dev: %v, want deleted", err)
	}
	if o, err := e.st.GetOverlay(bg, "web", "prod"); err != nil || o.RV != prod.RV {
		t.Errorf("prod: %+v, %v; want kept and not rewritten", o, err)
	}
}

func TestAddonGoneAllMissing(t *testing.T) {
	e := newSyncEnv(t)
	// An addon of the API is not this source's: it is never touched.
	err := e.st.InTx(bg, func(tx *store.Tx) error {
		_, err := tx.CreateAddon(store.Addon{Name: "manual", TargetNamespace: "manual"})
		if err != nil {
			return err
		}
		_, err = tx.CreateAddonVersion(store.AddonVersion{Addon: "manual", Version: "1", Status: "default",
			Artifact: store.Artifact{RepoURL: "https://charts.example.com", Chart: "m", TargetRevision: "1"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.src.set("r1", merge(folder("web", "", map[string]string{"1.0.0": "default", "0.9.0": ""}, "prod"), folder("db", "", map[string]string{"1": "default"})))
	e.sync()
	webBefore := e.addon("web")
	prodBefore, err := e.st.GetOverlay(bg, "web", "prod")
	if err != nil {
		t.Fatal(err)
	}
	e.src.set("r2", folder("db", "", map[string]string{"1": "default"}))
	e.sync()

	if a := e.addon("web"); a.RV != webBefore.RV || a.Source != "git1" {
		t.Errorf("web = %+v; the addon row is kept as it was", a)
	}
	for _, v := range []string{"1.0.0", "0.9.0"} {
		if got := e.version("web", v); got.Status != "missing" {
			t.Errorf("web %s = %s, want missing", v, got.Status)
		}
	}
	// The overlays stay: deleting them would change the values of the
	// running Applications of web, while its versions stay to keep them.
	if o, err := e.st.GetOverlay(bg, "web", "prod"); err != nil || o.RV != prodBefore.RV {
		t.Errorf("web overlay: %+v, %v; want kept and not rewritten", o, err)
	}
	if v := e.version("manual", "1"); v.Status != "default" {
		t.Errorf("manual 1 = %s; an API addon is not this source's", v.Status)
	}
	// The next sync of the same content is a no-op.
	missing := e.version("web", "1.0.0")
	e.src.set("r3", folder("db", "", map[string]string{"1": "default"}))
	e.sync()
	if v := e.version("web", "1.0.0"); v.RV != missing.RV {
		t.Errorf("a missing version was written again")
	}
}

func TestSkipAddonOwnedElsewhere(t *testing.T) {
	e := newSyncEnv(t)
	// git2 is configured too: its addons are not taken over.
	e.sy.Sources["git2"] = &fakeSource{}
	err := e.st.InTx(bg, func(tx *store.Tx) error {
		if _, err := tx.CreateAddon(store.Addon{Name: "web", TargetNamespace: "web"}); err != nil {
			return err
		}
		_, err := tx.CreateAddon(store.Addon{Name: "other", TargetNamespace: "other", Source: "git2"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	web, other := e.addon("web"), e.addon("other")
	e.src.set("r1", merge(folder("web", "category: x\n", map[string]string{"1": "default"}),
		folder("other", "category: x\n", map[string]string{"1": "default"}), folder("db", "", map[string]string{"1": "default"})))
	e.sync()
	if a := e.addon("web"); a.RV != web.RV || a.Source != "api" {
		t.Errorf("web = %+v", a)
	}
	if a := e.addon("other"); a.RV != other.RV || a.Source != "git2" {
		t.Errorf("other = %+v", a)
	}
	for _, a := range []string{"web", "other"} {
		if _, err := e.st.GetAddonVersion(bg, a, "1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s version: %v, want none written", a, err)
		}
	}
	if a := e.addon("db"); a.Source != "git1" {
		t.Errorf("db = %+v", a)
	}
	st := e.status()
	if st.Errors["web"] != "owned by api" || st.Errors["other"] != "owned by git2" || len(st.Errors) != 2 {
		t.Errorf("errors = %v", st.Errors)
	}
}

func TestDefaultMovesBetweenVersions(t *testing.T) {
	e := newSyncEnv(t)
	steps := []map[string]string{
		{"1.0.0": "default", "2.0.0": ""},
		{"1.0.0": "", "2.0.0": "default"}, // to a version that sorts later
		{"1.0.0": "default", "2.0.0": ""}, // and back to one that sorts first
		{"1.0.0": "", "2.0.0": "default"},
		{"1.0.0": "default"}, // the old default goes from git
	}
	for i, versions := range steps {
		e.src.set("r"+string(rune('1'+i)), folder("web", "", versions))
		e.sync()
		if st := e.status(); len(st.Errors) != 0 {
			t.Fatalf("step %d: errors %v", i, st.Errors)
		}
		for v, want := range versions {
			if want == "" {
				want = "available"
			}
			if got := e.version("web", v).Status; got != want {
				t.Errorf("step %d: %s = %s, want %s", i, v, got, want)
			}
		}
	}
	if got := e.version("web", "2.0.0").Status; got != "missing" {
		t.Errorf("2.0.0 = %s, want missing", got)
	}
}

func TestSyncAuditAndEvent(t *testing.T) {
	e := newSyncEnv(t)
	files := merge(folder("web", "", map[string]string{"1.0.0": "default"}, "prod"), folder("db", "", map[string]string{"1": "default"}))
	e.src.set("r1", files)
	e.sync()
	items, _, err := e.st.ListAudit(bg, store.AuditFilter{Object: "catalog_source/git1"}, store.Page{})
	if err != nil || len(items) != 1 {
		t.Fatalf("audit = %+v, %v", items, err)
	}
	if items[0].Actor != "catalog:git1" || items[0].Action != "sync" {
		t.Errorf("audit = %+v", items[0])
	}
	var after struct {
		Revision string   `json:"revision"`
		Addons   []string `json:"addons"`
	}
	if err := json.Unmarshal(items[0].AfterRaw, &after); err != nil || after.Revision != "r1" || !reflect.DeepEqual(after.Addons, []string{"db", "web"}) {
		t.Errorf("after = %s, %v", items[0].AfterRaw, err)
	}
	if n := e.events("catalog.synced"); n != 1 {
		t.Fatalf("catalog.synced = %d, want 1", n)
	}
	var data, subject string
	if err := e.st.Pool().QueryRow(bg, `SELECT data::text, subject_kind || '/' || subject_key FROM events WHERE type = 'catalog.synced'`).Scan(&data, &subject); err != nil {
		t.Fatal(err)
	}
	if subject != "catalog_source/git1" || !strings.Contains(data, `"revision": "r1"`) || !strings.Contains(data, `"addons": ["db", "web"]`) {
		t.Errorf("event %s %s", subject, data)
	}

	webBefore, verBefore := e.addon("web"), e.version("web", "1.0.0")
	prodBefore, _ := e.st.GetOverlay(bg, "web", "prod")
	// The same revision: the source says unchanged.
	e.sync()
	// A new revision with the same content: everything is compared, nothing
	// is written.
	e.src.set("r2", files)
	e.sync()
	if n := e.events("catalog.synced"); n != 1 {
		t.Errorf("catalog.synced = %d after unchanged syncs, want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM audit_log WHERE actor = 'catalog:git1'`); n != 1 {
		t.Errorf("audit rows = %d, want 1", n)
	}
	if a, v := e.addon("web"), e.version("web", "1.0.0"); a.RV != webBefore.RV || v.RV != verBefore.RV {
		t.Errorf("rows were rewritten: addon rv %d→%d, version rv %d→%d", webBefore.RV, a.RV, verBefore.RV, v.RV)
	}
	if o, _ := e.st.GetOverlay(bg, "web", "prod"); o.RV != prodBefore.RV {
		t.Errorf("overlay rewritten")
	}
	if st := e.status(); st.Revision != "r2" {
		t.Errorf("revision = %s", st.Revision)
	}

	// One change: one more audit row naming only the changed addon.
	e.src.set("r3", merge(files, map[string]string{"addons/db/addon.yaml": "target_namespace: db\ncategory: data\n"}))
	e.sync()
	items, _, _ = e.st.ListAudit(bg, store.AuditFilter{Object: "catalog_source/git1"}, store.Page{})
	if len(items) != 2 || !strings.Contains(string(items[0].AfterRaw), `"addons": ["db"]`) && !strings.Contains(string(items[0].AfterRaw), `"addons":["db"]`) {
		t.Errorf("audit = %d rows, newest %s", len(items), items[0].AfterRaw)
	}
}

func TestSyncFailedEventOnlyOnChange(t *testing.T) {
	e := newSyncEnv(t)
	good := folder("web", "", map[string]string{"1": "default"})
	bad := merge(good, map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\nfoo: 1\n"})
	failed := func() int { return e.events("catalog.sync_failed") }

	e.src.set("r1", bad)
	e.sync()
	if n := failed(); n != 1 {
		t.Fatalf("sync_failed = %d after an addon error, want 1", n)
	}
	e.src.set("r2", bad)
	e.sync()
	if n := failed(); n != 1 {
		t.Errorf("sync_failed = %d after the same addon error, want 1", n)
	}

	e.src.fail(errors.New("fetch: git.example.com answered 503"))
	if err := e.sy.Sync(bg, "git1", false); err == nil {
		t.Fatal("want the fetch error")
	}
	if n := failed(); n != 2 {
		t.Errorf("sync_failed = %d after a fetch error, want 2", n)
	}
	// A failed fetch keeps the addon errors of the last good sync.
	if st := e.status(); st.Errors["bad"] == "" || !strings.Contains(st.Error, "503") {
		t.Errorf("status = %+v", st)
	}
	_ = e.sy.Sync(bg, "git1", false)
	if n := failed(); n != 2 {
		t.Errorf("sync_failed = %d after the same fetch error, want 2", n)
	}
	var data string
	if err := e.st.Pool().QueryRow(bg, `SELECT data::text FROM events WHERE type = 'catalog.sync_failed' ORDER BY seq DESC LIMIT 1`).Scan(&data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(data, `"source": "git1"`) || !strings.Contains(data, `"addons_with_errors": ["bad"]`) || !strings.Contains(data, "503") || strings.Contains(data, "foo") {
		t.Errorf("data = %s", data)
	}

	e.src.fail(errors.New("fetch: git.example.com answered 502"))
	_ = e.sy.Sync(bg, "git1", false)
	if n := failed(); n != 3 {
		t.Errorf("sync_failed = %d after a new fetch error, want 3", n)
	}
	// All good again: the error is gone, which is no failure.
	e.src.set("r3", good)
	e.sync()
	if n := failed(); n != 3 {
		t.Errorf("sync_failed = %d after a good sync, want 3", n)
	}
	if st := e.status(); st.Error != "" || len(st.Errors) != 0 {
		t.Errorf("status = %+v", st)
	}
}

func TestFetchErrorChangesNothing(t *testing.T) {
	e := newSyncEnv(t)
	e.src.set("r1", folder("web", "", map[string]string{"1.0.0": "default"}, "prod"))
	e.sync()
	good := e.status()
	a, v := e.addon("web"), e.version("web", "1.0.0")

	e.src.fail(errors.New("fetch: git.example.com answered 503"))
	e.now = e.now.Add(time.Minute)
	if err := e.sy.Sync(bg, "git1", false); err == nil {
		t.Fatal("want an error")
	}
	if got := e.addon("web"); got.RV != a.RV {
		t.Error("addon changed")
	}
	if got := e.version("web", "1.0.0"); got.RV != v.RV || got.Status != "default" {
		t.Error("version changed")
	}
	if _, err := e.st.GetOverlay(bg, "web", "prod"); err != nil {
		t.Errorf("overlay: %v", err)
	}
	st := e.status()
	if st.Revision != "r1" || !st.LastSuccessAt.Equal(*good.LastSuccessAt) || !st.LastAttemptAt.Equal(e.now) || !strings.Contains(st.Error, "503") {
		t.Errorf("status = %+v", st)
	}
	if n := e.events("catalog.synced"); n != 1 {
		t.Errorf("catalog.synced = %d", n)
	}
	// The next good fetch reads everything again.
	e.src.set("r1", folder("web", "", map[string]string{"1.0.0": "default"}, "prod"))
	e.sync()
	e.src.mu.Lock()
	last := e.src.sinces[len(e.src.sinces)-1]
	e.src.mu.Unlock()
	if last != "" {
		t.Errorf("since = %q after a failed sync, want a full read", last)
	}
	if st := e.status(); st.Error != "" {
		t.Errorf("status = %+v", st)
	}
}

// JSON readers keep the last of 2 equal keys. A service that sends "overlays"
// twice must not delete the overlays, and the status must show the error.
func TestHTTPCatalogWithAKeyTwiceChangesNothing(t *testing.T) {
	const addon = `"name":"web","target_namespace":"web",
		"versions":[{"version":"1.0.0","status":"default","artifact":{"repo_url":"https://charts.example.com","chart":"web","target_revision":"1.0.0"}}],
		"overlays":[{"name":"prod","selector":"env=prod","values":{"city":"Malmo"}}]`
	good := `{"revision":"r1","addons":[{` + addon + `}]}`
	answer := good
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(answer)) }))
	defer srv.Close()
	e := newSyncEnv(t)
	src, err := cathttp.New(cathttp.Options{Name: "git1", URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	e.sy.Sources["git1"], e.sy.Types["git1"] = src, "http"
	e.sync()
	before, err := e.st.GetOverlay(bg, "web", "prod")
	if err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct{ answer, want string }{
		"2 overlays lists": {`{"revision":"r2","addons":[{` + addon + `,"overlays":[]}]}`, `addon "web": the key "overlays" is set twice`},
		"Latin-1":          {strings.Replace(strings.Replace(good, "Malmo", "Malm\xf6", 1), "r1", "r3", 1), "not valid UTF-8"},
	} {
		answer = c.answer
		e.now = e.now.Add(time.Minute)
		if err := e.sy.Sync(bg, "git1", false); err == nil {
			t.Errorf("%s: want an error", name)
		}
		if got, err := e.st.GetOverlay(bg, "web", "prod"); err != nil || got.RV != before.RV {
			t.Errorf("%s: overlay = %+v, %v; want it as before", name, got, err)
		}
		if st := e.status(); st.Revision != "r1" || !strings.Contains(st.Error, c.want) || strings.Contains(st.Error, "Malm") {
			t.Errorf("%s: status = %+v, want r1 and the error %q", name, st, c.want)
		}
	}

	answer = good
	e.sync()
	if st := e.status(); st.Error != "" {
		t.Errorf("status = %+v", st)
	}
}

func TestSyncUnknownSource(t *testing.T) {
	e := newSyncEnv(t)
	if err := e.sy.Sync(bg, "nope", false); !errors.Is(err, catalog.ErrUnknownSource) {
		t.Errorf("err = %v", err)
	}
}

func TestStatusesListEveryConfiguredSource(t *testing.T) {
	e := newSyncEnv(t)
	e.sy.Sources["zeta"] = &fakeSource{}
	e.sy.Types["zeta"] = "private"
	list, err := e.sy.Statuses(bg)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range list {
		names = append(names, s.Name+"/"+s.Type)
		if s.Errors == nil || s.LastAttemptAt != nil {
			t.Errorf("%s = %+v", s.Name, s)
		}
	}
	if !sort.StringsAreSorted(names) || !reflect.DeepEqual(names, []string{"git1/git", "zeta/private"}) {
		t.Errorf("names = %v", names)
	}
}

// A snapshot with files but no addons/<addon>/ folder (a wrong path, or a
// commit that moved the folder) is a failed fetch: nothing is retired.
func TestNoAddonsFolderChangesNothing(t *testing.T) {
	e := newSyncEnv(t)
	bad := merge(folder("web", "", map[string]string{"1.0.0": "default"}, "prod"), map[string]string{"addons/bad/addon.yaml": "foo: 1\n"})
	e.src.set("r1", bad)
	e.sync()
	good := e.status()
	a, v := e.addon("web"), e.version("web", "1.0.0")
	prod, _ := e.st.GetOverlay(bg, "web", "prod")

	for _, files := range []map[string]string{
		{"README.md": "# the catalog moved\n"},
		{"catalog/addons/web/addon.yaml": "target_namespace: web\n", "addons/notes.txt": "not a folder"},
	} {
		e.src.set("r2", files)
		e.now = e.now.Add(time.Minute)
		err := e.sy.Sync(bg, "git1", false)
		if err == nil || !strings.Contains(err.Error(), "no addons/") {
			t.Fatalf("err = %v, want a failed fetch", err)
		}
		if got := e.addon("web"); got.RV != a.RV {
			t.Error("addon changed")
		}
		if got := e.version("web", "1.0.0"); got.RV != v.RV || got.Status != "default" {
			t.Errorf("version = %+v; it must not become missing", got)
		}
		if o, err := e.st.GetOverlay(bg, "web", "prod"); err != nil || o.RV != prod.RV {
			t.Errorf("overlay prod: %+v, %v; it must not be deleted", o, err)
		}
		st := e.status()
		if !strings.Contains(st.Error, "no addons/") || st.Revision != "r1" || !st.LastSuccessAt.Equal(*good.LastSuccessAt) || st.Errors["bad"] == "" {
			t.Errorf("status = %+v; want the error, the last good revision and the kept addon errors", st)
		}
	}
	if n := e.count(`SELECT count(*) FROM audit_log WHERE actor = 'catalog:git1'`); n != 1 {
		t.Errorf("audit rows = %d, want 1 (the first sync only)", n)
	}
}

// The caller stops (the leader loses its lock, or SIGTERM) after the addon
// transactions committed: the audit row and the event are still written.
// Without them the next sync sees no diff and the change is never audited.
func TestApplyAuditsAfterCancel(t *testing.T) {
	e := newSyncEnv(t)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	defer catalog.SetAfterAddons(cancel)()
	files := folder("web", "", map[string]string{"1.0.0": "default"})
	parsed, bad := catalog.Parse(snapshot("r1", files))
	if len(bad) != 0 {
		t.Fatal(bad)
	}
	res, err := catalog.Apply(ctx, e.st, "git1", parsed, "r1", func(n string) bool { return n == "git1" }, nil)
	if err != nil || !reflect.DeepEqual(res.Changed, []string{"web"}) {
		t.Fatalf("Apply = %+v, %v", res, err)
	}
	if ctx.Err() == nil {
		t.Fatal("the hook did not cancel the context")
	}
	if n := e.count(`SELECT count(*) FROM audit_log WHERE actor = 'catalog:git1' AND action = 'sync'`); n != 1 {
		t.Errorf("audit rows = %d, want 1", n)
	}
	if n := e.events("catalog.synced"); n != 1 {
		t.Errorf("catalog.synced = %d, want 1", n)
	}
}

// The first sync of a leader term reads the source in full. A change to
// the source config (a new path, or a url of a mirror with the same
// commits) or to the parse rules after an upgrade gives other content at
// the same revision; asking only for changes since that revision would
// skip it until the next commit.
func TestFirstSyncOfTermReadsInFull(t *testing.T) {
	e := newSyncEnv(t)
	e.src.set("r1", folder("web", "", map[string]string{"1.0.0": "default"}))
	e.sync()
	audits := func() int { return e.count(`SELECT count(*) FROM audit_log WHERE actor = 'catalog:git1'`) }
	if n := audits(); n != 1 {
		t.Fatalf("audit rows = %d", n)
	}

	// A new leader term, with git1 now pointing at other content at the
	// same revision r1.
	moved := &fakeSource{}
	moved.set("r1", folder("web", "category: moved\n", map[string]string{"1.0.0": "default"}))
	sy := &catalog.Syncer{Store: e.st, Sources: map[string]adapter.CatalogSource{"git1": moved}, Types: map[string]string{"git1": "git"}}
	if err := sy.Sync(bg, "git1", true); err != nil {
		t.Fatal(err)
	}
	if a := e.addon("web"); a.Category != "moved" {
		t.Errorf("web = %+v; the first sync of a term must apply the new content", a)
	}
	if n := audits(); n != 2 {
		t.Errorf("audit rows = %d, want 2", n)
	}
	// The next sync of the term asks only for changes since r1: nothing.
	if err := sy.Sync(bg, "git1", false); err != nil {
		t.Fatal(err)
	}
	moved.mu.Lock()
	sinces := append([]string(nil), moved.sinces...)
	moved.mu.Unlock()
	if !reflect.DeepEqual(sinces, []string{"", "r1"}) {
		t.Errorf("sinces = %q, want a full read and then since r1", sinces)
	}
	if n := audits(); n != 2 {
		t.Errorf("audit rows = %d after an unchanged sync, want 2", n)
	}
	// A full read of unchanged content writes nothing.
	if err := sy.Sync(bg, "git1", true); err != nil {
		t.Fatal(err)
	}
	if n := audits(); n != 2 {
		t.Errorf("audit rows = %d after a full read of the same content, want 2", n)
	}
}

// A source renamed in config: the addons of the old name belong to no
// configured source, so the new name takes them over on its first sync,
// with their overlays, and the audit row says so.
func TestRenamedSourceTakesOver(t *testing.T) {
	e := newSyncEnv(t)
	err := e.st.InTx(bg, func(tx *store.Tx) error {
		if _, err := tx.CreateAddon(store.Addon{Name: "web", TargetNamespace: "web", Source: "old-name"}); err != nil {
			return err
		}
		if _, err := tx.CreateAddonVersion(store.AddonVersion{Addon: "web", Version: "1.0.0", Status: "default",
			Artifact: store.Artifact{RepoURL: "https://charts.example.com", Chart: "web", TargetRevision: "1.0.0"}}); err != nil {
			return err
		}
		for _, o := range []string{"prod", "dev"} {
			if _, err := tx.CreateOverlay(store.Overlay{Addon: "web", Name: o, Selector: "env=" + o, Source: "old-name", Values: map[string]any{"replicas": 3}}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	e.src.set("r1", folder("web", "", map[string]string{"1.0.0": "default"}, "prod"))
	e.sync()
	if a := e.addon("web"); a.Source != "git1" {
		t.Errorf("web = %+v, want taken over by git1", a)
	}
	if o, err := e.st.GetOverlay(bg, "web", "prod"); err != nil || o.Source != "git1" {
		t.Errorf("prod = %+v, %v; want source git1", o, err)
	}
	if _, err := e.st.GetOverlay(bg, "web", "dev"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("dev: %v; an overlay of the old name that is not in git is deleted", err)
	}
	if st := e.status(); len(st.Errors) != 0 {
		t.Errorf("errors = %v", st.Errors)
	}
	items, _, err := e.st.ListAudit(bg, store.AuditFilter{Object: "catalog_source/git1"}, store.Page{})
	if err != nil || len(items) != 1 {
		t.Fatalf("audit = %+v, %v", items, err)
	}
	var after struct {
		Addons    []string          `json:"addons"`
		TakenOver map[string]string `json:"taken_over"`
	}
	if err := json.Unmarshal(items[0].AfterRaw, &after); err != nil || !reflect.DeepEqual(after.Addons, []string{"web"}) ||
		!reflect.DeepEqual(after.TakenOver, map[string]string{"web": "old-name"}) {
		t.Errorf("after = %s, %v", items[0].AfterRaw, err)
	}
	if n := e.events("catalog.synced"); n != 1 {
		t.Errorf("catalog.synced = %d, want 1", n)
	}
	// An addon of the API is never taken over.
	if err := e.st.InTx(bg, func(tx *store.Tx) error {
		_, err := tx.CreateAddon(store.Addon{Name: "db", TargetNamespace: "db"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.src.set("r2", merge(folder("web", "", map[string]string{"1.0.0": "default"}, "prod"), folder("db", "", map[string]string{"1": "default"})))
	e.sync()
	if a := e.addon("db"); a.Source != "api" {
		t.Errorf("db = %+v; an API addon is not taken over", a)
	}
}

// A catalog entry with the reserved name of the built-in namespaces chart is
// skipped, and the source errors say why.
func TestSyncSkipsReservedNamespacesAddon(t *testing.T) {
	e := newSyncEnv(t)
	e.src.set("r1", merge(folder("web", "", map[string]string{"1.0.0": "default"}), folder("system-namespaces", "", map[string]string{"0.1.0": "default"})))
	e.sync()
	e.addon("web")
	if _, err := e.st.GetAddon(bg, "system-namespaces"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("system-namespaces: %v, want not found", err)
	}
	st := e.status()
	if len(st.Errors) != 1 || !strings.Contains(st.Errors["system-namespaces"], "system-namespaces is built in; set namespaces.chart in the config to change its chart") {
		t.Errorf("errors = %v", st.Errors)
	}
}
