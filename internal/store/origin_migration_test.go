package store_test

import (
	"os"
	"reflect"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// An onboarding that is half done when the service is upgraded keeps its
// proof: before this column, the server in the row was the proof.
func TestMigrate0006FillsRecordServers(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t)
	storetest.Exec(t, s, `CREATE TABLE schema_migrations (version integer PRIMARY KEY)`)
	for i, name := range store.MigrationNames()[:5] {
		sql, err := os.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, s, string(sql))
		storetest.Exec(t, s, `INSERT INTO schema_migrations VALUES ($1)`, i+1)
	}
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
	want := map[string][]string{"on": {"https://10.0.0.1:6443"}, "ready": {}, "off": {}, "gone": {}, "blank": {}}
	for name, w := range want {
		var got []string
		if err := s.Pool().QueryRow(ctx, `SELECT record_servers FROM clusters WHERE name = $1`, name).Scan(&got); err != nil || !reflect.DeepEqual(got, w) {
			t.Errorf("%s: record_servers = %v, err %v, want %v", name, got, err, w)
		}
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
	// An OFFBOARDED row starts a new life with an empty list.
	storetest.Exec(t, s, `UPDATE clusters SET state = 'OFFBOARDED' WHERE name = 'c1'`)
	upsertOrigin(t, s, "c1", "adopted", store.ClusterOnboarding)
	got, _ = s.GetCluster(ctx, "c1")
	if len(got.RecordServers) != 0 {
		t.Fatalf("OFFBOARDED row: record_servers = %v, want empty", got.RecordServers)
	}
}
