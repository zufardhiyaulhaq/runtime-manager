package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"k8s.io/apimachinery/pkg/labels"
)

// Addon is a catalog component.
type Addon struct {
	Name                string    `db:"name" json:"name"`
	Category            string    `db:"category" json:"category"`
	Type                string    `db:"type" json:"type"`
	TargetNamespace     string    `db:"target_namespace" json:"target_namespace"`
	DependsOn           []string  `db:"depends_on" json:"depends_on"`
	AllowFreeformValues bool      `db:"allow_freeform_values" json:"allow_freeform_values"`
	InstallSelector     string    `db:"install_selector" json:"install_selector"`
	UninstallPolicy     string    `db:"uninstall_policy" json:"uninstall_policy"`
	Source              string    `db:"source" json:"source"`
	RV                  int64     `db:"rv" json:"-"`
	CreatedAt           time.Time `db:"created_at" json:"created_at"`
	UpdatedAt           time.Time `db:"updated_at" json:"updated_at"`
}

// Artifact is where a version's chart lives.
type Artifact struct {
	RepoURL        string `json:"repo_url"`
	Chart          string `json:"chart"`
	TargetRevision string `json:"target_revision"`
}

// ArgoCDOptions are per-version Application settings.
type ArgoCDOptions struct {
	SyncOptions       []string         `json:"sync_options,omitempty"`
	IgnoreDifferences []map[string]any `json:"ignore_differences,omitempty"`
	SyncWave          *int             `json:"sync_wave,omitempty"`
}

// SecretRef is a Secret an addon needs; a checklist item only.
type SecretRef struct {
	Name      string   `json:"name"`
	Namespace string   `json:"namespace"`
	Keys      []string `json:"keys,omitempty"`
}

// AddonVersion is one approved version of an addon.
type AddonVersion struct {
	Addon           string          `db:"addon" json:"addon"`
	Version         string          `db:"version" json:"version"`
	Artifact        Artifact        `db:"artifact" json:"artifact"`
	DefaultValues   map[string]any  `db:"default_values" json:"default_values"`
	ValuesSchema    json.RawMessage `db:"values_schema" json:"values_schema"`
	K8sMin          string          `db:"k8s_min" json:"k8s_min"`
	K8sMax          string          `db:"k8s_max" json:"k8s_max"`
	ArgoCD          ArgoCDOptions   `db:"argocd" json:"argocd"`
	RequiresSecrets []SecretRef     `db:"requires_secrets" json:"requires_secrets"`
	Status          string          `db:"status" json:"status"`
	RV              int64           `db:"rv" json:"-"`
	CreatedAt       time.Time       `db:"created_at" json:"created_at"`
	UpdatedAt       time.Time       `db:"updated_at" json:"updated_at"`
}

// Overlay holds admin values for clusters that match a selector.
type Overlay struct {
	Addon     string         `db:"addon" json:"addon"`
	Name      string         `db:"name" json:"name"`
	Selector  string         `db:"selector" json:"selector"`
	Priority  int            `db:"priority" json:"priority"`
	Values    map[string]any `db:"values" json:"values"`
	Source    string         `db:"source" json:"source"`
	RV        int64          `db:"rv" json:"-"`
	CreatedAt time.Time      `db:"created_at" json:"created_at"`
	UpdatedAt time.Time      `db:"updated_at" json:"updated_at"`
}

const (
	addonCols   = `name, category, type, target_namespace, depends_on, allow_freeform_values, install_selector, uninstall_policy, source, rv, created_at, updated_at`
	versionCols = `addon, version, artifact, default_values, values_schema, k8s_min, k8s_max, argocd, requires_secrets, status, rv, created_at, updated_at`
	overlayCols = `addon, name, selector, priority, "values", source, rv, created_at, updated_at`
)

func (a *Addon) defaults() {
	if a.Type == "" {
		a.Type = "argocd-helm"
	}
	if a.UninstallPolicy == "" {
		a.UninstallPolicy = "cascade"
	}
	if a.Source == "" {
		a.Source = "api"
	}
	if a.DependsOn == nil {
		a.DependsOn = []string{}
	}
}

func (v *AddonVersion) defaults() {
	if v.Status == "" {
		v.Status = "available"
	}
	if v.DefaultValues == nil {
		v.DefaultValues = map[string]any{}
	}
	if len(v.ValuesSchema) == 0 {
		v.ValuesSchema = json.RawMessage(`{}`)
	}
	if v.RequiresSecrets == nil {
		v.RequiresSecrets = []SecretRef{}
	}
}

func (o *Overlay) defaults() {
	if o.Values == nil {
		o.Values = map[string]any{}
	}
	if o.Source == "" {
		o.Source = "api"
	}
}

