package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Cluster states.
const (
	ClusterOnboarding  = "ONBOARDING"
	ClusterReady       = "READY"
	ClusterOffboarding = "OFFBOARDING"
	ClusterOffboarded  = "OFFBOARDED"
)

// Cluster origins. An onboarded cluster has an ArgoCD record that
// runtime-manager made. An adopted cluster had its record before.
const (
	OriginOnboarded = "onboarded"
	OriginAdopted   = "adopted"
)

// Cluster is an onboarded (or onboarding) cluster. Auth and access config are
// never returned by the API: they may hold refs a caller should not see.
type Cluster struct {
	Name             string            `db:"name" json:"name"`
	Env              string            `db:"env" json:"env"`
	Provider         string            `db:"provider" json:"provider"`
	Labels           map[string]string `db:"labels" json:"labels"`
	ArgoCDInstance   string            `db:"argocd_instance" json:"argocd_instance"`
	Endpoint         adapter.Endpoint  `db:"argocd_endpoint" json:"argocd_endpoint"`
	AuthStrategy     string            `db:"auth_strategy" json:"auth_strategy"`
	AuthConfig       json.RawMessage   `db:"auth_config" json:"-"`
	AccessProvider   string            `db:"access_provider" json:"access_provider"`
	AccessConfig     json.RawMessage   `db:"access_config" json:"-"`
	InventorySource  string            `db:"inventory_source" json:"inventory"`
	InventoryMissing bool              `db:"inventory_missing" json:"inventory_missing"`
	InventoryNote    string            `db:"inventory_note" json:"inventory_note"`
	Origin           string            `db:"origin" json:"origin"`
	// RecordServers are the servers (no trailing '/') at which runtime-manager
	// made, or may have made, an ArgoCD record for this cluster. It is the only
	// proof that a record is ours: one with the cluster's name at any other
	// server is never replaced or deleted. It is internal, and always empty for
	// an adopted cluster. In an OFFBOARDED row it means nothing any more.
	RecordServers []string `db:"record_servers" json:"-"`
	// Unfinished says that an OFFBOARDING cluster was an onboarding that never
	// became READY (see ForgetOnboardingRecords). In any other state it means
	// nothing. It is internal.
	Unfinished bool `db:"unfinished" json:"-"`
	// RecordsForgotten says that a change of the url of the ArgoCD emptied the
	// RecordServers of this onboarding (see ForgetOnboardingRecords). It means
	// nothing once the cluster was READY. It is internal.
	RecordsForgotten bool `db:"records_forgotten" json:"-"`
	// Attempt is new in each row that UpsertCluster returns (see Onboards). It is
	// internal.
	Attempt       string     `db:"attempt" json:"-"`
	State         string     `db:"state" json:"state"`
	K8sVersion    string     `db:"k8s_version" json:"k8s_version"`
	K8sCheckedAt  *time.Time `db:"k8s_version_checked_at" json:"-"`
	RefsHash      string     `db:"refs_hash" json:"-"`
	RefsCheckedAt *time.Time `db:"refs_checked_at" json:"-"`
	LastError     string     `db:"last_error" json:"last_error"`
	// AutoInstallSince is when the cluster became READY, until its automatic installs
	// were tried (see StartAutoInstalls). It also tells the lives of a name apart. It
	// is internal.
	AutoInstallSince *time.Time `db:"auto_install_since" json:"-"`
	// AutoInstallErrors are the automatic installs that failed and that nobody did by
	// hand since.
	AutoInstallErrors []AutoInstallError `db:"auto_install_errors" json:"auto_install_errors"`
	RV                int64              `db:"rv" json:"-"`
	CreatedAt         time.Time          `db:"created_at" json:"created_at"`
	UpdatedAt         time.Time          `db:"updated_at" json:"updated_at"`
}

// AutoInstallError is an automatic install that failed. Viewers see Error: it must
// hold no secret and no values.
type AutoInstallError struct {
	Addon string `json:"addon"`
	Error string `json:"error"`
}

const clusterCols = `name, env, provider, labels, argocd_instance, argocd_endpoint, auth_strategy, auth_config, access_provider, access_config, inventory_source, inventory_missing, inventory_note, origin, record_servers, unfinished, records_forgotten, attempt, state, k8s_version, k8s_version_checked_at, refs_hash, refs_checked_at, last_error, auto_install_since, ` + shownAutoInstallErrors + `, rv, created_at, updated_at`

