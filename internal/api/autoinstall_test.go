package api_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// breakInstalls makes the database refuse each new instance that matches when, as when
// it goes away right after READY. It returns the repair.
func (h *harness) breakInstalls(when string) (repair func()) {
	h.t.Helper()
	h.exec(`CREATE OR REPLACE FUNCTION break_installs() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'secret-db-detail'; END $$`)
	h.exec(`CREATE TRIGGER break_installs BEFORE INSERT ON instances FOR EACH ROW WHEN (` + when + `) EXECUTE FUNCTION break_installs()`)
	return func() { h.t.Helper(); h.exec(`DROP TRIGGER break_installs ON instances`) }
}

// cutShort leaves c1 READY with the automatic install of addon a not done, as a crash
// right after READY does.
func cutShort(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", ""})
	repair := h.breakInstalls("NEW.cluster = 'c1'")
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r.Code != 201 || r.json(t)["state"] != "READY" {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	ai := autoInstalls(t, r)
	if len(ai) != 1 || ai[0]["addon"] != "a" || ai[0]["error"] == nil {
		t.Fatalf("auto_installs = %v", ai)
	}
	if s := fmt.Sprint(ai[0]["error"]); strings.Contains(s, "secret-db-detail") || !strings.Contains(s, "again") {
		t.Errorf("error = %q, want one that says what happens next, without the text of the database", s)
	}
	repair()
	return h
}

// age makes the READY of every cluster older by d.
func (h *harness) age(d string) {
	h.t.Helper()
	h.exec(`UPDATE clusters SET auto_install_since = auto_install_since - $1::interval`, d)
}

func (h *harness) pendingInstalls() int {
	return h.count(`SELECT count(*) FROM clusters WHERE auto_install_since IS NOT NULL`)
}

func (h *harness) wantInstalledOnce(actor string) {
	h.t.Helper()
	if n := h.count(`SELECT count(*) FROM instances WHERE instance = 'a' AND desired`); n != 1 {
		h.t.Errorf("%d instances of a, want 1", n)
	}
	if n := h.count(`SELECT count(*) FROM operations WHERE kind = 'install'`); n != 1 {
		h.t.Errorf("%d install Operations, want 1", n)
	}
	if n := h.count(`SELECT count(*) FROM operations WHERE kind = 'install' AND actor = '` + actor + `'`); n != 1 {
		h.t.Errorf("%d install Operations of %s, want 1", n, actor)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE action = 'auto-install-failed'`); n != 0 {
		h.t.Errorf("%d audit rows of failed installs, want 0", n)
	}
}

// failedInstalls is auto_install_errors of c1 in the answer of one cluster, and the
// same in the list.
func (h *harness) failedInstalls() []any {
	h.t.Helper()
	one, ok := h.do("GET", "/v1/clusters/c1", nil).json(h.t)["auto_install_errors"].([]any)
	if !ok {
		h.t.Fatal("the cluster has no auto_install_errors")
	}
	items := h.do("GET", "/v1/clusters", nil).json(h.t)["items"].([]any)
	if list := items[0].(map[string]any)["auto_install_errors"]; fmt.Sprint(list) != fmt.Sprint(one) {
		h.t.Errorf("the list has %v, the cluster %v", list, one)
	}
	return one
}

func TestAutoInstallsFinishedBySameCall(t *testing.T) {
	h := cutShort(t)
	if got := h.failedInstalls(); len(got) != 0 {
		t.Errorf("auto_install_errors = %v: these installs are not finished, they did not fail", got)
	}
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if ai := autoInstalls(t, r); r.Code != 200 || len(ai) != 1 || ai[0]["operation_id"] == nil {
		t.Fatalf("same call: %d %s", r.Code, r.Body)
	}
	r = h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if ai := autoInstalls(t, r); r.Code != 200 || len(ai) != 0 {
		t.Errorf("third call: %d %s", r.Code, r.Body)
	}
	h.wantInstalledOnce("token:admin")
	if n := h.pendingInstalls(); n != 0 {
		t.Errorf("%d clusters wait for their installs", n)
	}
}

func TestAutoInstallsFinishedByLeader(t *testing.T) {
	h := cutShort(t)
	h.startReconciler(config.Reconcile{})
	h.age("2 minutes")
	time.Sleep(300 * time.Millisecond)
	if n := h.count(`SELECT count(*) FROM instances`); n != 0 {
		t.Errorf("the leader installed while the onboard call can still run")
	}
	h.age("2 minutes")
	eventually(t, 5*time.Second, "the installs of the leader", func() bool { return h.pendingInstalls() == 0 })
	h.wantInstalledOnce("system:auto-install")
}

// An addon that a run before did install, or that a person did under another name, is
// not installed again.
func TestAutoInstallsAddOnlyWhatIsMissing(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", ""}, [4]string{"b", "env=prod", "a", ""})
	repair := h.breakInstalls("NEW.cluster = 'c1'")
	h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	repair()
	if r := put(h, "mine", map[string]any{"addon": "a"}); r.Code != 201 {
		t.Fatalf("put: %d %s", r.Code, r.Body)
	}
	ai := autoInstalls(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")))
	if len(ai) != 1 || ai[0]["addon"] != "b" || ai[0]["error"] != nil {
		t.Errorf("auto_installs = %v, want b only", ai)
	}
}

// The errors that name no addon are never the end of the installs.
func TestAutoInstallsAfterListFailed(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", ""})
	h.exec(`ALTER TABLE addons RENAME COLUMN install_selector TO gone`)
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if ai := autoInstalls(t, r); r.Code != 201 || len(ai) != 1 || ai[0]["error"] == nil || strings.Contains(r.Body.String(), "install_selector") {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.exec(`ALTER TABLE addons RENAME COLUMN gone TO install_selector`)
	if got := h.failedInstalls(); len(got) != 0 {
		t.Errorf("auto_install_errors = %v", got)
	}
	h.startReconciler(config.Reconcile{})
	h.age("4 minutes")
	eventually(t, 5*time.Second, "the installs of the leader", func() bool { return h.pendingInstalls() == 0 })
	h.wantInstalledOnce("system:auto-install")
}

// A cluster whose installs fail each time does not stop the others.
func TestAutoInstallsOfOtherClusterGoOn(t *testing.T) {
	h := cutShort(t)
	h.breakInstalls("NEW.cluster = 'c1'")
	b := onboardBody("c2", "a1")
	b["argocd_endpoint"] = map[string]any{"server": otherServer}
	if r := h.do("POST", "/v1/clusters", b); r.Code != 201 {
		t.Fatalf("onboard c2: %d %s", r.Code, r.Body)
	}
	h.exec(`DELETE FROM operations`)
	h.exec(`DELETE FROM instances`)
	h.exec(`UPDATE clusters SET auto_install_since = now() WHERE name = 'c2'`)
	h.startReconciler(config.Reconcile{})
	h.age("4 minutes")
	eventually(t, 5*time.Second, "the installs on c2", func() bool {
		return h.count(`SELECT count(*) FROM clusters WHERE name = 'c2' AND auto_install_since IS NULL`) == 1
	})
	h.wantInstalledOnce("system:auto-install")
	if n := h.pendingInstalls(); n != 1 {
		t.Errorf("%d clusters wait, want c1", n)
	}
}

func TestAutoInstallFailureShown(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", "1.30"}, [4]string{"c", "env=prod", "", ""})
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	const text = "Kubernetes version is not known yet"
	check := func(where string, errs any) {
		t.Helper()
		l, _ := errs.([]any)
		if len(l) != 1 || l[0].(map[string]any)["addon"] != "a" || !strings.Contains(fmt.Sprint(l[0]), text) {
			t.Errorf("%s: auto_install_errors = %v", where, errs)
		}
	}
	check("the answer", r.json(t)["auto_install_errors"])
	check("the cluster", any(h.failedInstalls()))
	if got := etag(h.do("GET", "/v1/clusters/c1", nil)); got != etag(r) {
		t.Errorf("ETag %s, the answer had %s", got, etag(r))
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE action = 'auto-install-failed' AND object_kind = 'cluster' AND object_key = 'c1'
		AND actor = 'token:admin' AND after->>'addon' = 'a' AND after->>'error' LIKE '%` + text + `%'`); n != 1 {
		t.Errorf("%d audit rows, want 1", n)
	}
	if n := strings.Count(h.logs.String(), "automatic install failed"); n != 1 {
		t.Errorf("%d log lines, want 1", n)
	}

	// Nothing retries it, also when it would work now.
	h.exec(`UPDATE clusters SET k8s_version = '1.31'`)
	h.startReconciler(config.Reconcile{})
	if ai := autoInstalls(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))); len(ai) != 0 {
		t.Errorf("a repeat call: auto_installs = %v", ai)
	}
	time.Sleep(300 * time.Millisecond)
	check("later", any(h.failedInstalls()))

	// A person installs it, under a name of their own. The entry goes away for good.
	if r := put(h, "mine", map[string]any{"addon": "a"}); r.Code != 201 {
		t.Fatalf("put: %d %s", r.Code, r.Body)
	}
	if got := h.failedInstalls(); len(got) != 0 {
		t.Errorf("after the install: auto_install_errors = %v", got)
	}
	i := h.do("GET", "/v1/clusters/c1/instances/mine", nil)
	if r := h.do("DELETE", "/v1/clusters/c1/instances/mine", nil, "If-Match", etag(i)); r.Code != 202 {
		t.Fatalf("uninstall: %d %s", r.Code, r.Body)
	}
	if got := h.failedInstalls(); len(got) != 0 {
		t.Errorf("after the uninstall: auto_install_errors = %v", got)
	}
}

