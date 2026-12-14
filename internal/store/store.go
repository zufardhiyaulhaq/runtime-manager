// Package store is the Postgres store: the source of truth for desired state.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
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
	// ErrURL is the answer of Open for a URL that it cannot use. It has no part of
	// the URL, because any part can be a part of the password.
	ErrURL = errors.New("store: the database URL is not valid. Check the env var that database_url_env names (DATABASE_URL by default). " +
		"A special character in the user or the password, such as / # ? % @ : or a space, must be percent-encoded, for example %2F for a /. " +
		"Check also the parameters after the ?, such as sslmode, and the files that they name")
)

// Store wraps a pgx pool. All queries run in its schema.
type Store struct {
	pool   *pgxpool.Pool
	schema string
	// lockPool serves only LockCluster, so held locks never starve pool.
	lockPool *pgxpool.Pool
}

// Open connects with the server's default search_path.
func Open(ctx context.Context, url string) (*Store, error) {
	return open(ctx, url, "")
}

// OpenInSchema connects, creates schema if needed and pins search_path to it.
func OpenInSchema(ctx context.Context, url, schema string) (*Store, error) {
	return open(ctx, url, schema)
}

// minPoolSize is the size of the pool when the URL does not set pool_max_conns
// and the machine has fewer CPUs. The reconciler holds a connection while it
// waits for a write to ArgoCD, and the API needs the others.
const minPoolSize = 20

// hostInside finds the rest of a login and a host, such as x@db.example.com/ or
// x@db:5432/, in a part of a URL that comes after the host.
var hostInside = regexp.MustCompile(`@[^/@]*[.:][^/@]*/`)

// userParam finds the user in the query of a URL.
var userParam = regexp.MustCompile(`[?&]user=`)

// textParams are the parameters whose value can be any text. So can one with a dot
// in its name. A part of a password makes a parameter that PostgreSQL does not know.
var textParams = []string{"application_name", "options", "search_path", "role", "session_authorization"}

// cutInPassword reports a URL that parses, but that a special character in the
// password cut in the wrong place. In postgres://u:12/x@db.example.com/rm the port
// is 12 and the database is x@db.example.com/rm, and the error of every connection
// would show that name. params are the parameters that pgx sends to the server.
//
// It must not refuse a URL that works. So it does not look at the parameters that
// pgx uses itself (password, passfile, host, the TLS files), and a database name
// may have an @. When the URL has a port and no user, as in the example, an @ after
// them is enough to refuse it. Else only hostInside is.
//
// When the host has no dot and no port, or no / comes after it, 2 things are missed:
//   - a password with an @ before the character that cuts it.
//     postgres://u:a@b/x@postgres/rm can be the database x@postgres/rm at the host b.
//   - a user name with such a character, as in postgres://u/v:x@postgres/rm.
func cutInPassword(url string, params map[string]string) bool {
	var host, path, fragment string
	if scheme, rest, _ := strings.Cut(url, "://"); scheme == "postgres" || scheme == "postgresql" {
		host = rest
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			host = rest[:i]
			path, fragment, _ = strings.Cut(rest[i:], "#")
			path, _, _ = strings.Cut(path, "?")
		}
	}
	// The : of an IPv6 address is not the one of a port.
	port := strings.Contains(host[strings.LastIndex(host, "]")+1:], ":")
	noUser := port && !strings.Contains(host, "@") && !userParam.MatchString(url)
	cut := func(part string) bool {
		return hostInside.MatchString(part) || noUser && strings.Contains(part, "@")
	}
	for name, value := range params {
		if strings.ContainsAny(name, " \t\r\n@/?#:%") {
			return true
		}
		if !strings.Contains(name, ".") && !slices.Contains(textParams, name) && cut(value) {
			return true
		}
	}
	return cut(path) || cut(fragment)
}