// shownAutoInstallErrors leaves out an addon that has a desired instance on the
// cluster, or had one since the error: somebody installed it. It also leaves out an
// addon that is not in the catalog any more, because nobody can install that.
const shownAutoInstallErrors = `(SELECT COALESCE(jsonb_agg(f ORDER BY n), '[]') FROM jsonb_array_elements(clusters.auto_install_errors) WITH ORDINALITY AS t (f, n)
	WHERE EXISTS (SELECT 1 FROM addons a WHERE a.name = f->>'addon')
		AND NOT EXISTS (SELECT 1 FROM instances i WHERE i.cluster = clusters.name AND i.addon = f->>'addon'
			AND (i.desired OR i.updated_at > (f->>'at')::timestamptz))) AS auto_install_errors`

// Info converts the row into what adapters see.
func (c Cluster) Info() adapter.ClusterInfo {
	return adapter.ClusterInfo{Name: c.Name, Env: c.Env, Provider: c.Provider, Labels: c.Labels, Endpoint: c.Endpoint, AuthConfig: c.AuthConfig, AccessConfig: c.AccessConfig}
}

// MadeNoRecord reports whether c is an onboarding that is not finished and
// certainly made no ArgoCD record. Such a row owns nothing in ArgoCD, so an
// adopt may take its name, and a DELETE ends it at once.
func (c Cluster) MadeNoRecord() bool {
	return c.State == ClusterOnboarding && c.Origin == OriginOnboarded && len(c.RecordServers) == 0
}

// Onboards reports whether c is still the ONBOARDING row that the call which got row
// from UpsertCluster works on. A call that lost the cluster lock can find the row of
// another call, also one with the same spec.
func (c Cluster) Onboards(row Cluster) bool {
	return c.State == ClusterOnboarding && c.Attempt == row.Attempt
}

// SameLife reports whether c is ONBOARDING or READY and still the cluster that row was
// read from: nobody removed it since, or used its name again. A push of a login that
// lost the cluster lock can find another one.
func (c Cluster) SameLife(row Cluster) bool {
	return (c.State == ClusterOnboarding || c.State == ClusterReady) && c.Attempt == row.Attempt
}

func (c *Cluster) defaults() {
	if c.Labels == nil {
		c.Labels = map[string]string{}
	}
	if len(c.AuthConfig) == 0 {
		c.AuthConfig = json.RawMessage(`{}`)
	}
	if len(c.AccessConfig) == 0 {
		c.AccessConfig = json.RawMessage(`{}`)
	}
	if c.AccessProvider == "" {
		c.AccessProvider = "inline"
	}
	if c.InventorySource == "" {
		c.InventorySource = "builtin"
	}
	if c.Origin == "" {
		c.Origin = OriginOnboarded
	}
	if c.State == "" {
		c.State = ClusterOnboarding
	}
}

// UpsertCluster inserts the cluster or replaces its spec fields (state kept
// from c). It locks the row for the rest of the transaction. It clears
// inventory_missing and inventory_note: they describe what an inventory said
// about the spec this call replaces. A row that was OFFBOARDED starts a new
// life: record_servers, records_forgotten and last_error of the old one are emptied,
// any other row keeps them. attempt is new each time. A trigger empties the
// auto_install columns when the new state is not READY.
func (t *Tx) UpsertCluster(c Cluster) (Cluster, error) {
	c.defaults()
	rows, err := t.tx.Query(t.ctx, `INSERT INTO clusters (name, env, provider, labels, argocd_instance, argocd_endpoint, auth_strategy, auth_config, access_provider, access_config, inventory_source, origin, state)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (name) DO UPDATE SET env = EXCLUDED.env, provider = EXCLUDED.provider, labels = EXCLUDED.labels,
			argocd_instance = EXCLUDED.argocd_instance, argocd_endpoint = EXCLUDED.argocd_endpoint, auth_strategy = EXCLUDED.auth_strategy,
			auth_config = EXCLUDED.auth_config, access_provider = EXCLUDED.access_provider, access_config = EXCLUDED.access_config,
			inventory_source = EXCLUDED.inventory_source, inventory_missing = false, inventory_note = '',
			origin = EXCLUDED.origin, state = EXCLUDED.state, unfinished = false, attempt = gen_random_uuid(),
			records_forgotten = clusters.records_forgotten AND clusters.state <> 'OFFBOARDED',
			record_servers = CASE WHEN clusters.state = 'OFFBOARDED' THEN '{}' ELSE clusters.record_servers END,
			last_error = CASE WHEN clusters.state = 'OFFBOARDED' THEN '' ELSE clusters.last_error END, rv = clusters.rv + 1, updated_at = now()
		RETURNING `+clusterCols,
		c.Name, c.Env, c.Provider, c.Labels, c.ArgoCDInstance, c.Endpoint, c.AuthStrategy, string(c.AuthConfig), c.AccessProvider, string(c.AccessConfig), c.InventorySource, c.Origin, c.State)
	return one[Cluster](rows, err)
}

