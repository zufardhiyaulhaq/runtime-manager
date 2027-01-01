package store_test

import (
	"fmt"
	"os"
	"reflect"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// migrateTo runs the first n migrations, as a build that has only those does.
func migrateTo(t *testing.T, s *store.Store, n int) {
	t.Helper()
	storetest.Exec(t, s, `CREATE TABLE schema_migrations (version integer PRIMARY KEY)`)
	for i, name := range store.MigrationNames()[:n] {
		sql, err := os.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, s, string(sql))
		storetest.Exec(t, s, `INSERT INTO schema_migrations VALUES ($1)`, i+1)
	}
}

// An onboarding that is half done when the service is upgraded keeps its
// proof: before this column, the server in the row was the proof.
func TestMigrate0006FillsRecordServers(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t)
	migrateTo(t, s, 5)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	for name, state := range map[string]string{"on": "ONBOARDING", "ready": "READY", "off": "OFFBOARDING", "gone": "OFFBOARDED"} {
		storetest.Exec(t, s, `INSERT INTO clusters (name, env, provider, argocd_instance, argocd_endpoint, auth_strategy, state)
			VALUES ($1, '', '', 'a1', '{"server": "https://10.0.0.1:6443/"}', 'exec', $2)`, name, state)
	}
	storetest.Exec(t, s, `INSERT INTO clusters (name, env, provider, argocd_instance, argocd_endpoint, auth_strategy, state)
		VALUES ('blank', '', '', 'a1', '{}', 'exec', 'ONBOARDING')`)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// Migration 0007 fills ready and off.
	const server = "https://10.0.0.1:6443"
	want := map[string][]string{"on": {server}, "ready": {server}, "off": {server}, "gone": {}, "blank": {}}
	for name, w := range want {
		var got []string
		if err := s.Pool().QueryRow(ctx, `SELECT record_servers FROM clusters WHERE name = $1`, name).Scan(&got); err != nil || !reflect.DeepEqual(got, w) {
			t.Errorf("%s: record_servers = %v, err %v, want %v", name, got, err, w)
		}
	}
}

// The clusters from before migration 0007 have a record that runtime-manager
// made, at the server in the row. Nothing else in the rows changes.
func TestMigrate0007FillsRecordServers(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t)
	migrateTo(t, s, 6)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	const ep, trimmed = `{"server": "https://10.0.0.1:6443//", "ca_data": "Q0E="}`, "https://10.0.0.1:6443"
	want := map[string][]string{}
	add := func(origin, state, endpoint string, list, after []string) {
		name := fmt.Sprintf("c%d", len(want))
		want[name] = after
		storetest.Exec(t, s, `INSERT INTO clusters (name, env, provider, argocd_instance, argocd_endpoint, auth_strategy, origin, state, record_servers, last_error)
			VALUES ($1, '', '', 'a1', $2, 'exec', $3, $4, $5, 'x')`, name, endpoint, origin, state, list)
	}
	none := []string{}
	for _, state := range []string{"ONBOARDING", "READY", "OFFBOARDING", "OFFBOARDED"} {
		filled := none
		if state == "READY" || state == "OFFBOARDING" {
			filled = []string{trimmed}
		}
		add("onboarded", state, ep, none, filled)
		add("adopted", state, ep, none, none)
		for _, blank := range []string{`{}`, `{"server": ""}`, `{"server": null}`, `{"server": "/"}`} {
			add("onboarded", state, blank, none, none)
		}
		other := []string{"https://10.0.0.2:6443"}
		add("onboarded", state, ep, other, other)
	}
	// The others are from later migrations.
	const rest = `SELECT string_agg((to_jsonb(c) - '{record_servers,unfinished,records_forgotten,attempt,auto_install_since,auto_install_errors,env,provider,access_provider,labels}'::text[])::text, ' ' ORDER BY name) FROM clusters c`
	var before, after string
	if err := s.Pool().QueryRow(ctx, rest).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Pool().QueryRow(ctx, rest).Scan(&after); err != nil || before != after {
		t.Errorf("another column changed (err %v)", err)
	}
	for name, w := range want {
		c, err := s.GetCluster(ctx, name)
		if err != nil || !reflect.DeepEqual(c.RecordServers, w) {
			t.Errorf("%s %s at %q: record_servers = %v, err %v, want %v", c.Origin, c.State, c.Endpoint.Server, c.RecordServers, err, w)
		}
	}
}

