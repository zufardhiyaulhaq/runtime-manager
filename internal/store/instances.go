package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Instance states.
const (
	StatePending  = "PENDING"
	StateApplying = "APPLYING"
	StateReady    = "READY"
	StateUnknown  = "UNKNOWN"
	StateDisabled = "DISABLED"
)

// Instance is one installed copy of an addon on a cluster.
type Instance struct {
	Cluster            string         `db:"cluster" json:"cluster"`
	Instance           string         `db:"instance" json:"instance"`
	Addon              string         `db:"addon" json:"addon"`
	Namespace          string         `db:"namespace" json:"namespace"`
	Version            string         `db:"version" json:"version"`
	Values             map[string]any `db:"values" json:"values"`
	Freeform           bool           `db:"freeform" json:"freeform"`
	Desired            bool           `db:"desired" json:"desired"`
	ManagementMode     string         `db:"management_mode" json:"management_mode"`
	ReleaseName        string         `db:"release_name" json:"release_name"`
	Generation         int64          `db:"generation" json:"generation"`
	ObservedGeneration int64          `db:"observed_generation" json:"observed_generation"`
	State              string         `db:"state" json:"state"`
	Health             string         `db:"health" json:"health"`
	LastError          string         `db:"last_error" json:"last_error"`
	Warnings           []string       `db:"warnings" json:"warnings"`
	RV                 int64          `db:"rv" json:"-"`
	CreatedAt          time.Time      `db:"created_at" json:"created_at"`
	UpdatedAt          time.Time      `db:"updated_at" json:"updated_at"`
}

const instanceCols = `cluster, instance, addon, namespace, version, "values", freeform, desired, management_mode, release_name, generation, observed_generation, state, health, last_error, warnings, rv, created_at, updated_at`

// GetInstanceForUpdate reads and locks an instance row.
func (t *Tx) GetInstanceForUpdate(cluster, name string) (Instance, error) {
	rows, err := t.tx.Query(t.ctx, `SELECT `+instanceCols+` FROM instances WHERE cluster = $1 AND instance = $2 FOR UPDATE`, cluster, name)
	return one[Instance](rows, err)
}

// PutInstance creates the instance when i.RV is 0, or else replaces its spec,
// desired flag and generation only if its rv is still i.RV. A second create
// returns ErrExists and a stale rv returns ErrConflict, so two writers
// cannot both win.
func (t *Tx) PutInstance(i Instance) (Instance, error) {
	if i.Values == nil {
		i.Values = map[string]any{}
	}
	if i.State == "" {
		i.State = StatePending
	}
	if i.ManagementMode == "" {
		i.ManagementMode = "MANAGED"
	}
	if i.RV == 0 {
		rows, err := t.tx.Query(t.ctx, `INSERT INTO instances (cluster, instance, addon, namespace, version, "values", freeform, desired, management_mode, generation, state, release_name)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			RETURNING `+instanceCols,
			i.Cluster, i.Instance, i.Addon, i.Namespace, i.Version, i.Values, i.Freeform, i.Desired, i.ManagementMode, i.Generation, i.State, i.ReleaseName)
		return one[Instance](rows, err) // a second create gets ErrExists
	}
	rows, err := t.tx.Query(t.ctx, `UPDATE instances SET addon = $3, namespace = $4, version = $5, "values" = $6, freeform = $7, desired = $8,
			generation = $9, release_name = $11, rv = rv + 1, updated_at = now()
		WHERE cluster = $1 AND instance = $2 AND rv = $10
		RETURNING `+instanceCols,
		i.Cluster, i.Instance, i.Addon, i.Namespace, i.Version, i.Values, i.Freeform, i.Desired, i.Generation, i.RV, i.ReleaseName)
	out, err := one[Instance](rows, err)
	if errors.Is(err, ErrNotFound) {
		return out, ErrConflict
	}
	return out, err
}

// SetInstanceManagementMode changes how an instance is managed and bumps rv.
func (t *Tx) SetInstanceManagementMode(cluster, name, mode string) error {
	return t.Exec(`UPDATE instances SET management_mode = $3, rv = rv + 1, updated_at = now() WHERE cluster = $1 AND instance = $2`, cluster, name, mode)
}

// GetInstance reads one instance.
func (s *Store) GetInstance(ctx context.Context, cluster, name string) (Instance, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+instanceCols+` FROM instances WHERE cluster = $1 AND instance = $2`, cluster, name)
	return one[Instance](rows, err)
}

