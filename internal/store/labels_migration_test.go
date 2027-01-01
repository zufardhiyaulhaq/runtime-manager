package store_test

import (
	"maps"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// A cluster from before migration 0013 keeps its env and provider as labels. A
// label that is there already wins: it is what the selectors matched.
func TestMigrate0013KeepsEnvAndProviderAsLabels(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t)
	migrateTo(t, s, 12)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	storetest.Exec(t, s, `INSERT INTO clusters (name, env, provider, labels, argocd_instance, auth_strategy, state) VALUES
		('both',  'prod', 'kind', '{"team": "x"}',   'a1', 'exec', 'READY'),
		('label', 'prod', '',     '{"env": "stg"}',  'a1', 'exec', 'READY'),
		('blank', 'prod', '',     '{"env": ""}',     'a1', 'exec', 'READY'),
		('none',  '',     '',     '{}',              'a1', 'exec', 'READY')`)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]map[string]string{
		"both":  {"team": "x", "env": "prod", "provider": "kind"},
		"label": {"env": "stg"},
		"blank": {"env": ""},
		"none":  {},
	} {
		c, err := s.GetCluster(ctx, name)
		if err != nil || !maps.Equal(c.Labels, want) {
			t.Errorf("%s: labels = %v, err %v, want %v", name, c.Labels, err, want)
		}
	}
	var n int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema()
		AND table_name = 'clusters' AND column_name IN ('env', 'provider', 'access_provider')`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d of the removed columns are there, err %v", n, err)
	}
}