// READY keeps the proof of which records are ours, and only a live onboarded
// cluster can get a new list.
func TestRecordServersAfterReady(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	upsertOrigin(t, s, "c1", "", store.ClusterOnboarding)
	set := func(servers ...string) error { return s.SetRecordServers(ctx, cluster(t, s, "c1"), servers) }
	forget := func(servers ...string) error {
		return s.InTx(ctx, func(tx *store.Tx) error { return tx.SetRecordServersOffboarding("c1", servers) })
	}
	if err := set("https://10.0.0.1:6443"); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{store.ClusterReady, store.ClusterOffboarding, store.ClusterOffboarded} {
		mustTx(t, s, func(tx *store.Tx) error { _, err := tx.SetClusterState("c1", state); return err })
		if c, _ := s.GetCluster(ctx, "c1"); len(c.RecordServers) != 1 {
			t.Errorf("%s: record_servers = %v, want it kept", state, c.RecordServers)
		}
		// A push may write it only while the cluster lives, and an offboard
		// only while it runs.
		if err := set("https://10.0.0.1:6443"); (err == nil) != (state == store.ClusterReady) {
			t.Errorf("%s: set: %v", state, err)
		}
		if err := forget("https://10.0.0.1:6443"); (err == nil) != (state == store.ClusterOffboarding) {
			t.Errorf("%s: set by an offboard: %v", state, err)
		}
	}
	upsertOrigin(t, s, "c1", "adopted", store.ClusterReady)
	if err := set("https://10.0.0.1:6443"); err == nil {
		t.Error("an adopted cluster got a list")
	}
	upsertOrigin(t, s, "c1", "adopted", store.ClusterOffboarding)
	if err := forget("https://10.0.0.1:6443"); err == nil {
		t.Error("an adopted cluster got a list from its release")
	}
}

// A new url of the ArgoCD instance empties the list of an onboarding that never
// became READY, also while it is offboarded. The list of every other cluster stays.
func TestForgetOnboardingRecords(t *testing.T) {
	t.Parallel()
	const server = "https://10.0.0.1:6443"
	for name, tc := range map[string]struct {
		states []string // the states it goes through after ONBOARDING
		kept   bool
	}{
		"onboarding":               {nil, false},
		"offboard of it":           {[]string{store.ClusterOffboarding}, false},
		"ready":                    {[]string{store.ClusterReady}, true},
		"offboard of a ready one":  {[]string{store.ClusterReady, store.ClusterOffboarding}, true},
		"the next life of the row": {[]string{store.ClusterOffboarding, store.ClusterOffboarded, store.ClusterOnboarding, store.ClusterReady, store.ClusterOffboarding}, true},
	} {
		s := storetest.New(t)
		upsertOrigin(t, s, "c1", "", store.ClusterOnboarding)
		for _, state := range tc.states {
			if state == store.ClusterOnboarding {
				upsertOrigin(t, s, "c1", "", state)
				continue
			}
			mustTx(t, s, func(tx *store.Tx) error { _, err := tx.SetClusterState("c1", state); return err })
		}
		storetest.Exec(t, s, `UPDATE clusters SET record_servers = $1`, []string{server})
		c, _ := s.GetCluster(ctx, "c1")
		mustTx(t, s, func(tx *store.Tx) error { return tx.ForgetOnboardingRecords(c.ArgoCDInstance) })
		if c, _ = s.GetCluster(ctx, "c1"); (len(c.RecordServers) == 1) != tc.kept {
			t.Errorf("%s: record_servers = %v, want it kept: %v", name, c.RecordServers, tc.kept)
		}
	}
}