// ListInstances lists a cluster's instances by name.
func (s *Store) ListInstances(ctx context.Context, cluster string, p Page) ([]Instance, string, error) {
	after, err := p.after()
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+instanceCols+` FROM instances WHERE cluster = $1 AND instance > $2 ORDER BY instance LIMIT $3`, cluster, after, p.limit()+1)
	if err != nil {
		return nil, "", err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[Instance])
	if err != nil {
		return nil, "", err
	}
	items, next := trim(items, p.limit(), func(i Instance) string { return i.Instance })
	return items, next, nil
}

// ClusterInstances returns every instance of a cluster, unpaged.
func (s *Store) ClusterInstances(ctx context.Context, cluster string) ([]Instance, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+instanceCols+` FROM instances WHERE cluster = $1 ORDER BY instance`, cluster)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Instance])
}

// InstanceStatus is what the reconciler writes back.
type InstanceStatus struct {
	State              string
	Health             string
	LastError          string
	ObservedGeneration int64
	Warnings           []string
}

const setInstanceStatus = `UPDATE instances SET state = $3, health = $4, last_error = $5, observed_generation = GREATEST(observed_generation, $6), warnings = $7
		WHERE cluster = $1 AND instance = $2 AND (state, health, last_error, observed_generation, warnings) IS DISTINCT FROM ($3, $4, $5, GREATEST(observed_generation, $6), $7)`

// SetInstanceStatus writes status fields. It does not bump rv: status is not
// part of the spec a client's If-Match protects, and it must not wake workers.
func (s *Store) SetInstanceStatus(ctx context.Context, cluster, name string, st InstanceStatus) error {
	if st.Warnings == nil {
		st.Warnings = []string{}
	}
	_, err := s.pool.Exec(ctx, setInstanceStatus, cluster, name, st.State, st.Health, st.LastError, st.ObservedGeneration, st.Warnings)
	return err
}

// SetInstanceStatus writes status fields inside the transaction, as
// Store.SetInstanceStatus does.
func (t *Tx) SetInstanceStatus(cluster, name string, st InstanceStatus) error {
	if st.Warnings == nil {
		st.Warnings = []string{}
	}
	return t.Exec(setInstanceStatus, cluster, name, st.State, st.Health, st.LastError, st.ObservedGeneration, st.Warnings)
}

// SetInstancesUnknown marks the enabled instances of clusters UNKNOWN.
func (s *Store) SetInstancesUnknown(ctx context.Context, clusters []string) error {
	_, err := s.pool.Exec(ctx, `UPDATE instances SET state = 'UNKNOWN' WHERE cluster = ANY($1) AND desired AND state <> 'UNKNOWN'`, clusters)
	return err
}

// DisableClusterInstances starts the offboarding of a cluster's instances:
// every desired instance gets desired=false and a new generation. Every
// unfinished Operation of an instance of the cluster ends SUPERSEDED, so no
// install, update or uninstall keeps running while the cluster goes away.
// It returns the instances it disabled.
func (t *Tx) DisableClusterInstances(cluster string) ([]Instance, error) {
	rows, err := t.tx.Query(t.ctx, `UPDATE instances SET desired = false, generation = generation + 1, rv = rv + 1, updated_at = now()
		WHERE cluster = $1 AND desired RETURNING `+instanceCols, cluster)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByName[Instance])
	if err != nil {
		return nil, err
	}
	err = t.Exec(`UPDATE operations SET state = 'SUPERSEDED', message = 'the cluster is being offboarded', finished_at = now(), updated_at = now()
		WHERE cluster = $1 AND instance <> '' AND state IN ('RUNNING', 'WAITING_APPROVAL')`, cluster)
	return out, err
}

// FinishClusterInstances marks every instance of an offboarded cluster
// DISABLED and observed. desired is set to false again in case a write got
// in after DisableClusterInstances, so a later onboarding of the same name
// installs nothing by itself.
func (t *Tx) FinishClusterInstances(cluster string) error {
	return t.Exec(`UPDATE instances SET desired = false, state = 'DISABLED', health = '', last_error = '', warnings = '{}',
		observed_generation = generation, rv = rv + 1, updated_at = now() WHERE cluster = $1`, cluster)
}

// Capability is one healthy instance and the category of its addon.
type Capability struct {
	Category string `db:"category"`
	Instance string `db:"instance"`
	Addon    string `db:"addon"`
	Version  string `db:"version"`
}

// ClusterCapabilities lists the instances of a cluster that are desired,
// READY and Healthy, with the category of their addon. Order: category, instance.
func (s *Store) ClusterCapabilities(ctx context.Context, cluster string) ([]Capability, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.category AS category, i.instance AS instance, i.addon AS addon, i.version AS version
		FROM instances i JOIN addons a ON a.name = i.addon
		WHERE i.cluster = $1 AND i.desired AND i.state = $2 AND i.health = 'Healthy'
		ORDER BY a.category, i.instance`, cluster, StateReady)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Capability])
}
