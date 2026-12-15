package store_test

import (
	"context"
	"maps"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func TestSummaryEmpty(t *testing.T) {
	s := storetest.New(t)
	got, err := s.Summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Clusters == nil || len(got.Clusters) != 0 || got.Instances == nil || len(got.Instances) != 0 {
		t.Errorf("maps = %#v %#v, want empty, not nil", got.Clusters, got.Instances)
	}
	if got.Operations != (store.OperationCounts{}) {
		t.Errorf("operations = %+v, want zeros", got.Operations)
	}
}

func TestSummaryCounts(t *testing.T) {
	s := storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	for _, c := range [][2]string{{"c1", "READY"}, {"c2", "READY"}, {"c3", "ONBOARDING"}, {"c4", "OFFBOARDED"}} {
		storetest.Exec(t, s, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ($1, 'a1', 'serviceaccount-token', $2)`, c[0], c[1])
	}
	storetest.Exec(t, s, `INSERT INTO addons (name, target_namespace) VALUES ('a', 'ns')`)
	// 2 Healthy, 1 Degraded, 2 with an empty health, one of them on the OFFBOARDED cluster.
	for _, i := range [][3]string{{"c1", "i1", "Healthy"}, {"c1", "i2", "Degraded"}, {"c2", "i1", "Healthy"}, {"c2", "i2", ""}, {"c4", "i1", ""}} {
		storetest.Exec(t, s, `INSERT INTO instances (cluster, instance, addon, namespace, version, health) VALUES ($1, $2, 'a', 'ns', '1', $3)`, i[0], i[1], i[2])
	}
	op := func(state, finished string) {
		storetest.Exec(t, s, `INSERT INTO operations (kind, cluster, state, created_at, finished_at)
			VALUES ('apply', 'c1', $1, now() - interval '40 hours', CASE WHEN $2 = '' THEN NULL ELSE now() - $2::interval END)`, state, finished)
	}
	op("RUNNING", "")
	op("RUNNING", "")
	op("WAITING_APPROVAL", "")
	op("FAILED", "1 hour")
	op("FAILED", "30 hours") // too old
	op("SUCCEEDED", "1 hour")

	got, err := s.Summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantC := map[string]int64{"READY": 2, "ONBOARDING": 1, "OFFBOARDED": 1}
	wantI := map[string]int64{"Healthy": 2, "Degraded": 1, "unknown": 2}
	for k, v := range wantC {
		if got.Clusters[k] != v {
			t.Errorf("clusters[%s] = %d, want %d", k, got.Clusters[k], v)
		}
	}
	for k, v := range wantI {
		if got.Instances[k] != v {
			t.Errorf("instances[%s] = %d, want %d", k, got.Instances[k], v)
		}
	}
	if len(got.Clusters) != 3 || len(got.Instances) != 3 {
		t.Errorf("maps = %v %v", got.Clusters, got.Instances)
	}
	if want := (store.OperationCounts{Running: 2, WaitingApproval: 1, Failed24h: 1}); got.Operations != want {
		t.Errorf("operations = %+v, want %+v", got.Operations, want)
	}
}

// An ArgoCD that is down leaves the last health in the row. The summary must not show
// it, and it does not count an addon that is uninstalled.
func TestSummaryInstancesShowWhatIsKnown(t *testing.T) {
	s := storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('a1', 'https://argocd.example.com')`)
	storetest.Exec(t, s, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ('c1', 'a1', 'serviceaccount-token', 'READY')`)
	storetest.Exec(t, s, `INSERT INTO addons (name, target_namespace) VALUES ('a', 'ns')`)
	for _, i := range []struct {
		name, state, health  string
		desired              bool
		generation, observed int
	}{
		{"ready", "READY", "Healthy", true, 1, 1},
		{"down", "UNKNOWN", "Healthy", true, 1, 1},
		{"down-degraded", "UNKNOWN", "Degraded", true, 2, 1},
		{"argocd-says-unknown", "READY", "Unknown", true, 1, 1},
		{"new", "PENDING", "", true, 1, 0},
		{"uninstall-runs", "APPLYING", "Healthy", false, 2, 1},
		{"uninstall-unknown", "UNKNOWN", "Healthy", false, 2, 1},
		{"uninstalled", "DISABLED", "", false, 2, 2},
		{"uninstalled-old-health", "DISABLED", "Healthy", false, 2, 2},
	} {
		storetest.Exec(t, s, `INSERT INTO instances (cluster, instance, addon, namespace, version, state, health, desired, generation, observed_generation)
			VALUES ('c1', $1, 'a', 'ns', '1', $2, $3, $4, $5, $6)`, i.name, i.state, i.health, i.desired, i.generation, i.observed)
	}
	got, err := s.Summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"Healthy": 2, "unknown": 5}; !maps.Equal(got.Instances, want) {
		t.Errorf("instances = %v, want %v", got.Instances, want)
	}
	// depends_on reads the column, so it stays as it was.
	i, err := s.GetInstance(context.Background(), "c1", "down")
	if err != nil || i.Health != "Healthy" {
		t.Errorf("health of the row = %q, %v", i.Health, err)
	}
}