func open(ctx context.Context, url, schema string) (*Store, error) {
	// The errors of both parsers hold parts of the URL, so they are not shown.
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, ErrURL
	}
	if schema != "" {
		cfg.ConnConfig.RuntimeParams["search_path"] = schema
	}
	// pgxpool takes pool_max_conns out of the parameters. pgx itself does not
	// know it and keeps it, so this tells if the URL sets it.
	plain, err := pgx.ParseConfig(url)
	if err != nil || cutInPassword(url, plain.RuntimeParams) {
		return nil, ErrURL
	}
	if _, set := plain.RuntimeParams["pool_max_conns"]; !set {
		cfg.MaxConns = max(cfg.MaxConns, minPoolSize)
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
	lcfg := cfg.Copy()
	lcfg.MaxConns, lcfg.MinConns = LockConnections, 0
	lockPool, err := pgxpool.NewWithConfig(ctx, lcfg)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	return &Store{pool: pool, lockPool: lockPool, schema: schema}, nil
}

// clusterLockClass is the first key of every cluster lock (0x726d636c, "rmcl"),
// so cluster locks stay apart from the migration and leader locks.
const clusterLockClass = 1919773548

// clusterLockKey is the advisory lock key of cluster $1: the class, then a
// hash of the schema and the name.
const clusterLockKey = `1919773548, hashtext(current_schema() || '/' || $1)`

// LockConnections is the most cluster operations that run at once per replica:
// each one holds a connection of the pool for cluster locks.
const LockConnections = 8

// lockWait is how long LockCluster waits for a free lock connection.
const lockWait = 2 * time.Second

// LockCluster takes an exclusive lock on one cluster name for the caller's
// operation, or returns ErrBusy at once if another holder has it. It also
// returns ErrBusy when all lock connections are in use for 2 seconds.
//
// The lock is a Postgres advisory lock that lives on one connection of a
// separate pool, so a long operation never holds a connection of the main
// pool. It works across replicas. If that connection dies, Postgres drops the
// lock. Call unlock once, usually with defer.
func (s *Store) LockCluster(ctx context.Context, name string) (unlock func(), err error) {
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockWait)
	defer cancel()
	conn, err := s.lockPool.Acquire(actx)
	if err != nil {
		if ctx.Err() == nil && actx.Err() != nil {
			return nil, fmt.Errorf("%w: too many cluster operations running; retry", ErrBusy)
		}
		return nil, err
	}
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+clusterLockKey+`)`, name).Scan(&ok); err != nil {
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
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(`+clusterLockKey+`)`, name); err != nil {
			// The lock state is unknown: close the connection, which drops it.
			_ = conn.Conn().Close(uctx)
		}
		conn.Release()
	}, nil
}

// TryLockCluster takes the lock of LockCluster for the rest of the
// transaction. It returns false at once when another holder has it. Postgres
// drops the lock when the transaction ends.
func (t *Tx) TryLockCluster(name string) (bool, error) {
	var ok bool
	err := t.tx.QueryRow(t.ctx, `SELECT pg_try_advisory_xact_lock(`+clusterLockKey+`)`, name).Scan(&ok)
	return ok, err
}

// Pool returns the underlying pool.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// ConnConfig returns a copy of the connection config, search_path included.
func (s *Store) ConnConfig() *pgx.ConnConfig { return s.pool.Config().ConnConfig.Copy() }

// Close closes both pools.
func (s *Store) Close() {
	s.lockPool.Close()
	s.pool.Close()
}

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

// Migrated reports whether every embedded migration has been applied. More of them
// is fine: a later build ran its own. So during a rollout the replicas of this build
// stay ready, also after the first new one has migrated.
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
	return n >= len(MigrationNames()), nil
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

// IsConcurrentChange reports a transaction that Postgres ended because a
// concurrent transaction won: a deadlock victim (40P01) or a serialization
// failure (40001). Nothing of it was written; the client may retry.
func IsConcurrentChange(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40P01" || pgErr.Code == "40001")
}

// isFK reports a foreign-key violation.
func isFK(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

// IsDataError reports an error that a bad row causes, not the database: a
// constraint the row breaks (SQLSTATE class 23, ErrExists), a value Postgres
// refuses (class 22), or a row that changed in between (ErrConflict). Writing
// other rows can still work.
func IsDataError(err error) bool {
	if errors.Is(err, ErrExists) || errors.Is(err, ErrConflict) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23"))
}

// Notify sends payload on the runtime_manager channel, which the leader
// listens to.
func (s *Store) Notify(ctx context.Context, payload string) error {
	_, err := s.pool.Exec(ctx, `SELECT pg_notify('runtime_manager', $1)`, payload)
	return err
}
