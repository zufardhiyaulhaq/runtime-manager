package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// CatalogSourcesPayload is the NOTIFY payload of a change in catalog_sources.
const CatalogSourcesPayload = "catalog-sources"

// CatalogSource is a catalog source that was added through the API. TokenRef
// points into a CredentialStore. RV and CreatedAt together name one state of the
// row: a source that is deleted and made again has RV 1 again.
type CatalogSource struct {
	Name            string    `db:"name" json:"name"`
	Type            string    `db:"type" json:"type"`
	URL             string    `db:"url" json:"url"`
	Branch          string    `db:"branch" json:"branch"`
	Path            string    `db:"path" json:"path"`
	IntervalSeconds int       `db:"interval_seconds" json:"interval_seconds"`
	TokenRef        string    `db:"token_ref" json:"-"`
	RV              int64     `db:"rv" json:"-"`
	CreatedAt       time.Time `db:"created_at" json:"created_at"`
	UpdatedAt       time.Time `db:"updated_at" json:"updated_at"`
}

const catalogSourceCols = `name, type, url, branch, path, interval_seconds, token_ref, rv, created_at, updated_at`

// GetCatalogSource reads one source.
func (s *Store) GetCatalogSource(ctx context.Context, name string) (CatalogSource, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+catalogSourceCols+` FROM catalog_sources WHERE name = $1`, name)
	return one[CatalogSource](rows, err)
}

// ListCatalogSources lists every source by name.
func (s *Store) ListCatalogSources(ctx context.Context) ([]CatalogSource, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+catalogSourceCols+` FROM catalog_sources ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[CatalogSource])
}

// CatalogSourceNames returns the names of every source.
func (t *Tx) CatalogSourceNames() ([]string, error) {
	rows, err := t.tx.Query(t.ctx, `SELECT name FROM catalog_sources ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CreateCatalogSource inserts a source.
func (t *Tx) CreateCatalogSource(c CatalogSource) (CatalogSource, error) {
	rows, err := t.tx.Query(t.ctx, `INSERT INTO catalog_sources (name, type, url, branch, path, interval_seconds, token_ref)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+catalogSourceCols,
		c.Name, c.Type, c.URL, c.Branch, c.Path, c.IntervalSeconds, c.TokenRef)
	return one[CatalogSource](rows, err)
}

const lockCatalogSource = `SELECT rv FROM catalog_sources WHERE name = $1 FOR UPDATE`

// UpdateCatalogSource writes every field but the name and the type when the rv
// of the row equals ifMatch. It waits for a sync that holds the row.
func (t *Tx) UpdateCatalogSource(c CatalogSource, ifMatch int64) (CatalogSource, error) {
	if err := t.lockRV(lockCatalogSource, ifMatch, c.Name); err != nil {
		return CatalogSource{}, err
	}
	rows, err := t.tx.Query(t.ctx, `UPDATE catalog_sources SET url = $2, branch = $3, path = $4, interval_seconds = $5, token_ref = $6,
		rv = rv + 1, updated_at = now() WHERE name = $1 RETURNING `+catalogSourceCols,
		c.Name, c.URL, c.Branch, c.Path, c.IntervalSeconds, c.TokenRef)
	return one[CatalogSource](rows, err)
}

// DeleteCatalogSource deletes a source when its rv equals ifMatch. Its addons
// stay: they are released, see catalog.Released.
func (t *Tx) DeleteCatalogSource(name string, ifMatch int64) error {
	if err := t.lockRV(lockCatalogSource, ifMatch, name); err != nil {
		return err
	}
	return t.Exec(`DELETE FROM catalog_sources WHERE name = $1`, name)
}

// HoldCatalogSource checks that the row of c is still the one that was read, and
// holds back every change of it until the transaction ends. Otherwise it returns
// ErrConflict. A sync calls it before it locks an addon, so the lock order is the
// source row, then the addon row.
func (t *Tx) HoldCatalogSource(c CatalogSource) error {
	var n int
	if err := t.tx.QueryRow(t.ctx, `SELECT count(*) FROM (SELECT 1 FROM catalog_sources
		WHERE name = $1 AND rv = $2 AND created_at = $3 FOR SHARE) s`, c.Name, c.RV, c.CreatedAt).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrConflict
	}
	return nil
}

// AddonOwners returns the source of every addon by addon name.
func (s *Store) AddonOwners(ctx context.Context) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, source FROM addons`)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var name, source string
	_, err = pgx.ForEachRow(rows, []any{&name, &source}, func() error {
		out[name] = source
		return nil
	})
	return out, err
}
