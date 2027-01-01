package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Sync status kinds.
const (
	SyncInventory = "inventory"
	SyncCatalog   = "catalog"
)

// SyncLoop is how the leader syncs an inventory or a catalog source: how often, and
// a key that changes with each change of it.
type SyncLoop struct {
	Every time.Duration
	Key   string
}

// SyncStatus is the result of the last sync of one inventory or catalog
// source. Errors maps an addon to why it was skipped (catalog only). Error
// and Errors never carry tokens or response bodies.
type SyncStatus struct {
	Kind          string            `db:"kind" json:"-"`
	Name          string            `db:"name" json:"name"`
	Revision      string            `db:"revision" json:"revision"`
	Error         string            `db:"error" json:"error"`
	Errors        map[string]string `db:"errors" json:"errors"`
	LastAttemptAt *time.Time        `db:"last_attempt_at" json:"last_attempt_at"`
	LastSuccessAt *time.Time        `db:"last_success_at" json:"last_success_at"`
}

// PutSyncStatus writes the status of one source, see Tx.PutSyncStatus.
func (s *Store) PutSyncStatus(ctx context.Context, st SyncStatus) error {
	return s.InTx(ctx, func(tx *Tx) error { return tx.PutSyncStatus(st) })
}

// PutSyncStatus writes the status of one source. An empty Revision and a nil
// LastSuccessAt keep the stored ones, so a failed attempt does not erase the
// last good revision or the time of the last success.
func (t *Tx) PutSyncStatus(st SyncStatus) error {
	if st.Errors == nil {
		st.Errors = map[string]string{}
	}
	return t.Exec(`INSERT INTO sync_status (kind, name, revision, error, errors, last_attempt_at, last_success_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (kind, name) DO UPDATE SET
			revision = CASE WHEN EXCLUDED.revision = '' THEN sync_status.revision ELSE EXCLUDED.revision END,
			error = EXCLUDED.error, errors = EXCLUDED.errors, last_attempt_at = EXCLUDED.last_attempt_at,
			last_success_at = COALESCE(EXCLUDED.last_success_at, sync_status.last_success_at)`,
		st.Kind, st.Name, st.Revision, st.Error, st.Errors, st.LastAttemptAt, st.LastSuccessAt)
}

// DeleteSyncStatus deletes the status of one source; no row is not an error.
func (t *Tx) DeleteSyncStatus(kind, name string) error {
	return t.Exec(`DELETE FROM sync_status WHERE kind = $1 AND name = $2`, kind, name)
}

// ListSyncStatus lists the status rows of one kind by name.
func (s *Store) ListSyncStatus(ctx context.Context, kind string) ([]SyncStatus, error) {
	rows, err := s.pool.Query(ctx, `SELECT kind, name, revision, error, errors, last_attempt_at, last_success_at
		FROM sync_status WHERE kind = $1 ORDER BY name`, kind)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[SyncStatus])
}

// GetSyncStatus reads the status of one source. A source with no status yet
// gives a zero status with Kind and Name set and an empty Errors map.
func (s *Store) GetSyncStatus(ctx context.Context, kind, name string) (SyncStatus, error) {
	rows, err := s.pool.Query(ctx, `SELECT kind, name, revision, error, errors, last_attempt_at, last_success_at
		FROM sync_status WHERE kind = $1 AND name = $2`, kind, name)
	st, err := one[SyncStatus](rows, err)
	if errors.Is(err, ErrNotFound) {
		return SyncStatus{Kind: kind, Name: name, Errors: map[string]string{}}, nil
	}
	if st.Errors == nil {
		st.Errors = map[string]string{}
	}
	return st, err
}