// lastingError leaves c1 READY with addon a refused, b with an error of the database
// that lasts, and c that depends on b. a would work from now on.
func lastingError(t *testing.T) (h *harness, repair func()) {
	t.Helper()
	h = newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", "1.30"}, [4]string{"b", "env=prod", "", ""}, [4]string{"c", "env=prod", "b", ""})
	repair = h.breakInstalls("NEW.addon = 'b'")
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if ai := autoInstalls(t, r); r.Code != 201 || len(ai) != 3 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	if l, _ := r.json(t)["auto_install_errors"].([]any); len(l) != 1 {
		t.Errorf("the answer: auto_install_errors = %v, want a", l)
	}
	h.wantFailedInstalls("a")
	h.exec(`UPDATE clusters SET k8s_version = '1.31'`)
	return h, repair
}

// wantFailedInstalls fails unless the failed installs of c1 are these, each with one audit row
// and one log line.
func (h *harness) wantFailedInstalls(addons ...string) {
	h.t.Helper()
	got := []string{}
	for _, f := range h.failedInstalls() {
		got = append(got, fmt.Sprint(f.(map[string]any)["addon"]))
	}
	if !slices.Equal(got, addons) {
		h.t.Errorf("auto_install_errors has %v, want %v", got, addons)
	}
	for _, a := range addons {
		if n := h.count(`SELECT count(*) FROM audit_log WHERE action = 'auto-install-failed' AND after->>'addon' = $1`, a); n != 1 {
			h.t.Errorf("%d audit rows for %s, want 1", n, a)
		}
		if n := strings.Count(h.logs.String(), `msg="automatic install failed" cluster=c1 addon=`+a+" "); n != 1 {
			h.t.Errorf("%d log lines for %s, want 1", n, a)
		}
	}
}