// SetRecordServers replaces record_servers of cl, an onboarded cluster that is
// ONBOARDING or READY, for a push. cl is the row that the push works from. When the
// row has another state, or another call wrote it since (see Cluster.Attempt), it is
// an error: the caller must then not write to ArgoCD. So a push that lost the cluster
// lock before this makes no record after an offboard started, also when the name is
// used again. It does not bump rv: nothing a caller sees changed.
func (s *Store) SetRecordServers(ctx context.Context, cl Cluster, servers []string) error {
	return setPushServers(ctx, s.pool, cl, servers)
}

// SetRecordServers is Store.SetRecordServers inside the transaction.
func (t *Tx) SetRecordServers(cl Cluster, servers []string) error {
	return setPushServers(t.ctx, t.tx, cl, servers)
}

// ForgetOnboardingRecords empties record_servers of every onboarding of an ArgoCD
// instance that is not finished, also when it is being offboarded. The list does not
// say in which ArgoCD the records are, so call it when the url of the instance
// changes, in the same transaction and after UpdateArgoCDInstance, which has the
// first lock (see ShareArgoCDInstance). It sets records_forgotten in each row that it
// empties: the new url can also be a new address of the same ArgoCD, so the records
// can be in the old and in the new one. It does not bump rv.
func (t *Tx) ForgetOnboardingRecords(argocdInstance string) error {
	return t.Exec(`UPDATE clusters SET record_servers = '{}', records_forgotten = true WHERE argocd_instance = $1
		AND (state = 'ONBOARDING' OR state = 'OFFBOARDING' AND unfinished) AND record_servers <> '{}'`, argocdInstance)
}

// SetRecordServersOffboarding replaces record_servers for the offboard, which takes
// out the server of each record that it deleted. The cluster must be
// OFFBOARDING.
func (t *Tx) SetRecordServersOffboarding(name string, servers []string) error {
	tag, err := t.tx.Exec(t.ctx, `UPDATE clusters SET record_servers = $2 WHERE name = $1 AND state = 'OFFBOARDING' AND origin = 'onboarded'`, name, notNil(servers))
	if err == nil && tag.RowsAffected() != 1 {
		err = fmt.Errorf("store: cluster %s is not OFFBOARDING or was not onboarded", name)
	}
	return err
}

// execer is the pool or a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func setPushServers(ctx context.Context, db execer, cl Cluster, servers []string) error {
	tag, err := db.Exec(ctx, `UPDATE clusters SET record_servers = $2 WHERE name = $1 AND attempt = $3
		AND state IN ('ONBOARDING', 'READY') AND origin = 'onboarded'`, cl.Name, notNil(servers), cl.Attempt)
	if err == nil && tag.RowsAffected() != 1 {
		err = fmt.Errorf("store: cluster %s is not ONBOARDING or READY, was not onboarded, or another call wrote it", cl.Name)
	}
	return err
}

// notNil is servers, or an empty list for nil: the column takes no NULL.
func notNil(servers []string) []string {
	if servers == nil {
		return []string{}
	}
	return servers
}

// SetClusterState changes a cluster's state. It keeps record_servers. A trigger empties
// the auto_install columns when the new state is not READY. unfinished is
// true only while an onboarding that was not finished is offboarded. It comes from the
// old state, because an older build can leave it true in a row that it onboards again.
func (t *Tx) SetClusterState(name, state string) (Cluster, error) {
	rows, err := t.tx.Query(t.ctx, `UPDATE clusters SET state = $2,
		unfinished = $2 = 'OFFBOARDING' AND (state = 'ONBOARDING' AND origin = 'onboarded' OR state = 'OFFBOARDING' AND unfinished),
		records_forgotten = records_forgotten AND $2 = 'OFFBOARDING',
		rv = rv + 1, updated_at = now() WHERE name = $1 RETURNING `+clusterCols, name, state)
	return one[Cluster](rows, err)
}

