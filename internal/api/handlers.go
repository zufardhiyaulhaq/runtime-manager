package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adopt"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterops"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/inventory"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/login"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/namespaces"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// validName writes 422 and returns false when name is not a DNS label.
func validName(w http.ResponseWriter, what, name string) bool {
	if !validate.DNSLabel(name) {
		WriteProblem(w, http.StatusUnprocessableEntity, "", fmt.Sprintf("%s %q must be a DNS label (a-z, 0-9, -; at most 63)", what, name))
		return false
	}
	return true
}

// Services are the domain services handlers call.
type Services struct {
	Creds      adapter.CredentialStore
	Registry   adapter.ArgoCDRegistry
	NewArgoCD  func(adapter.ArgoCDInstance) *argocd.Client
	Adopt      *adopt.Service
	Onboard    *onboard.Service
	Instances  *instances.Service
	ClusterOps *clusterops.Service
	Namespaces *namespaces.Service
	Approval   *approval.Service
	Inventory  *inventory.Service
	// Catalog lists the catalog sources; the leader runs their syncs.
	Catalog *catalog.Syncer
	// Login is the browser login. Nil means that neither auth.oidc nor
	// auth.static_tokens is configured, and every /auth route answers 404.
	Login *login.Flow
}

// handlers maps operationIds to their handlers; others answer 501.
func (s *Server) handlers() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"listArgoCDInstances":   s.listArgoCDInstances,
		"createArgoCDInstance":  s.createArgoCDInstance,
		"getArgoCDInstance":     s.getArgoCDInstance,
		"updateArgoCDInstance":  s.updateArgoCDInstance,
		"deleteArgoCDInstance":  s.deleteArgoCDInstance,
		"putArgoCDCredentials":  s.putArgoCDCredentials,
		"listUnmanagedClusters": s.listUnmanagedClusters,
		"resetDeleteBreaker":    s.resetDeleteBreaker,
		"listAddons":            s.listAddons,
		"createAddon":           s.createAddon,
		"getAddon":              s.getAddon,
		"updateAddon":           s.updateAddon,
		"deleteAddon":           s.deleteAddon,
		"listAddonVersions":     s.listAddonVersions,
		"createAddonVersion":    s.createAddonVersion,
		"getAddonVersion":       s.getAddonVersion,
		"updateAddonVersion":    s.updateAddonVersion,
		"deleteAddonVersion":    s.deleteAddonVersion,
		"listOverlays":          s.listOverlays,
		"createOverlay":         s.createOverlay,
		"getOverlay":            s.getOverlay,
		"updateOverlay":         s.updateOverlay,
		"deleteOverlay":         s.deleteOverlay,
		"listClusters":          s.listClusters,
		"onboardCluster":        s.onboardCluster,
		"adoptCluster":          s.adoptCluster,
		"getCluster":            s.getCluster,
		"getCapabilities":       s.getCapabilities,
		"offboardCluster":       s.offboardCluster,
		"putArgoCDAuth":         s.putArgoCDAuth,
		"patchArgoCDEndpoint":   s.patchArgoCDEndpoint,
		"rotateClusterToken":    s.rotateClusterToken,
		"listAudit":             s.listAudit,
		"listOrphans":           s.listOrphans,
		"listInstances":         s.listInstances,
		"getInstance":           s.getInstance,
		"putInstance":           s.putInstance,
		"deleteInstance":        s.deleteInstance,
		"previewInstance":       s.previewInstance,
		"importInstance":        s.importInstance,
		"adoptInstance":         s.adoptInstance,
		"listNamespaces":        s.listNamespaces,
		"getNamespace":          s.getNamespace,
		"putNamespace":          s.putNamespace,
		"deleteNamespace":       s.deleteNamespace,
		"listOperations":        s.listOperations,
		"getOperation":          s.getOperation,
		"cancelOperation":       s.cancelOperation,
		"approvalCallback":      s.approvalCallback,
		"listInventories":       s.listInventories,
		"listCatalogSources":    s.listCatalogSources,
		"createCatalogSource":   s.createCatalogSource,
		"testCatalogSource":     s.testCatalogSource,
		"getCatalogSource":      s.getCatalogSource,
		"updateCatalogSource":   s.updateCatalogSource,
		"deleteCatalogSource":   s.deleteCatalogSource,
		"syncCatalogSource":     s.syncCatalogSource,
		"getMe":                 s.getMe,
		"getSummary":            s.getSummary,
		"authLogin":             s.withLogin(func(f *login.Flow) http.HandlerFunc { return f.Start }),
		"authCallback":          s.withLogin(func(f *login.Flow) http.HandlerFunc { return f.Callback }),
		"authTokenLogin":        s.withLogin(func(f *login.Flow) http.HandlerFunc { return f.TokenLogin }),
		"authLogout":            s.withLogin(func(f *login.Flow) http.HandlerFunc { return f.Logout }),
	}
}