// waitTries waits until the leader tried the installs 2 more times.
func (h *harness) waitTries() {
	h.t.Helper()
	tries := func() int { return strings.Count(h.logs.String(), "automatic installs not finished") }
	from := tries()
	eventually(h.t, 5*time.Second, "2 more tries", func() bool { return tries() >= from+2 })
}

func TestAutoInstallLastingErrorHidesNoOther(t *testing.T) {
	h, _ := lastingError(t)
	h.startReconciler(config.Reconcile{})
	h.age("30 minutes")
	h.waitTries()
	h.wantFailedInstalls("a")
	if n := h.count(`SELECT count(*) FROM instances`); n != 0 {
		t.Errorf("%d instances: a was tried again", n)
	}
	h.age("31 minutes")
	eventually(t, 5*time.Second, "the end of the wait", func() bool { return h.pendingInstalls() == 0 })
	h.wantFailedInstalls("a", "b", "c")
	got := fmt.Sprint(h.failedInstalls())
	if strings.Contains(got, "secret-db-detail") || strings.Contains(got, "tries it again") || !strings.Contains(got, "depends on \"b\"") {
		t.Errorf("auto_install_errors = %s", got)
	}
	if n := h.count(`SELECT count(*) FROM instances`); n != 0 {
		t.Errorf("%d instances", n)
	}
}