// one runs a query that returns one row and maps errors.
func one[T any](rows pgx.Rows, err error) (T, error) {
	var zero T
	if err != nil {
		return zero, mapErr(err)
	}
	v, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[T])
	if err != nil {
		return zero, mapErr(err)
	}
	return v, nil
}

func mapErr(err error) error {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case isUnique(err):
		return fmt.Errorf("%w: %v", ErrExists, err)
	case isFK(err):
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	return err
}

// updated maps "no row updated" to ErrNotFound or ErrConflict.
func (t *Tx) updated(err error, existsSQL string, args ...any) error {
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	var exists bool
	if e := t.tx.QueryRow(t.ctx, existsSQL, args...).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return ErrConflict
	}
	return ErrNotFound
}

// lockRV locks a row and checks its rv before a delete.
func (t *Tx) lockRV(sql string, ifMatch int64, args ...any) error {
	var rv int64
	if err := t.tx.QueryRow(t.ctx, sql, args...).Scan(&rv); err != nil {
		return mapErr(err)
	}
	if rv != ifMatch {
		return ErrConflict
	}
	return nil
}

// LockAddon reads an addon and locks its row until the transaction ends. An
// exclusive lock is for a write to the addon; a shared lock is for a write to
// its versions or overlays. Both wait for a transaction that is changing the
// addon, so the caller sees its latest owner.
func (t *Tx) LockAddon(name string, exclusive bool) (Addon, error) {
	mode := `FOR SHARE`
	if exclusive {
		mode = `FOR UPDATE`
	}
	rows, err := t.tx.Query(t.ctx, `SELECT `+addonCols+` FROM addons WHERE name = $1 `+mode, name)
	return one[Addon](rows, err)
}

// CreateAddon inserts an addon.
func (t *Tx) CreateAddon(a Addon) (Addon, error) {
	a.defaults()
	rows, err := t.tx.Query(t.ctx, `INSERT INTO addons (name, category, type, target_namespace, depends_on, allow_freeform_values, install_selector, uninstall_policy, source)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+addonCols,
		a.Name, a.Category, a.Type, a.TargetNamespace, a.DependsOn, a.AllowFreeformValues, a.InstallSelector, a.UninstallPolicy, a.Source)
	return one[Addon](rows, err)
}

// UpdateAddon replaces an addon's fields when its rv equals ifMatch.
func (t *Tx) UpdateAddon(a Addon, ifMatch int64) (Addon, error) {
	a.defaults()
	rows, err := t.tx.Query(t.ctx, `UPDATE addons SET category = $2, type = $3, target_namespace = $4, depends_on = $5, allow_freeform_values = $6,
		install_selector = $7, uninstall_policy = $8, source = $9, rv = rv + 1, updated_at = now()
		WHERE name = $1 AND rv = $10 RETURNING `+addonCols,
		a.Name, a.Category, a.Type, a.TargetNamespace, a.DependsOn, a.AllowFreeformValues, a.InstallSelector, a.UninstallPolicy, a.Source, ifMatch)
	out, err := one[Addon](rows, err)
	return out, t.updated(err, `SELECT EXISTS (SELECT 1 FROM addons WHERE name = $1)`, a.Name)
}

// InUse reports whether any instance uses the addon (version "" means any
// version of it).
func (s *Store) InUse(ctx context.Context, addon, version string) (bool, error) {
	var used bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM instances WHERE addon = $1 AND ($2 = '' OR version = $2))`, addon, version).Scan(&used)
	return used, err
}

// DeleteAddon deletes an addon, its versions and overlays; refused while any instance uses it.
func (t *Tx) DeleteAddon(name string, ifMatch int64) error {
	if err := t.lockRV(`SELECT rv FROM addons WHERE name = $1 FOR UPDATE`, ifMatch, name); err != nil {
		return err
	}
	var used bool
	if err := t.tx.QueryRow(t.ctx, `SELECT EXISTS (SELECT 1 FROM instances WHERE addon = $1)`, name).Scan(&used); err != nil {
		return err
	}
	if used {
		return fmt.Errorf("%w: addon %s has instances", ErrInUse, name)
	}
	for _, q := range []string{`DELETE FROM overlays WHERE addon = $1`, `DELETE FROM addon_versions WHERE addon = $1`, `DELETE FROM addons WHERE name = $1`} {
		if err := t.Exec(q, name); err != nil {
			return err
		}
	}
	return nil
}

// GetAddon reads one addon.
func (s *Store) GetAddon(ctx context.Context, name string) (Addon, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+addonCols+` FROM addons WHERE name = $1`, name)
	return one[Addon](rows, err)
}