// withLogin serves a route of the browser login, or 404 when login is not
// configured.
func (s *Server) withLogin(h func(*login.Flow) http.HandlerFunc) http.HandlerFunc {
	if s.d.Login == nil {
		return func(w http.ResponseWriter, _ *http.Request) {
			WriteProblem(w, http.StatusNotFound, "", "login is not configured")
		}
	}
	return h(s.d.Login)
}

// boolQuery reads a query parameter that is true or false; without it, it is false. ok is
// false when the answer is written already.
func boolQuery(w http.ResponseWriter, r *http.Request, name string) (on, ok bool) {
	switch r.URL.Query().Get(name) {
	case "", "false":
		return false, true
	case "true":
		return true, true
	}
	WriteProblem(w, http.StatusBadRequest, "", name+" must be true or false")
	return false, false
}

// page reads limit and cursor.
func page(w http.ResponseWriter, r *http.Request) (store.Page, bool) {
	p := store.Page{Cursor: r.URL.Query().Get("cursor")}
	if l := r.URL.Query().Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > 500 {
			WriteProblem(w, http.StatusBadRequest, "", "limit must be 1 to 500")
			return p, false
		}
		p.Limit = n
	}
	return p, true
}

func writeList[T any](w http.ResponseWriter, items []T, next string) {
	if items == nil {
		items = []T{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}

// patch applies a PATCH body to cur: each top-level field it names replaces
// the current one. Fields in immutable may be sent only with their current value.
func patch[T any](w http.ResponseWriter, r *http.Request, cur T, immutable ...string) (T, bool) {
	var zero T
	var body map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		WriteProblem(w, http.StatusBadRequest, "", "invalid JSON body: "+err.Error())
		return zero, false
	}
	raw, _ := json.Marshal(cur)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	for k, v := range body {
		old, known := m[k]
		if !known {
			WriteProblem(w, http.StatusBadRequest, "", fmt.Sprintf("unknown field %q", k))
			return zero, false
		}
		for _, f := range immutable {
			if f == k && !jsonEqual(old, v) {
				WriteProblem(w, http.StatusUnprocessableEntity, "", fmt.Sprintf("field %q cannot change", k))
				return zero, false
			}
		}
		m[k] = v
	}
	merged, _ := json.Marshal(m)
	var out T
	if err := json.Unmarshal(merged, &out); err != nil {
		WriteProblem(w, http.StatusBadRequest, "", "invalid field value: "+err.Error())
		return zero, false
	}
	// Fields the API never shows (json:"-") keep their current value.
	copyHidden(&out, cur)
	return out, true
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(x, y)
}

func copyHidden[T any](dst *T, src T) {
	dv, sv := reflect.ValueOf(dst).Elem(), reflect.ValueOf(src)
	if dv.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < dv.NumField(); i++ {
		if dv.Type().Field(i).Tag.Get("json") == "-" {
			dv.Field(i).Set(sv.Field(i))
		}
	}
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListAudit(r.Context(), store.AuditFilter{Object: r.URL.Query().Get("object"), Actor: r.URL.Query().Get("actor")}, p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) listOrphans(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	items, next, err := s.d.Store.ListOrphans(r.Context(), store.OrphanFilter{Cluster: q.Get("cluster"), ArgoCDInstance: q.Get("argocd_instance")}, p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

// audit writes an audit row for the caller in tx.
func audit(tx *store.Tx, r *http.Request, action, kind, key string, before, after any) error {
	return tx.Audit(store.AuditEntry{Actor: PrincipalFrom(r.Context()).Subject, Action: action, ObjectKind: kind, ObjectKey: key, Before: before, After: after})
}

// listInventories lists the configured inventories and the result of the
// last re-read of each.
func (s *Server) listInventories(w http.ResponseWriter, r *http.Request) {
	items := []inventory.Status{}
	if s.d.Inventory != nil {
		var err error
		if items, err = s.d.Inventory.Statuses(r.Context()); err != nil {
			s.storeErr(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