// StartAutoInstalls marks a cluster that becomes READY in this transaction: its
// automatic installs must still be tried. StoreAutoInstalls ends that. It does not
// bump rv.
func (t *Tx) StartAutoInstalls(name string) (Cluster, error) {
	rows, err := t.tx.Query(t.ctx, `UPDATE clusters SET auto_install_since = now() WHERE name = $1 AND state = 'READY' RETURNING `+clusterCols, name)
	return one[Cluster](rows, err)
}

// WaitsForAutoInstalls reports whether the automatic installs of the cluster that
// became READY at since must still be tried. It is false when the cluster was
// offboarded, when the name is used again, and after the wait ended. It holds a
// share lock on the row, as ClusterState does, so a true stays true in this
// transaction.
func (t *Tx) WaitsForAutoInstalls(name string, since time.Time) (bool, error) {
	var state string
	var cur *time.Time
	err := t.tx.QueryRow(t.ctx, `SELECT state, auto_install_since FROM clusters WHERE name = $1 FOR SHARE`, name).Scan(&state, &cur)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil && state == ClusterReady && cur != nil && cur.Equal(since), err
}

// StoreAutoInstalls adds the automatic installs that failed to the row of the cluster of
// WaitsForAutoInstalls, and with done ends its wait. An addon that the row has already
// is left out; added are the others. When the cluster does not wait any more, it writes
// nothing and returns ErrNotFound. It does not bump rv.
func (t *Tx) StoreAutoInstalls(name string, since time.Time, failed []AutoInstallError, done bool) (c Cluster, added []AutoInstallError, err error) {
	var have []string
	err = t.tx.QueryRow(t.ctx, `SELECT `+failedAutoInstalls+` FROM clusters WHERE name = $1 AND state = 'READY' AND auto_install_since = $2 FOR UPDATE`, name, since).Scan(&have)
	if err != nil {
		return c, nil, mapErr(err)
	}
	added = []AutoInstallError{}
	for _, f := range failed {
		if !slices.Contains(have, f.Addon) {
			added, have = append(added, f), append(have, f.Addon)
		}
	}
	list, err := json.Marshal(added)
	if err != nil {
		return c, nil, err
	}
	rows, err := t.tx.Query(t.ctx, `UPDATE clusters SET auto_install_since = CASE WHEN $3 THEN NULL ELSE auto_install_since END,
		auto_install_errors = auto_install_errors ||
			(SELECT COALESCE(jsonb_agg(f || jsonb_build_object('at', now()) ORDER BY n), '[]') FROM jsonb_array_elements($2::jsonb) WITH ORDINALITY AS t (f, n))
		WHERE name = $1 RETURNING `+clusterCols, name, string(list), done)
	c, err = one[Cluster](rows, err)
	return c, added, err
}

// failedAutoInstalls names every addon in auto_install_errors, also the ones that
// shownAutoInstallErrors leaves out.
const failedAutoInstalls = `ARRAY(SELECT f->>'addon' FROM jsonb_array_elements(clusters.auto_install_errors) AS t (f))`