// ListAddons lists addons by name.
func (s *Store) ListAddons(ctx context.Context, p Page) ([]Addon, string, error) {
	after, err := p.after()
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+addonCols+` FROM addons WHERE name > $1 ORDER BY name LIMIT $2`, after, p.limit()+1)
	if err != nil {
		return nil, "", err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[Addon])
	if err != nil {
		return nil, "", err
	}
	items, next := trim(items, p.limit(), func(a Addon) string { return a.Name })
	return items, next, nil
}

// demoteDefault sets any other default version of the addon to available.
func (t *Tx) demoteDefault(v AddonVersion) error {
	if v.Status != "default" {
		return nil
	}
	return t.Exec(`UPDATE addon_versions SET status = 'available', rv = rv + 1, updated_at = now() WHERE addon = $1 AND status = 'default' AND version <> $2`, v.Addon, v.Version)
}

// CreateAddonVersion inserts a version.
func (t *Tx) CreateAddonVersion(v AddonVersion) (AddonVersion, error) {
	v.defaults()
	if err := t.demoteDefault(v); err != nil {
		return AddonVersion{}, err
	}
	rows, err := t.tx.Query(t.ctx, `INSERT INTO addon_versions (addon, version, artifact, default_values, values_schema, k8s_min, k8s_max, argocd, requires_secrets, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+versionCols,
		v.Addon, v.Version, v.Artifact, v.DefaultValues, string(v.ValuesSchema), v.K8sMin, v.K8sMax, v.ArgoCD, v.RequiresSecrets, v.Status)
	return one[AddonVersion](rows, err)
}

// UpdateAddonVersion replaces a version's fields when its rv equals ifMatch.
func (t *Tx) UpdateAddonVersion(v AddonVersion, ifMatch int64) (AddonVersion, error) {
	v.defaults()
	if err := t.demoteDefault(v); err != nil {
		return AddonVersion{}, err
	}
	rows, err := t.tx.Query(t.ctx, `UPDATE addon_versions SET artifact = $3, default_values = $4, values_schema = $5, k8s_min = $6, k8s_max = $7,
		argocd = $8, requires_secrets = $9, status = $10, rv = rv + 1, updated_at = now()
		WHERE addon = $1 AND version = $2 AND rv = $11 RETURNING `+versionCols,
		v.Addon, v.Version, v.Artifact, v.DefaultValues, string(v.ValuesSchema), v.K8sMin, v.K8sMax, v.ArgoCD, v.RequiresSecrets, v.Status, ifMatch)
	out, err := one[AddonVersion](rows, err)
	return out, t.updated(err, `SELECT EXISTS (SELECT 1 FROM addon_versions WHERE addon = $1 AND version = $2)`, v.Addon, v.Version)
}

// DeleteAddonVersion deletes a version; refused while an instance runs it.
func (t *Tx) DeleteAddonVersion(addon, version string, ifMatch int64) error {
	if err := t.lockRV(`SELECT rv FROM addon_versions WHERE addon = $1 AND version = $2 FOR UPDATE`, ifMatch, addon, version); err != nil {
		return err
	}
	var used bool
	if err := t.tx.QueryRow(t.ctx, `SELECT EXISTS (SELECT 1 FROM instances WHERE addon = $1 AND version = $2)`, addon, version).Scan(&used); err != nil {
		return err
	}
	if used {
		return fmt.Errorf("%w: version %s/%s has instances", ErrInUse, addon, version)
	}
	return t.Exec(`DELETE FROM addon_versions WHERE addon = $1 AND version = $2`, addon, version)
}

// GetAddonVersion reads one version.
func (s *Store) GetAddonVersion(ctx context.Context, addon, version string) (AddonVersion, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+versionCols+` FROM addon_versions WHERE addon = $1 AND version = $2`, addon, version)
	return one[AddonVersion](rows, err)
}

// GetDefaultVersion reads the addon's default version.
func (s *Store) GetDefaultVersion(ctx context.Context, addon string) (AddonVersion, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+versionCols+` FROM addon_versions WHERE addon = $1 AND status = 'default'`, addon)
	return one[AddonVersion](rows, err)
}

// ListAddonVersions lists an addon's versions by version string.
func (s *Store) ListAddonVersions(ctx context.Context, addon string, p Page) ([]AddonVersion, string, error) {
	after, err := p.after()
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+versionCols+` FROM addon_versions WHERE addon = $1 AND version > $2 ORDER BY version LIMIT $3`, addon, after, p.limit()+1)
	if err != nil {
		return nil, "", err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[AddonVersion])
	if err != nil {
		return nil, "", err
	}
	items, next := trim(items, p.limit(), func(v AddonVersion) string { return v.Version })
	return items, next, nil
}

// CatalogRepoURLs returns the distinct chart repos of all versions.
func (s *Store) CatalogRepoURLs(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT artifact->>'repo_url' FROM addon_versions WHERE artifact->>'repo_url' <> '' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CreateOverlay inserts an overlay.
func (t *Tx) CreateOverlay(o Overlay) (Overlay, error) {
	o.defaults()
	if _, err := labels.Parse(o.Selector); err != nil {
		return Overlay{}, fmt.Errorf("selector: %w", err)
	}
	rows, err := t.tx.Query(t.ctx, `INSERT INTO overlays (addon, name, selector, priority, "values", source) VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+overlayCols,
		o.Addon, o.Name, o.Selector, o.Priority, o.Values, o.Source)
	return one[Overlay](rows, err)
}

