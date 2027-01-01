package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// InventoriesPayload is the NOTIFY payload of a change in inventories.
const InventoriesPayload = "inventories"

// Inventory is an http inventory that was added through the API. TokenRef points
// into a CredentialStore. RV names one state of one row and never comes back.
type Inventory struct {
	Name            string    `db:"name" json:"name"`
	URL             string    `db:"url" json:"url"`
	IntervalSeconds int       `db:"interval_seconds" json:"interval_seconds"`
	TokenRef        string    `db:"token_ref" json:"-"`
	RV              int64     `db:"rv" json:"-"`
	CreatedAt       time.Time `db:"created_at" json:"created_at"`
	UpdatedAt       time.Time `db:"updated_at" json:"updated_at"`
}

const inventoryCols = `name, url, interval_seconds, token_ref, rv, created_at, updated_at`

// GetInventory reads one inventory.
func (s *Store) GetInventory(ctx context.Context, name string) (Inventory, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+inventoryCols+` FROM inventories WHERE name = $1`, name)
	return one[Inventory](rows, err)
}

// ListInventories lists every inventory by name.
func (s *Store) ListInventories(ctx context.Context) ([]Inventory, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+inventoryCols+` FROM inventories ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Inventory])
}

// CreateInventory inserts an inventory.
func (t *Tx) CreateInventory(i Inventory) (Inventory, error) {
	rows, err := t.tx.Query(t.ctx, `INSERT INTO inventories (name, url, interval_seconds, token_ref)
		VALUES ($1, $2, $3, $4) RETURNING `+inventoryCols, i.Name, i.URL, i.IntervalSeconds, i.TokenRef)
	return one[Inventory](rows, err)
}

const lockInventory = `SELECT rv FROM inventories WHERE name = $1 FOR UPDATE`

// UpdateInventory writes every field but the name when the rv of the row equals
// ifMatch. It waits for a re-read or an onboarding that holds the row.
func (t *Tx) UpdateInventory(i Inventory, ifMatch int64) (Inventory, error) {
	if err := t.lockRV(lockInventory, ifMatch, i.Name); err != nil {
		return Inventory{}, err
	}
	rows, err := t.tx.Query(t.ctx, `UPDATE inventories SET url = $2, interval_seconds = $3, token_ref = $4,
		rv = nextval('inventories_rv'), updated_at = now() WHERE name = $1 RETURNING `+inventoryCols,
		i.Name, i.URL, i.IntervalSeconds, i.TokenRef)
	return one[Inventory](rows, err)
}

// DeleteInventory deletes an inventory when its rv equals ifMatch. The caller
// releases its clusters in the same transaction (ReleaseInventoryClusters).
func (t *Tx) DeleteInventory(name string, ifMatch int64) error {
	if err := t.lockRV(lockInventory, ifMatch, name); err != nil {
		return err
	}
	return t.Exec(`DELETE FROM inventories WHERE name = $1`, name)
}

// HoldInventory checks that the row of i is still the one that was read, and holds
// back every change of it until the transaction ends. Otherwise it returns
// ErrConflict. The lock order is the inventory row, then the cluster rows.
func (t *Tx) HoldInventory(i Inventory) error {
	return t.share(`SELECT count(*) FROM (SELECT 1 FROM inventories WHERE name = $1 AND rv = $2 FOR SHARE) s`, ErrConflict, i.Name, i.RV)
}

// ShareInventory holds back every change of an inventory until the transaction
// ends. No row is ErrNotFound.
func (t *Tx) ShareInventory(name string) error {
	return t.share(`SELECT count(*) FROM (SELECT 1 FROM inventories WHERE name = $1 FOR SHARE) s`, ErrNotFound, name)
}

// share runs a query that counts the rows it locked, and returns none for 0.
func (t *Tx) share(sql string, none error, args ...any) error {
	var n int
	if err := t.tx.QueryRow(t.ctx, sql, args...).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return none
	}
	return nil
}

// ReleaseInventoryClusters makes every cluster of an inventory builtin, in any
// state, and clears what the inventory said about it. The labels stay. It returns
// the rows before and after, by name.
func (t *Tx) ReleaseInventoryClusters(inventory string) (before, after []Cluster, err error) {
	for _, q := range []struct {
		sql string
		out *[]Cluster
	}{
		{`SELECT ` + clusterCols + ` FROM clusters WHERE inventory_source = $1 ORDER BY name FOR UPDATE`, &before},
		{`WITH u AS (UPDATE clusters SET inventory_source = 'builtin', inventory_missing = false, inventory_note = '',
			rv = rv + 1, updated_at = now() WHERE inventory_source = $1 RETURNING ` + clusterCols + `) SELECT * FROM u ORDER BY name`, &after},
	} {
		rows, err := t.tx.Query(t.ctx, q.sql, inventory)
		if err != nil {
			return nil, nil, err
		}
		if *q.out, err = pgx.CollectRows(rows, pgx.RowToStructByName[Cluster]); err != nil {
			return nil, nil, err
		}
	}
	return before, after, nil
}

// InventoryUse returns how many clusters use each inventory. An offboarded cluster
// does not count.
func (s *Store) InventoryUse(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT inventory_source, count(*) FROM clusters WHERE state <> 'OFFBOARDED' GROUP BY 1`)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	var name string
	var n int
	_, err = pgx.ForEachRow(rows, []any{&name, &n}, func() error {
		out[name] = n
		return nil
	})
	return out, err
}

// ClusterStates returns the state of every cluster by name.
func (s *Store) ClusterStates(ctx context.Context) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, state FROM clusters`)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var name, state string
	_, err = pgx.ForEachRow(rows, []any{&name, &state}, func() error {
		out[name] = state
		return nil
	})
	return out, err
}
