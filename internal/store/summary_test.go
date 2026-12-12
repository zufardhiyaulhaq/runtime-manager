package store_test

import (
	"context"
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
