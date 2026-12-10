// Package store is the Postgres store: the source of truth for desired state.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// migrationLockKey serialises Migrate across replicas ("addn").
const migrationLockKey = 0x6164646e

var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
	ErrConflict = errors.New("resource version conflict")
	ErrInUse    = errors.New("in use")
	// ErrBusy means another operation holds the cluster.
	ErrBusy = errors.New("another operation is running on this cluster")
)

// Store wraps a pgx pool. All queries run in its schema.
type Store struct {
	pool   *pgxpool.Pool
	schema string
}

// Open connects with the server's default search_path.
func Open(ctx context.Context, url string) (*Store, error) {
	return open(ctx, url, "")
}

// OpenInSchema connects, creates schema if needed and pins search_path to it.
func OpenInSchema(ctx context.Context, url, schema string) (*Store, error) {
	return open(ctx, url, schema)
}

func open(ctx context.Context, url, schema string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if schema != "" {
		cfg.ConnConfig.RuntimeParams["search_path"] = schema
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if schema != "" {
		if _, err := pool.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS `+pgx.Identifier{schema}.Sanitize()); err != nil {
			pool.Close()
			return nil, fmt.Errorf("store: create schema: %w", err)
		}
	}
	return &Store{pool: pool, schema: schema}, nil
}

// LockCluster takes an exclusive lock on one cluster name for the caller's
// operation, or returns ErrBusy at once if another holder has it. The lock is a
// Postgres advisory lock held on one pooled connection, so it also works
// across replicas, and it is dropped if the connection dies. Call unlock
// once, usually with defer.
func (s *Store) LockCluster(ctx context.Context, name string) (unlock func(), err error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	const key = `hashtext('runtime-manager/cluster/' || current_schema() || '/' || $1)`
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+key+`)`, name).Scan(&ok); err != nil {
		conn.Release()
		return nil, err
	}
	if !ok {
		conn.Release()
		return nil, ErrBusy
	}
	return func() {
		// A cancelled request must still unlock.
		uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(`+key+`)`, name); err != nil {
			// The lock state is unknown: close the connection, which drops it.
			_ = conn.Conn().Close(uctx)
		}
		conn.Release()
	}, nil
}

// Pool returns the underlying pool.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// ConnConfig returns a copy of the connection config, search_path included.
func (s *Store) ConnConfig() *pgx.ConnConfig { return s.pool.Config().ConnConfig.Copy() }

// Close closes the pool.
func (s *Store) Close() { s.pool.Close() }

// DropSchema drops the store's schema; only for stores from OpenInSchema.
func (s *Store) DropSchema(ctx context.Context) error {
	if s.schema == "" {
		return errors.New("store: no schema to drop")
	}
	_, err := s.pool.Exec(ctx, `DROP SCHEMA IF EXISTS `+pgx.Identifier{s.schema}.Sanitize()+` CASCADE`)
	return err
}

// Ping checks the database.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// MigrationNames lists the embedded migration files in order.
func MigrationNames() []string {
	entries, _ := migrationFS.ReadDir("migrations")
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// Migrate applies the embedded migrations that have not run yet, in order.
func (s *Store) Migrate(ctx context.Context) error {
	for _, name := range MigrationNames() {
		v, err := migrationVersion(name)
		if err != nil {
			return err
		}
		sql, err := migrationFS.ReadFile(path.Join("migrations", name))
		if err != nil {
			return err
		}
		if err := s.applyMigration(ctx, v, string(sql)); err != nil {
			return fmt.Errorf("store: migration %s: %w", name, err)
		}
	}
	return nil
}

// Migrated reports whether every embedded migration has been applied.
func (s *Store) Migrated(ctx context.Context) (bool, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return n == len(MigrationNames()), nil
}

func migrationVersion(name string) (int, error) {
	num, _, _ := strings.Cut(name, "_")
	v, err := strconv.Atoi(num)
	if err != nil {
		return 0, fmt.Errorf("store: migration %q has no numeric prefix", name)
	}
	return v, nil
}

func (s *Store) applyMigration(ctx context.Context, version int, sql string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLockKey); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version integer PRIMARY KEY)`); err != nil {
			return err
		}
		var applied bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, version).Scan(&applied); err != nil {
			return err
		}
		if applied {
			return nil
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version)
		return err
	})
}

// Tx is a store transaction. Writes and their audit rows share one Tx.
type Tx struct {
	tx  pgx.Tx
	ctx context.Context
}

// InTx runs fn in a transaction; an error from fn rolls it back.
func (s *Store) InTx(ctx context.Context, fn func(*Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return fn(&Tx{tx: tx, ctx: ctx})
	})
}

// Exec runs raw SQL inside the transaction.
func (t *Tx) Exec(sql string, args ...any) error {
	_, err := t.tx.Exec(t.ctx, sql, args...)
	return err
}

// isUnique reports a unique-violation error.
func isUnique(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// isFK reports a foreign-key violation.
func isFK(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