// AutoInstallsSoFar returns the addons whose automatic install failed already in this
// life of the cluster, and whether since is more than limit ago.
func (s *Store) AutoInstallsSoFar(ctx context.Context, name string, since time.Time, limit time.Duration) (failed []string, late bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT `+failedAutoInstalls+`, $2::timestamptz < now() - make_interval(secs => $3) FROM clusters WHERE name = $1`, name, since, limit.Seconds()).Scan(&failed, &late)
	return failed, late, mapErr(err)
}

// ClustersWaitingForAutoInstalls names the clusters that became READY more than age
// ago and whose automatic installs must still be tried, the oldest first.
func (s *Store) ClustersWaitingForAutoInstalls(ctx context.Context, age time.Duration) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT name FROM clusters WHERE state = 'READY' AND auto_install_since < now() - make_interval(secs => $1) ORDER BY auto_install_since, name`, age.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SetClusterLogin replaces the endpoint and auth config after a new login was
// pushed to ArgoCD, stores the hash of the refs it used, and clears last_error,
// but not a note.
func (t *Tx) SetClusterLogin(name string, ep adapter.Endpoint, authConfig json.RawMessage, refsHash string) (Cluster, error) {
	if len(authConfig) == 0 {
		authConfig = json.RawMessage(`{}`)
	}
	rows, err := t.tx.Query(t.ctx, `UPDATE clusters SET argocd_endpoint = $2, auth_config = $3, refs_hash = $4,
		last_error = CASE WHEN starts_with(last_error, $5) THEN last_error ELSE '' END, rv = rv + 1, updated_at = now()
		WHERE name = $1 RETURNING `+clusterCols, name, ep, string(authConfig), refsHash, NotePrefix)
	return one[Cluster](rows, err)
}

// SetClusterInventoryData writes the env, provider and labels an inventory
// reports for a cluster. It writes and bumps rv only when one of them
// changed, and reports whether it did. An unknown name is ErrNotFound.
func (t *Tx) SetClusterInventoryData(name, env, provider string, labels map[string]string) (bool, error) {
	if labels == nil {
		labels = map[string]string{}
	}
	tag, err := t.tx.Exec(t.ctx, `UPDATE clusters SET env = $2, provider = $3, labels = $4, rv = rv + 1, updated_at = now()
		WHERE name = $1 AND (env, provider, labels) IS DISTINCT FROM ($2, $3, $4::jsonb)`, name, env, provider, labels)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	var exists bool
	if err := t.tx.QueryRow(t.ctx, `SELECT EXISTS (SELECT 1 FROM clusters WHERE name = $1)`, name).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, ErrNotFound
	}
	return false, nil
}

// SetInventoryFlags records whether the cluster is missing from its
// inventory and the note about what the inventory reports. It does not bump
// rv, and it writes nothing when both are the same, so a re-read that finds
// nothing new does not wake the workers.
func (s *Store) SetInventoryFlags(ctx context.Context, name string, missing bool, note string) error {
	_, err := s.pool.Exec(ctx, `UPDATE clusters SET inventory_missing = $2, inventory_note = $3
		WHERE name = $1 AND (inventory_missing, inventory_note) IS DISTINCT FROM ($2, $3)`, name, missing, note)
	return err
}

// SetInventoryFlags is Store.SetInventoryFlags inside the transaction.
func (t *Tx) SetInventoryFlags(name string, missing bool, note string) error {
	_, err := t.tx.Exec(t.ctx, `UPDATE clusters SET inventory_missing = $2, inventory_note = $3
		WHERE name = $1 AND (inventory_missing, inventory_note) IS DISTINCT FROM ($2, $3)`, name, missing, note)
	return err
}

// GetClusterForUpdate reads and locks a cluster row.
func (t *Tx) GetClusterForUpdate(name string) (Cluster, error) {
	rows, err := t.tx.Query(t.ctx, `SELECT `+clusterCols+` FROM clusters WHERE name = $1 FOR UPDATE`, name)
	return one[Cluster](rows, err)
}

// GetCluster reads one cluster.
func (s *Store) GetCluster(ctx context.Context, name string) (Cluster, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+clusterCols+` FROM clusters WHERE name = $1`, name)
	return one[Cluster](rows, err)
}

// ClusterFilter narrows ListClusters. An empty field matches every cluster.
type ClusterFilter struct {
	Origin string
}

// ListClusters lists clusters by name.
func (s *Store) ListClusters(ctx context.Context, f ClusterFilter, p Page) ([]Cluster, string, error) {
	after, err := p.after()
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+clusterCols+` FROM clusters WHERE name > $1 AND ($3 = '' OR origin = $3) ORDER BY name LIMIT $2`, after, p.limit()+1, f.Origin)
	if err != nil {
		return nil, "", err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[Cluster])
	if err != nil {
		return nil, "", err
	}
	items, next := trim(items, p.limit(), func(c Cluster) string { return c.Name })
	return items, next, nil
}

// ClustersOf lists the clusters an ArgoCD instance manages, in any state.
func (s *Store) ClustersOf(ctx context.Context, argocdInstance string) ([]Cluster, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+clusterCols+` FROM clusters WHERE argocd_instance = $1 ORDER BY name`, argocdInstance)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Cluster])
}

// ClustersOfInventory lists the clusters whose inventory_source is inv, in
// any state.
func (s *Store) ClustersOfInventory(ctx context.Context, inv string) ([]Cluster, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+clusterCols+` FROM clusters WHERE inventory_source = $1 ORDER BY name`, inv)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Cluster])
}

