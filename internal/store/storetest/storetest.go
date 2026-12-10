// Package storetest gives each test its own migrated Postgres schema.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// URLEnv names the env var with the test database URL.
const URLEnv = "RUNTIME_MANAGER_TEST_DATABASE_URL"

// URL returns the test database URL, or skips the test when it is unset.
func URL(t testing.TB) string {
	t.Helper()
	u := os.Getenv(URLEnv)
	if u == "" {
		t.Skipf("%s is not set", URLEnv)
	}
	return u
}

// Schema returns a random schema name.
func Schema() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "test_" + hex.EncodeToString(b)
}

// New opens a store in a fresh schema, migrates it and drops it at cleanup.
func New(t testing.TB) *store.Store {
	t.Helper()
	s := Open(t)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

// Open opens a store in a fresh, empty schema that is dropped at cleanup.
func Open(t testing.TB) *store.Store {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenInSchema(ctx, URL(t), Schema())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.DropSchema(context.Background())
		s.Close()
	})
	return s
}

// Exec runs raw SQL in the store's schema; for seeding rows in tests.
func Exec(t testing.TB, s *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := s.Pool().Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("seed %q: %v", sql, err)
	}
}