// During a rollout an older build can onboard a row again, and it does not know the
// column unfinished. The cluster was READY, so a new url keeps the list of its offboard.
func TestUnfinishedAfterOlderBuild(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	upsertOrigin(t, s, "c1", "", store.ClusterOnboarding)
	state := func(state string, unfinished bool) {
		t.Helper()
		mustTx(t, s, func(tx *store.Tx) error {
			c, err := tx.SetClusterState("c1", state)
			if err == nil && c.Unfinished != unfinished {
				t.Errorf("%s: unfinished = %v, want %v", state, c.Unfinished, unfinished)
			}
			return err
		})
	}
	state(store.ClusterOffboarding, true)
	state(store.ClusterOffboarding, true)
	storetest.Exec(t, s, `UPDATE clusters SET state = 'OFFBOARDED'`)
	storetest.Exec(t, s, `UPDATE clusters SET state = 'ONBOARDING'`)
	storetest.Exec(t, s, `UPDATE clusters SET state = 'READY', record_servers = '{https://10.0.0.1:6443}'`)
	state(store.ClusterOffboarding, false)
	mustTx(t, s, func(tx *store.Tx) error { return tx.ForgetOnboardingRecords("a1") })
	if c, _ := s.GetCluster(ctx, "c1"); len(c.RecordServers) != 1 {
		t.Errorf("record_servers = %v, want it kept", c.RecordServers)
	}
}

func TestUpsertClusterResetsRecordServersOfOffboarded(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	upsertOrigin(t, s, "c1", "", store.ClusterOnboarding)
	storetest.Exec(t, s, `UPDATE clusters SET record_servers = '{https://10.0.0.1:6443}' WHERE name = 'c1'`)
	// An ONBOARDING row keeps its list.
	upsertOrigin(t, s, "c1", "", store.ClusterOnboarding)
	got, _ := s.GetCluster(ctx, "c1")
	if len(got.RecordServers) != 1 {
		t.Fatalf("ONBOARDING row: record_servers = %v, want it kept", got.RecordServers)
	}
	mustTx(t, s, func(tx *store.Tx) error { return tx.ForgetOnboardingRecords("a1") })
	if got := upsertOrigin(t, s, "c1", "", store.ClusterOnboarding); !got.RecordsForgotten {
		t.Error("ONBOARDING row: records_forgotten is false, want it kept")
	}
	// The offboard still knows it. After the end nothing does, because an older build
	// does not clear it when it onboards the name again.
	for state, forgotten := range map[string]bool{store.ClusterOffboarding: true, store.ClusterOffboarded: false, store.ClusterReady: false} {
		storetest.Exec(t, s, `UPDATE clusters SET state = 'ONBOARDING', records_forgotten = true WHERE name = 'c1'`)
		mustTx(t, s, func(tx *store.Tx) error {
			c, err := tx.SetClusterState("c1", state)
			if err == nil && c.RecordsForgotten != forgotten {
				t.Errorf("%s: records_forgotten = %v, want %v", state, c.RecordsForgotten, forgotten)
			}
			return err
		})
	}
	// An OFFBOARDED row starts a new life with an empty list. Here an older build
	// ended the one before.
	storetest.Exec(t, s, `UPDATE clusters SET state = 'OFFBOARDED', record_servers = '{https://10.0.0.1:6443}', records_forgotten = true WHERE name = 'c1'`)
	got = upsertOrigin(t, s, "c1", "adopted", store.ClusterOnboarding)
	if len(got.RecordServers) != 0 || got.RecordsForgotten {
		t.Fatalf("OFFBOARDED row: record_servers = %v, records_forgotten = %v, want none", got.RecordServers, got.RecordsForgotten)
	}
}

// A push saves its servers only in the row that its own call wrote.
func TestSetRecordServersOfOtherAttempt(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	old := upsertOrigin(t, s, "c1", "", store.ClusterOnboarding)
	if err := s.SetRecordServers(ctx, old, []string{"https://10.0.0.1:6443"}); err != nil {
		t.Fatal(err)
	}
	now := upsertOrigin(t, s, "c1", "", store.ClusterOnboarding)
	if old.Onboards(now) || !now.Onboards(now) {
		t.Error("the 2 rows have the same attempt")
	}
	if err := s.SetRecordServers(ctx, old, nil); err == nil {
		t.Error("an older attempt saved its servers")
	}
	if err := s.SetRecordServers(ctx, now, nil); err != nil {
		t.Error(err)
	}
}
