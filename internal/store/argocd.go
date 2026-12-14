package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ArgoCDInstance is a registered ArgoCD. TokenRef points into a CredentialStore.
type ArgoCDInstance struct {
	Name                   string     `db:"name" json:"name"`
	URL                    string     `db:"url" json:"url"`
	Namespace              string     `db:"namespace" json:"namespace"`
	TokenRef               string     `db:"token_ref" json:"-"`
	Status                 string     `db:"status" json:"status"`
	DeleteBreakerTrippedAt *time.Time `db:"delete_breaker_tripped_at" json:"delete_breaker_tripped_at"`
	DeleteBreakerMessage   string     `db:"delete_breaker_message" json:"delete_breaker_message"`
	RV                     int64      `db:"rv" json:"-"`
	CreatedAt              time.Time  `db:"created_at" json:"created_at"`
	UpdatedAt              time.Time  `db:"updated_at" json:"updated_at"`
}

const argocdCols = `name, url, namespace, token_ref, status, delete_breaker_tripped_at, delete_breaker_message, rv, created_at, updated_at`

func (i *ArgoCDInstance) defaults() {
	if i.Namespace == "" {
		i.Namespace = "argocd"
	}
	if i.Status == "" {
		i.Status = "active"
	}
}

// CreateArgoCDInstance inserts an ArgoCD instance.
func (t *Tx) CreateArgoCDInstance(i ArgoCDInstance) (ArgoCDInstance, error) {
	i.defaults()
	rows, err := t.tx.Query(t.ctx, `INSERT INTO argocd_instances (name, url, namespace, token_ref, status) VALUES ($1, $2, $3, $4, $5) RETURNING `+argocdCols,
		i.Name, i.URL, i.Namespace, i.TokenRef, i.Status)
	return one[ArgoCDInstance](rows, err)
}

// UpdateArgoCDInstance replaces an instance's fields when its rv equals ifMatch.
// The namespace cannot change (ErrInUse) while a cluster that is not OFFBOARDED
// uses the instance: its Applications would be looked for in another namespace.
func (t *Tx) UpdateArgoCDInstance(i ArgoCDInstance, ifMatch int64) (ArgoCDInstance, error) {
	i.defaults()
	// The lock also holds back every call that makes a cluster of the instance
	// live, because such a call takes ShareArgoCDInstance first.
	if err := t.lockRV(`SELECT rv FROM argocd_instances WHERE name = $1 FOR UPDATE`, ifMatch, i.Name); err != nil {
		return ArgoCDInstance{}, err
	}
	var live int
	if err := t.tx.QueryRow(t.ctx, `SELECT count(*) FROM clusters c JOIN argocd_instances a ON a.name = c.argocd_instance
		WHERE a.name = $1 AND a.namespace <> $2 AND c.state <> 'OFFBOARDED'`, i.Name, i.Namespace).Scan(&live); err != nil {
		return ArgoCDInstance{}, err
	}
	if live > 0 {
		return ArgoCDInstance{}, fmt.Errorf("%w: the namespace of ArgoCD instance %s cannot change while it has %d clusters that are not OFFBOARDED", ErrInUse, i.Name, live)
	}
	rows, err := t.tx.Query(t.ctx, `UPDATE argocd_instances SET url = $2, namespace = $3, token_ref = $4, status = $5, rv = rv + 1, updated_at = now()
		WHERE name = $1 RETURNING `+argocdCols, i.Name, i.URL, i.Namespace, i.TokenRef, i.Status)
	return one[ArgoCDInstance](rows, err)
}

// SameURL reports whether url is another spelling (a '/' at the end) of the url
// of the instance.
func (i ArgoCDInstance) SameURL(url string) bool {
	return strings.TrimRight(i.URL, "/") == strings.TrimRight(url, "/")
}

// ShareArgoCDInstance reads an instance and holds back every change and the delete
// of it until the transaction ends. A transaction that makes a cluster live must
// take it: the foreign key of the cluster row locks the instance only when the row
// is new or goes to another instance, not when an OFFBOARDED row is used again.
//
// The lock order of every transaction is: the ArgoCD instance row, then the
// cluster row, then the server lock (CheckServer). One that needs fewer of them
// keeps the order.
func (t *Tx) ShareArgoCDInstance(name string) (ArgoCDInstance, error) {
	rows, err := t.tx.Query(t.ctx, `SELECT `+argocdCols+` FROM argocd_instances WHERE name = $1 FOR SHARE`, name)
	return one[ArgoCDInstance](rows, err)
}