// UpdateOverlay replaces an overlay's fields when its rv equals ifMatch.
func (t *Tx) UpdateOverlay(o Overlay, ifMatch int64) (Overlay, error) {
	o.defaults()
	if _, err := labels.Parse(o.Selector); err != nil {
		return Overlay{}, fmt.Errorf("selector: %w", err)
	}
	rows, err := t.tx.Query(t.ctx, `UPDATE overlays SET selector = $3, priority = $4, "values" = $5, source = $6, rv = rv + 1, updated_at = now()
		WHERE addon = $1 AND name = $2 AND rv = $7 RETURNING `+overlayCols,
		o.Addon, o.Name, o.Selector, o.Priority, o.Values, o.Source, ifMatch)
	out, err := one[Overlay](rows, err)
	return out, t.updated(err, `SELECT EXISTS (SELECT 1 FROM overlays WHERE addon = $1 AND name = $2)`, o.Addon, o.Name)
}

// DeleteOverlay deletes an overlay; refused while it matches a cluster that
// has an enabled instance of its addon.
func (t *Tx) DeleteOverlay(addon, name string, ifMatch int64) error {
	var sel string
	var rv int64
	if err := t.tx.QueryRow(t.ctx, `SELECT selector, rv FROM overlays WHERE addon = $1 AND name = $2 FOR UPDATE`, addon, name).Scan(&sel, &rv); err != nil {
		return mapErr(err)
	}
	if rv != ifMatch {
		return ErrConflict
	}
	selector, err := labels.Parse(sel)
	if err != nil {
		return err
	}
	rows, err := t.tx.Query(t.ctx, `SELECT DISTINCT c.name, c.labels FROM clusters c JOIN instances i ON i.cluster = c.name WHERE i.addon = $1 AND i.desired`, addon)
	if err != nil {
		return err
	}
	type row struct {
		Name   string            `db:"name"`
		Labels map[string]string `db:"labels"`
	}
	clusters, err := pgx.CollectRows(rows, pgx.RowToStructByName[row])
	if err != nil {
		return err
	}
	for _, c := range clusters {
		if selector.Matches(labels.Set(c.Labels)) {
			return fmt.Errorf("%w: overlay %s/%s matches cluster %s", ErrInUse, addon, name, c.Name)
		}
	}
	return t.Exec(`DELETE FROM overlays WHERE addon = $1 AND name = $2`, addon, name)
}

// GetOverlay reads one overlay.
func (s *Store) GetOverlay(ctx context.Context, addon, name string) (Overlay, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+overlayCols+` FROM overlays WHERE addon = $1 AND name = $2`, addon, name)
	return one[Overlay](rows, err)
}

// ListOverlays lists an addon's overlays by name.
func (s *Store) ListOverlays(ctx context.Context, addon string, p Page) ([]Overlay, string, error) {
	after, err := p.after()
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+overlayCols+` FROM overlays WHERE addon = $1 AND name > $2 ORDER BY name LIMIT $3`, addon, after, p.limit()+1)
	if err != nil {
		return nil, "", err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[Overlay])
	if err != nil {
		return nil, "", err
	}
	items, next := trim(items, p.limit(), func(o Overlay) string { return o.Name })
	return items, next, nil
}

// AllOverlays returns every overlay of an addon, unpaged, for value building.
func (s *Store) AllOverlays(ctx context.Context, addon string) ([]Overlay, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+overlayCols+` FROM overlays WHERE addon = $1 ORDER BY priority, name`, addon)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Overlay])
}

// AllAddons returns every addon, unpaged, ordered by name.
func (s *Store) AllAddons(ctx context.Context) ([]Addon, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+addonCols+` FROM addons ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Addon])
}
