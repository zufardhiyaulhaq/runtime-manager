package instances

import (
	"context"
	"errors"
	"net/http"
	"regexp"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/driver/argocdhelm"
)

// ImportRequest is the body of :import. It records an addon that another
// tool installed, as it is today.
type ImportRequest struct {
	Addon     string `json:"addon"`
	Version   string `json:"version"`
	Namespace string `json:"namespace"`
	// ReleaseName is the Helm release name the other tool used. Empty means
	// the instance name.
	ReleaseName string         `json:"release_name"`
	Values      map[string]any `json:"values"`
}

// maxReleaseName is Helm's limit on a release name.
const maxReleaseName = 53

// releaseName is Helm's release name rule: lowercase DNS labels separated by
// dots. Each label starts and ends with a letter or digit.
var releaseName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// Import writes an IMPORTED, desired row for an addon another tool
// installed. It creates no Operation and no Application: the reconciler
// skips IMPORTED rows until an adopt. The version is any text (it need not
// be in the catalog) and the values are stored as given; adopt checks both.
//
// The row may be absent (created is true), IMPORTED, or MANAGED and fully
// uninstalled (desired false and observed_generation == generation). Any
// other MANAGED row is 409. An existing row needs If-Match. Over an existing
// row the generation moves on by one, as a PUT re-install does, so an adopt
// starts from a generation no Application had before.
func (s *Service) Import(ctx context.Context, p adapter.Principal, cluster, name string, req ImportRequest, ifMatch *int64) (inst store.Instance, created bool, err error) {
	if err := s.importRules(ctx, cluster, name, &req); err != nil {
		return inst, false, err
	}
	vals := req.Values
	if vals == nil {
		vals = map[string]any{}
	}
	next := store.Instance{Cluster: cluster, Instance: name, Addon: req.Addon, Namespace: req.Namespace, Version: req.Version,
		Values: vals, Desired: true, ManagementMode: "IMPORTED", ReleaseName: req.ReleaseName, Generation: 1, State: store.StateUnknown}
	err = s.Store.InTx(ctx, func(tx *store.Tx) error {
		if err := clusterReady(tx, cluster); err != nil {
			return err
		}
		cur, err := tx.GetInstanceForUpdate(cluster, name)
		var before any
		switch {
		case errors.Is(err, store.ErrNotFound):
			if ifMatch != nil {
				return store.ErrConflict
			}
			created = true
		case err != nil:
			return err
		default:
			if cur.ManagementMode != "IMPORTED" && (cur.Desired || cur.ObservedGeneration != cur.Generation) {
				return fail(http.StatusConflict, "instance is managed; uninstall it first")
			}
			if ifMatch == nil {
				return fail(http.StatusPreconditionRequired, "instance %s exists; send If-Match with its ETag", name)
			}
			if *ifMatch != cur.RV {
				return store.ErrConflict
			}
			// A waiting or running change (an adopt) was for the old spec.
			if err := tx.SupersedeOthers(cluster, name, ""); err != nil {
				return err
			}
			before = cur
			next.RV, next.Generation = cur.RV, cur.Generation+1
		}
		if inst, err = tx.PutInstance(next); err != nil {
			return err
		}
		if inst.ManagementMode != "IMPORTED" {
			// PutInstance keeps the mode of an existing row.
			if err := tx.SetInstanceManagementMode(cluster, name, "IMPORTED"); err != nil {
				return err
			}
			if inst, err = tx.GetInstanceForUpdate(cluster, name); err != nil {
				return err
			}
		}
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: "import", ObjectKind: "instance", ObjectKey: cluster + "/" + name, Before: before, After: inst})
	})
	if err != nil {
		return store.Instance{}, false, err
	}
	return inst, created, nil
}

// importRules checks what :import can check without the row: the cluster,
// the names and the addon. It fills the default release name.
func (s *Service) importRules(ctx context.Context, cluster, name string, req *ImportRequest) error {
	if name == NamespacesInstance {
		return fail(http.StatusUnprocessableEntity, "instance name %s is reserved", name)
	}
	cl, err := s.Store.GetCluster(ctx, cluster)
	if errors.Is(err, store.ErrNotFound) {
		return fail(http.StatusNotFound, "cluster %s does not exist", cluster)
	}
	if err != nil {
		return err
	}
	if cl.State != store.ClusterReady {
		return fail(http.StatusConflict, "cluster %s is %s, not READY", cluster, cl.State)
	}
	if !validate.DNSLabel(name) {
		return fail(http.StatusUnprocessableEntity, "instance name %q must be a DNS label", name)
	}
	if _, err := argocdhelm.ApplicationName(cluster, name); err != nil {
		return fail(http.StatusUnprocessableEntity, "%v", err)
	}
	if _, err := s.Store.GetAddon(ctx, req.Addon); errors.Is(err, store.ErrNotFound) {
		return fail(http.StatusUnprocessableEntity, "addon %q does not exist", req.Addon)
	} else if err != nil {
		return err
	}
	if req.Version == "" {
		return fail(http.StatusUnprocessableEntity, "give the version that is installed")
	}
	if !validate.DNSLabel(req.Namespace) {
		return fail(http.StatusUnprocessableEntity, "namespace %q must be a DNS label", req.Namespace)
	}
	if req.ReleaseName == "" {
		req.ReleaseName = name
	}
	if len(req.ReleaseName) > maxReleaseName || !releaseName.MatchString(req.ReleaseName) {
		return fail(http.StatusUnprocessableEntity, "release name %q must be lowercase DNS labels separated by dots, at most %d characters", req.ReleaseName, maxReleaseName)
	}
	return nil
}
