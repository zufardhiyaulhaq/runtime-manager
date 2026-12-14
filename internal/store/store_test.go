package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

var ctx = context.Background()

func TestMigrateIdempotent(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if want := len(store.MigrationNames()); n != want {
		t.Errorf("schema_migrations rows = %d, want %d", n, want)
	}
}

func TestMigrateConcurrent(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t)
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() { errs <- s.Migrate(ctx) }()
	}
	for i := 0; i < 4; i++ {
		if err := <-errs; err != nil {
			t.Errorf("concurrent Migrate: %v", err)
		}
	}
}

func TestMigrationNumbersUnique(t *testing.T) {
	seen := map[string]string{}
	for _, n := range store.MigrationNames() {
		num, _, ok := strings.Cut(n, "_")
		if !ok {
			t.Errorf("%s has no numeric prefix", n)
		}
		if other, dup := seen[num]; dup {
			t.Errorf("%s and %s share number %s", other, n, num)
		}
		seen[num] = n
	}
	if len(seen) == 0 {
		t.Fatal("no migrations embedded")
	}
}

func TestOneDefaultVersionPerAddon(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO addons (name, target_namespace) VALUES ('a', 'ns')`)
	storetest.Exec(t, s, `INSERT INTO addon_versions (addon, version, artifact, status) VALUES ('a', '1', '{}', 'default')`)
	_, err := s.Pool().Exec(ctx, `INSERT INTO addon_versions (addon, version, artifact, status) VALUES ('a', '2', '{}', 'default')`)
	if err == nil || !strings.Contains(err.Error(), "unique") {
		t.Fatalf("err = %v, want unique violation", err)
	}
}

func TestNotifyOnInstanceWrite(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('notify-a1', 'https://argocd.example.com')`)
	storetest.Exec(t, s, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ('c1', 'notify-a1', 'serviceaccount-token', 'READY')`)
	storetest.Exec(t, s, `INSERT INTO addons (name, target_namespace) VALUES ('a', 'ns')`)

	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `LISTEN runtime_manager`); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, s, `INSERT INTO instances (cluster, instance, addon, namespace, version) VALUES ('c1', 'a', 'a', 'ns', '1')`)

	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		n, err := conn.WaitForNotification(wctx)
		if err != nil {
			t.Fatalf("no notification with payload notify-a1: %v", err)
		}
		if n.Payload == "notify-a1" {
			return
		}
	}
}

func TestLockClusterExclusive(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	unlock, err := s.LockCluster(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LockCluster(ctx, "c1"); err != store.ErrBusy {
		t.Fatalf("second lock: %v, want ErrBusy", err)
	}
	other, err := s.LockCluster(ctx, "c2")
	if err != nil {
		t.Fatalf("other name: %v", err)
	}
	other()
	unlock()
	again, err := s.LockCluster(ctx, "c1")
	if err != nil {
		t.Fatalf("after unlock: %v", err)
	}
	again()
}

// TestLockClusterDoesNotUseMainPool: locks live on their own pool, so many
// held locks neither block the main pool nor wait for it.
func TestLockClusterDoesNotUseMainPool(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	var unlocks []func()
	defer func() {
		for _, u := range unlocks {
			u()
		}
	}()
	for i := 0; i < 8; i++ {
		u, err := s.LockCluster(ctx, "held-"+string(rune('a'+i)))
		if err != nil {
			t.Fatalf("lock %d: %v", i, err)
		}
		unlocks = append(unlocks, u)
	}
	start := time.Now()
	if _, err := s.LockCluster(ctx, "ninth"); !errors.Is(err, store.ErrBusy) {
		t.Fatalf("ninth lock: %v, want ErrBusy", err)
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("ninth lock took %s", d)
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, _, err := s.ListClusters(rctx, store.ClusterFilter{}, store.Page{}); err != nil {
		t.Fatalf("main pool read while locks are held: %v", err)
	}
}

// The workers do not wake for a change of record_servers alone. It is written
// in the middle of a move, and a worker that looks at the cluster then takes
// its lock: the next call of the user would get 409.
func TestRecordServersDoNotNotify(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	storetest.Exec(t, s, `INSERT INTO argocd_instances (name, url) VALUES ('notify-a2', 'https://argocd.example.com')`)
	storetest.Exec(t, s, `INSERT INTO clusters (name, argocd_instance, auth_strategy, state) VALUES ('c1', 'notify-a2', 'serviceaccount-token', 'READY')`)
	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `LISTEN runtime_manager`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRecordServers(ctx, cluster(t, s, "c1"), []string{"https://10.0.0.1:6443"}); err != nil {
		t.Fatal(err)
	}
	// These wake them: an error, a new state, and the last one marks the end.
	if err := s.SetClusterError(ctx, "c1", "x"); err != nil {
		t.Fatal(err)
	}
	mustTx(t, s, func(tx *store.Tx) error { _, err := tx.SetClusterState("c1", store.ClusterOffboarding); return err })
	if err := s.Notify(ctx, "the end of notify-a2"); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for woken := 0; ; {
		n, err := conn.WaitForNotification(wctx)
		if err != nil {
			t.Fatal(err)
		}
		switch n.Payload { // the channel is shared with other tests
		case "notify-a2":
			woken++
		case "the end of notify-a2":
			if woken != 2 {
				t.Errorf("the workers woke %d times, want 2", woken)
			}
			return
		}
	}
}

// The reconciler holds connections while it waits for ArgoCD, so the pool is
// not as small as the number of CPUs. A size in the URL wins.
func TestPoolSize(t *testing.T) {
	t.Parallel()
	url := storetest.URL(t)
	for _, tc := range []struct {
		url   string
		least int32
		most  int32
	}{{url, 20, 1 << 20}, {url + "&pool_max_conns=7", 7, 7}, {url + "&pool_max_conns=30", 30, 30}} {
		s, err := store.Open(ctx, tc.url)
		if err != nil {
			t.Fatal(err)
		}
		if n := s.Pool().Config().MaxConns; n < tc.least || n > tc.most {
			t.Errorf("max connections = %d, want %d to %d", n, tc.least, tc.most)
		}
		s.Close()
	}
}

// A build stays ready on the schema of a later one: during a rollout, the old
// replicas serve while the first new one has migrated already.
func TestMigratedOnALaterSchema(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t)
	want := func(when string, want bool) {
		t.Helper()
		if ok, err := s.Migrated(ctx); err != nil || ok != want {
			t.Errorf("%s: Migrated = %v, %v, want %v", when, ok, err, want)
		}
	}
	want("an empty database", false)
	migrateTo(t, s, len(store.MigrationNames())-1)
	want("one migration is missing", false)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	want("all migrations", true)
	storetest.Exec(t, s, `INSERT INTO schema_migrations VALUES ($1)`, len(store.MigrationNames())+1)
	want("a later build migrated", true)
}