// NoteMissingTokens says, on each running Operation of an ArgoCD instance that
// has no token, what it waits for. Nothing else would: no worker runs for such an
// instance.
func (s *Store) NoteMissingTokens(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `UPDATE operations o SET message = w.message, updated_at = now()
		FROM (SELECT c.name AS cluster, 'waiting: ArgoCD instance ' || a.name || ' has no token; an admin must set it with PUT /v1/argocd-instances/' || a.name || '/credentials' AS message
			FROM clusters c JOIN argocd_instances a ON a.name = c.argocd_instance WHERE a.token_ref = '') w
		WHERE o.cluster = w.cluster AND o.state = 'RUNNING' AND o.message <> w.message`)
	return err
}

// DeleteArgoCDInstance deletes an instance; refused while a cluster that is
// not OFFBOARDED uses it. OFFBOARDED cluster rows are removed with it.
func (t *Tx) DeleteArgoCDInstance(name string, ifMatch int64) error {
	if err := t.lockRV(`SELECT rv FROM argocd_instances WHERE name = $1 FOR UPDATE`, ifMatch, name); err != nil {
		return err
	}
	var used bool
	if err := t.tx.QueryRow(t.ctx, `SELECT EXISTS (SELECT 1 FROM clusters WHERE argocd_instance = $1 AND state <> 'OFFBOARDED')`, name).Scan(&used); err != nil {
		return err
	}
	if used {
		return fmt.Errorf("%w: ArgoCD instance %s still has clusters that are not OFFBOARDED; remove each one first with DELETE /v1/clusters/{c}, also one whose onboarding or adopt is not finished", ErrInUse, name)
	}
	for _, q := range []string{
		`DELETE FROM namespaces WHERE cluster IN (SELECT name FROM clusters WHERE argocd_instance = $1)`,
		`DELETE FROM instances WHERE cluster IN (SELECT name FROM clusters WHERE argocd_instance = $1)`,
		`DELETE FROM clusters WHERE argocd_instance = $1`,
		`DELETE FROM argocd_instances WHERE name = $1`,
	} {
		if err := t.Exec(q, name); err != nil {
			return err
		}
	}
	return nil
}

// GetArgoCDInstance reads one instance.
func (s *Store) GetArgoCDInstance(ctx context.Context, name string) (ArgoCDInstance, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+argocdCols+` FROM argocd_instances WHERE name = $1`, name)
	return one[ArgoCDInstance](rows, err)
}

// ListArgoCDInstances lists instances by name.
func (s *Store) ListArgoCDInstances(ctx context.Context, p Page) ([]ArgoCDInstance, string, error) {
	after, err := p.after()
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+argocdCols+` FROM argocd_instances WHERE name > $1 ORDER BY name LIMIT $2`, after, p.limit()+1)
	if err != nil {
		return nil, "", err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[ArgoCDInstance])
	if err != nil {
		return nil, "", err
	}
	items, next := trim(items, p.limit(), func(i ArgoCDInstance) string { return i.Name })
	return items, next, nil
}

// TripDeleteBreaker records that the delete breaker of an ArgoCD instance tripped.
func (s *Store) TripDeleteBreaker(ctx context.Context, argocd, msg string) error {
	_, err := s.pool.Exec(ctx, `UPDATE argocd_instances SET delete_breaker_tripped_at = COALESCE(delete_breaker_tripped_at, now()), delete_breaker_message = $2
		WHERE name = $1`, argocd, msg)
	return err
}

// ResetDeleteBreaker clears the delete breaker and returns the instance. An
// unknown name is ErrNotFound.
func (s *Store) ResetDeleteBreaker(ctx context.Context, argocd string) (out ArgoCDInstance, err error) {
	err = s.InTx(ctx, func(tx *Tx) error {
		out, err = tx.ResetDeleteBreaker(argocd)
		return err
	})
	return out, err
}

// ResetDeleteBreaker clears the delete breaker inside the transaction, so the
// caller can write its audit row with it. An unknown name is ErrNotFound.
func (t *Tx) ResetDeleteBreaker(argocd string) (ArgoCDInstance, error) {
	rows, err := t.tx.Query(t.ctx, `UPDATE argocd_instances SET delete_breaker_tripped_at = NULL, delete_breaker_message = ''
		WHERE name = $1 RETURNING `+argocdCols, argocd)
	return one[ArgoCDInstance](rows, err)
}