func TestAutoInstallShortErrorLeavesNoEntry(t *testing.T) {
	h, repair := lastingError(t)
	h.startReconciler(config.Reconcile{})
	h.age("4 minutes")
	h.waitTries()
	repair()
	eventually(t, 5*time.Second, "the installs", func() bool { return h.pendingInstalls() == 0 })
	h.wantFailedInstalls("a")
	if n := h.count(`SELECT count(*) FROM instances WHERE desired AND instance IN ('b', 'c')`); n != 2 || h.count(`SELECT count(*) FROM instances`) != 2 {
		t.Errorf("%d of b and c are installed, want these 2 only", n)
	}
}

// A person did the failed install and took it away again, while another one waits. The
// entry is not shown any more, and the addon still does not come back by itself.
func TestAutoInstallNotRetriedAfterUninstall(t *testing.T) {
	h, repair := lastingError(t)
	if r := put(h, "mine", map[string]any{"addon": "a"}); r.Code != 201 {
		t.Fatalf("put: %d %s", r.Code, r.Body)
	}
	i := h.do("GET", "/v1/clusters/c1/instances/mine", nil)
	if r := h.do("DELETE", "/v1/clusters/c1/instances/mine", nil, "If-Match", etag(i)); r.Code != 202 {
		t.Fatalf("uninstall: %d %s", r.Code, r.Body)
	}
	repair()
	ai := autoInstalls(t, h.do("POST", "/v1/clusters", onboardBody("c1", "a1")))
	if len(ai) != 2 || ai[0]["addon"] != "b" || ai[1]["addon"] != "c" {
		t.Errorf("auto_installs = %v, want b and c", ai)
	}
	if n := h.pendingInstalls(); n != 0 {
		t.Error("the cluster still waits")
	}
}

// Without the list of addons, nobody knows what failed. So the wait has no end.
func TestAutoInstallsWaitForList(t *testing.T) {
	h := cutShort(t)
	h.exec(`ALTER TABLE addons RENAME COLUMN install_selector TO gone`)
	h.startReconciler(config.Reconcile{})
	h.age("2 hours")
	h.waitTries()
	if n := h.pendingInstalls(); n != 1 {
		t.Error("the cluster does not wait any more")
	}
	h.wantFailedInstalls()
}

// Somebody takes the name of the addon for another one while the installs run.
func TestAutoInstallNameTaken(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", ""}, [4]string{"x", "", "", ""})
	release := h.hold("overlays")
	out := async(func() resp { return h.do("POST", "/v1/clusters", onboardBody("c1", "a1")) })
	h.waitHeld(1)
	h.exec(`INSERT INTO instances (cluster, instance, addon, namespace, version, desired) VALUES ('c1', 'a', 'x', 'x', '1.0.0', true)`)
	release()
	if ai := autoInstalls(t, <-out); len(ai) != 1 || !strings.Contains(fmt.Sprint(ai[0]["error"]), "addon x") {
		t.Errorf("auto_installs = %v, want an error that names addon x", ai)
	}
	h.wantFailedInstalls("a")
}

