package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Namespace is one namespace the service keeps on a cluster. The row is never
// removed: desired=false only stops its management (the namespace stays on the
// cluster).
type Namespace struct {
	Cluster     string            `db:"cluster" json:"cluster"`
	Name        string            `db:"name" json:"name"`
	Labels      map[string]string `db:"labels" json:"labels"`
	Annotations map[string]string `db:"annotations" json:"annotations"`
	Desired     bool              `db:"desired" json:"desired"`
	RV          int64             `db:"rv" json:"-"`
	CreatedAt   time.Time         `db:"created_at" json:"created_at"`
	UpdatedAt   time.Time         `db:"updated_at" json:"updated_at"`
}

const namespaceCols = `cluster, name, labels, annotations, desired, rv, created_at, updated_at`

// GetNamespaceForUpdate reads and locks a namespace row.
func (t *Tx) GetNamespaceForUpdate(cluster, name string) (Namespace, error) {
	rows, err := t.tx.Query(t.ctx, `SELECT `+namespaceCols+` FROM namespaces WHERE cluster = $1 AND name = $2 FOR UPDATE`, cluster, name)
	return one[Namespace](rows, err)
}

// PutNamespace creates the namespace when n.RV is 0, or else replaces its
// labels, annotations and desired flag only if its rv is still n.RV. A second
// create returns ErrExists and a stale rv returns ErrConflict (the same rule
// as PutInstance).
func (t *Tx) PutNamespace(n Namespace) (Namespace, error) {
	if n.Labels == nil {
		n.Labels = map[string]string{}
	}
	if n.Annotations == nil {
		n.Annotations = map[string]string{}
	}
	if n.RV == 0 {
		rows, err := t.tx.Query(t.ctx, `INSERT INTO namespaces (cluster, name, labels, annotations, desired)
			VALUES ($1, $2, $3, $4, $5) RETURNING `+namespaceCols,
			n.Cluster, n.Name, n.Labels, n.Annotations, n.Desired)
		return one[Namespace](rows, err) // a second create gets ErrExists
	}
	rows, err := t.tx.Query(t.ctx, `UPDATE namespaces SET labels = $3, annotations = $4, desired = $5, rv = rv + 1, updated_at = now()
		WHERE cluster = $1 AND name = $2 AND rv = $6 RETURNING `+namespaceCols,
		n.Cluster, n.Name, n.Labels, n.Annotations, n.Desired, n.RV)
	out, err := one[Namespace](rows, err)
	if errors.Is(err, ErrNotFound) {
		return out, ErrConflict
	}
	return out, err
}

// GetNamespace reads one namespace.
func (s *Store) GetNamespace(ctx context.Context, cluster, name string) (Namespace, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+namespaceCols+` FROM namespaces WHERE cluster = $1 AND name = $2`, cluster, name)
	return one[Namespace](rows, err)
}

// ListNamespaces lists a cluster's namespaces by name.
func (s *Store) ListNamespaces(ctx context.Context, cluster string, p Page) ([]Namespace, string, error) {
	after, err := p.after()
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+namespaceCols+` FROM namespaces WHERE cluster = $1 AND name > $2 ORDER BY name LIMIT $3`, cluster, after, p.limit()+1)
	if err != nil {
		return nil, "", err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[Namespace])
	if err != nil {
		return nil, "", err
	}
	items, next := trim(items, p.limit(), func(n Namespace) string { return n.Name })
	return items, next, nil
}

// ClusterNamespaces returns every namespace row of a cluster, by name, unpaged.
func (s *Store) ClusterNamespaces(ctx context.Context, cluster string) ([]Namespace, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+namespaceCols+` FROM namespaces WHERE cluster = $1 ORDER BY name`, cluster)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Namespace])
}

// SetClusterErrorIfOwned sets the cluster's last_error to msg, but only when
// it is empty, starts with prefix, or is a note or a RecordErrorPrefix error:
// an error another flow set is never overwritten. Use msg "" to clear; that
// leaves what does not start with prefix. It writes nothing when the text is
// unchanged, and it does not bump rv. One statement, so the rule is atomic.
func (s *Store) SetClusterErrorIfOwned(ctx context.Context, name, prefix, msg string) error {
	_, err := s.pool.Exec(ctx, `UPDATE clusters SET last_error = $3
		WHERE name = $1 AND (last_error = '' OR starts_with(last_error, $2) OR ($3 <> '' AND (starts_with(last_error, $4) OR starts_with(last_error, $5))))
			AND last_error IS DISTINCT FROM $3`, name, prefix, msg, NotePrefix, RecordErrorPrefix)
	return err
}
