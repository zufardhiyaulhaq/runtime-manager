package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Orphan is an Application in an addons project that no instance owns.
type Orphan struct {
	ArgoCDInstance string    `db:"argocd_instance" json:"argocd_instance"`
	Cluster        string    `db:"cluster" json:"cluster"`
	Project        string    `db:"project" json:"project"`
	Name           string    `db:"name" json:"name"`
	FirstSeen      time.Time `db:"first_seen" json:"first_seen"`
	LastSeen       time.Time `db:"last_seen" json:"last_seen"`
}

// OrphanFilter narrows ListOrphans.
type OrphanFilter struct {
	Cluster        string
	ArgoCDInstance string
}

// ReplaceOrphans makes apps the full list of orphans of one cluster of an
// ArgoCD instance. An app seen before keeps first_seen and gets a new
// last_seen; an app that is gone from the list is removed.
func (s *Store) ReplaceOrphans(ctx context.Context, argocd, cluster string, apps []Orphan) error {
	return s.InTx(ctx, func(tx *Tx) error {
		names := make([]string, 0, len(apps))
		projects := make([]string, 0, len(apps))
		for _, a := range apps {
			names = append(names, a.Name)
			projects = append(projects, a.Project)
		}
		if err := tx.Exec(`DELETE FROM orphans o WHERE argocd_instance = $1 AND cluster = $2
			AND NOT EXISTS (SELECT 1 FROM unnest($3::text[], $4::text[]) AS k(project, name) WHERE k.project = o.project AND k.name = o.name)`,
			argocd, cluster, projects, names); err != nil {
			return err
		}
		for _, a := range apps {
			if err := tx.Exec(`INSERT INTO orphans (argocd_instance, cluster, project, name) VALUES ($1, $2, $3, $4)
				ON CONFLICT (argocd_instance, project, name) DO UPDATE SET cluster = EXCLUDED.cluster, last_seen = now()`,
				argocd, cluster, a.Project, a.Name); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListOrphans lists orphans by ArgoCD instance, project and name.
func (s *Store) ListOrphans(ctx context.Context, f OrphanFilter, p Page) ([]Orphan, string, error) {
	after, err := p.after()
	if err != nil {
		return nil, "", err
	}
	// The cursor is "<argocd_instance>|<project>|<name>".
	q := `SELECT argocd_instance, cluster, project, name, first_seen, last_seen FROM orphans
		WHERE ($1 = '' OR cluster = $1) AND ($2 = '' OR argocd_instance = $2)`
	args := []any{f.Cluster, f.ArgoCDInstance}
	if after != "" {
		parts := strings.SplitN(after, "|", 3)
		if len(parts) != 3 {
			return nil, "", ErrBadCursor
		}
		q += ` AND (argocd_instance, project, name) > ($3, $4, $5)`
		args = append(args, parts[0], parts[1], parts[2])
	}
	q += ` ORDER BY argocd_instance, project, name LIMIT ` + itoa(p.limit()+1)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[Orphan])
	if err != nil {
		return nil, "", err
	}
	items, next := trim(items, p.limit(), func(o Orphan) string { return o.ArgoCDInstance + "|" + o.Project + "|" + o.Name })
	return items, next, nil
}

// CountOrphans counts orphans per ArgoCD instance, for metrics.
func (s *Store) CountOrphans(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT argocd_instance, count(*) FROM orphans GROUP BY argocd_instance`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var n string
		var c int
		if err := rows.Scan(&n, &c); err != nil {
			return nil, err
		}
		out[n] = c
	}
	return out, rows.Err()
}

// DeleteClusterOrphans removes every orphan row of a cluster. Offboard calls
// it in the transaction that makes the cluster OFFBOARDED.
func (t *Tx) DeleteClusterOrphans(cluster string) error {
	return t.Exec(`DELETE FROM orphans WHERE cluster = $1`, cluster)
}

// DeleteOrphansOfUnreadyClusters removes the orphan rows of clusters that are
// gone or not READY. Only a READY cluster is scanned, so nothing would ever
// update these rows again.
func (s *Store) DeleteOrphansOfUnreadyClusters(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM orphans o
		WHERE NOT EXISTS (SELECT 1 FROM clusters c WHERE c.name = o.cluster AND c.state = 'READY')`)
	return tag.RowsAffected(), err
}