// Nobody can install an addon that is not in the catalog any more.
func TestAutoInstallFailureOfDeletedAddon(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", "1.30"})
	h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if got := h.failedInstalls(); len(got) != 1 {
		t.Fatalf("auto_install_errors = %v", got)
	}
	if err := h.store.InTx(context.Background(), func(tx *store.Tx) error {
		return tx.Exec(`WITH v AS (DELETE FROM addon_versions WHERE addon = 'a') DELETE FROM addons WHERE name = 'a'`)
	}); err != nil {
		t.Fatal(err)
	}
	if got := h.failedInstalls(); len(got) != 0 {
		t.Errorf("auto_install_errors = %v", got)
	}
}

// Viewers see the error, so it names the field and never its value.
func TestAutoInstallErrorHasNoValue(t *testing.T) {
	for name, values := range map[string]map[string]any{
		"schema":   {"password": "hunter2"},
		"template": {"password": "hunter2 {{ printf }}"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			h.selectorCatalog([4]string{"a", "env=prod", "", ""})
			h.exec(`UPDATE addon_versions SET values_schema = '{"properties": {"password": {"pattern": "^[A-Z]+$"}}}'`)
			if r := h.do("POST", "/v1/addons/a/overlays", map[string]any{"name": "o", "selector": "env=prod", "values": values}); r.Code != 201 {
				t.Fatalf("overlay: %d %s", r.Code, r.Body)
			}
			r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
			got := fmt.Sprint(h.failedInstalls())
			if !strings.Contains(got, "password") {
				t.Errorf("auto_install_errors = %s, want the name of the field", got)
			}
			audit := h.do("GET", "/v1/audit?object=cluster/c1", nil).Body.String()
			for where, s := range map[string]string{"answer": r.Body.String(), "cluster": got, "audit": audit, "log": h.logs.String()} {
				if strings.Contains(s, "hunter2") {
					t.Errorf("the %s has the value: %s", where, s)
				}
			}
		})
	}
}