// SetK8sVersion records the cluster's Kubernetes version and when it was read.
func (s *Store) SetK8sVersion(ctx context.Context, name, version string) error {
	_, err := s.pool.Exec(ctx, `UPDATE clusters SET k8s_version = $2, k8s_version_checked_at = now() WHERE name = $1`, name, version)
	return err
}

// SetClusterRefs records the refs hash and last error after a refresh check.
// It does not bump rv: nothing a caller can edit changed.
func (s *Store) SetClusterRefs(ctx context.Context, name, refsHash, lastError string) error {
	_, err := s.pool.Exec(ctx, `UPDATE clusters SET refs_hash = $2, last_error = $3, refs_checked_at = now() WHERE name = $1`, name, refsHash, lastError)
	return err
}

// NotePrefix starts a last_error that is not an error: it tells what a call
// that worked left for the user to do. Every error may replace it. A flow that
// only clears its own error leaves it.
const NotePrefix = "note: "

// RefreshErrorPrefix starts every last_error the credential refresh writes.
const RefreshErrorPrefix = "credential refresh: "

// RecordErrorPrefix starts the last_error about a second ArgoCD record that has
// the cluster's name: one of someone else, or one that a failed move left. It is
// also about a server that such a move reserved. It can
// stay for long, because the user may not own that record. So every other error may
// replace it, like a note. The reconciler looks again at least once per
// credential_refresh, and then it comes back.
const RecordErrorPrefix = "cluster record: "

// SetClusterRefsIf is SetClusterRefs for a caller that works from a row it read
// earlier: it writes only if the row still has version rv. It sets last_error
// only when setError is true and the current last_error is empty, starts with
// RefreshErrorPrefix, or is a note or a RecordErrorPrefix error (which "" does
// not clear): an error another flow set (a leftover record, a namespaces error)
// is never overwritten. It reports whether the row was written. It does not
// bump rv.
func (s *Store) SetClusterRefsIf(ctx context.Context, name string, rv int64, refsHash, lastError string, setError bool) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE clusters SET refs_hash = $3, refs_checked_at = now(),
		last_error = CASE WHEN $5 AND (last_error = '' OR starts_with(last_error, $6) OR ($4 <> '' AND (starts_with(last_error, $7) OR starts_with(last_error, $8)))) THEN $4 ELSE last_error END
		WHERE name = $1 AND rv = $2`, name, rv, refsHash, lastError, setError, RefreshErrorPrefix, NotePrefix, RecordErrorPrefix)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// SetClusterError records why the last attempt to reach the cluster failed.
// It does not bump rv, and it writes nothing when the text is the same, so a
// repeated error does not wake the workers again.
func (s *Store) SetClusterError(ctx context.Context, name, msg string) error {
	_, err := s.pool.Exec(ctx, `UPDATE clusters SET last_error = $2 WHERE name = $1 AND last_error IS DISTINCT FROM $2`, name, msg)
	return err
}

// SetClusterError records why the last attempt to reach the cluster failed,
// inside the transaction. It does not bump rv.
func (t *Tx) SetClusterError(name, msg string) (Cluster, error) {
	rows, err := t.tx.Query(t.ctx, `UPDATE clusters SET last_error = $2 WHERE name = $1 RETURNING `+clusterCols, name, msg)
	return one[Cluster](rows, err)
}

// ClusterState reads a cluster's state and holds a share lock on its row
// until the transaction ends. A state change (GetClusterForUpdate) waits for
// it, and it waits for a state change that is not committed yet.
func (t *Tx) ClusterState(name string) (string, error) {
	var state string
	err := t.tx.QueryRow(t.ctx, `SELECT state FROM clusters WHERE name = $1 FOR SHARE`, name).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return state, err
}

// IfClusterReady runs fn only while the cluster is READY, and holds a share
// lock on the cluster row while fn runs. A change of the cluster's state
// waits until fn returns, so a write that fn makes to ArgoCD is either done
// before the cluster leaves READY or not made at all. fn must not use the
// store. ran reports whether fn ran; err is fn's error as it returned it.
func (s *Store) IfClusterReady(ctx context.Context, name string, fn func() error) (ran bool, err error) {
	err = s.InTx(ctx, func(tx *Tx) error {
		state, err := tx.ClusterState(name)
		if err != nil || state != ClusterReady {
			return err
		}
		ran = true
		return fn()
	})
	return ran, err
}