// hold locks table until the returned func runs, so a call stops where it uses it.
func (h *harness) hold(table string) (release func()) {
	h.t.Helper()
	tx, err := h.store.Pool().Begin(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := tx.Exec(context.Background(), `LOCK TABLE `+table+` IN ACCESS EXCLUSIVE MODE`); err != nil {
		h.t.Fatal(err)
	}
	release = func() { _ = tx.Rollback(context.Background()) }
	h.t.Cleanup(release)
	return release
}

func (h *harness) waitHeld(n int) {
	h.t.Helper()
	eventually(h.t, 5*time.Second, "the calls that wait", func() bool {
		return h.count(`SELECT count(*) FROM pg_locks l JOIN pg_class c ON c.oid = l.relation WHERE NOT l.granted AND c.relnamespace = current_schema()::regnamespace`) == n
	})
}

// 2 runs at the same time are possible when the first one lost its lock.
func TestAutoInstallsTwoRunsAtOnce(t *testing.T) {
	h := cutShort(t)
	same := func() resp { return h.do("POST", "/v1/clusters", onboardBody("c1", "a1")) }
	release := h.hold("overlays")
	one := async(same)
	h.waitHeld(1)
	h.loseLock()
	two := async(same)
	h.waitHeld(2)
	release()
	n := 0
	for _, r := range []resp{<-one, <-two} {
		for _, ai := range autoInstalls(t, r) {
			if ai["error"] != nil {
				t.Errorf("a false error: %v", ai)
			}
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d installs in the 2 answers, want 1", n)
	}
	h.wantInstalledOnce("token:admin")
}

// A run that lost its lock does not touch a cluster that got the name after it.
func TestAutoInstallsOfOlderLife(t *testing.T) {
	for name, after := range map[string]string{
		"offboarded":      `UPDATE clusters SET state = 'OFFBOARDED'`,
		"onboarded again": `UPDATE clusters SET state = 'READY', auto_install_since = now(), attempt = gen_random_uuid()`,
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			h.selectorCatalog([4]string{"a", "env=prod", "", ""}, [4]string{"bad", "env=prod", "", "1.30"})
			release := h.hold("overlays")
			out := async(func() resp { return h.do("POST", "/v1/clusters", onboardBody("c1", "a1")) })
			h.waitHeld(1)
			h.loseLock()
			h.exec(`UPDATE clusters SET state = 'OFFBOARDED'`)
			h.exec(after)
			pending := h.pendingInstalls()
			release()
			r := <-out
			for _, ai := range autoInstalls(t, r) {
				if ai["error"] == nil {
					t.Errorf("installed: %v", ai)
				}
			}
			if n := h.count(`SELECT count(*) FROM instances`); n != 0 {
				t.Errorf("%d instances on the other cluster", n)
			}
			if n := h.count(`SELECT count(*) FROM clusters WHERE auto_install_errors <> '[]'`) + h.count(`SELECT count(*) FROM audit_log WHERE action = 'auto-install-failed'`); n != 0 {
				t.Error("the run wrote its errors to the other cluster")
			}
			if n := h.pendingInstalls(); n != pending {
				t.Errorf("%d clusters wait for installs, want %d", n, pending)
			}
		})
	}
}

// An offboard ends the installs that wait, and the next cluster with the name starts
// with nothing of the old one.
func TestOffboardEndsAutoInstalls(t *testing.T) {
	h := cutShort(t)
	h.exec(`UPDATE clusters SET auto_install_errors = '[{"addon": "a", "error": "old", "at": "2026-12-01T00:00:00Z"}]'`)
	h.age("4 minutes")
	op := h.offboardOp(h.offboard("c1", ""))
	if n := h.pendingInstalls(); n != 0 {
		t.Error("the installs still wait while the cluster is OFFBOARDING")
	}
	h.startReconciler(config.Reconcile{})
	h.waitOp(op, store.OpSucceeded)
	if n := h.count(`SELECT count(*) FROM instances`); n != 0 {
		t.Errorf("%d instances", n)
	}
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if got := h.failedInstalls(); r.Code != 201 || len(got) != 0 {
		t.Errorf("onboard again: %d, auto_install_errors = %v", r.Code, got)
	}
	h.wantInstalledOnce("token:admin")
}

// mode=orphan leaves the objects of an addon on the cluster. So the next cluster with the
// name does not get it by itself, whatever the name of the instance was.
func TestAutoInstallLeavesOutAddonFromBeforeOffboard(t *testing.T) {
	for _, name := range []string{"a", "mine"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			h.selectorCatalog([4]string{"a", "env=dev", "", ""})
			h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
			if r := put(h, name, map[string]any{"addon": "a"}); r.Code != 201 {
				t.Fatalf("put: %d %s", r.Code, r.Body)
			}
			h.startReconciler(config.Reconcile{})
			h.waitOp(h.offboardOp(h.offboard("c1", "orphan")), store.OpSucceeded)
			h.exec(`UPDATE addons SET install_selector = 'env=prod'`)
			r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
			if ai := autoInstalls(t, r); r.Code != 201 || len(ai) != 0 {
				t.Errorf("onboard again: %d, auto_installs = %v, want none", r.Code, ai)
			}
			h.wantFailedInstalls()
		})
	}
}

func TestAdoptedClusterHasNoAutoInstalls(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", ""})
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	if n := h.pendingInstalls(); n != 0 {
		t.Error("an adopted cluster waits for installs")
	}
}
