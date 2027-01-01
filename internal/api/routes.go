package api

import (
	"net/http"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// route is one operation of api/openapi.yaml.
type route struct {
	method, template, opID string
	action                 adapter.Action
}

const (
	read  = adapter.ActionRead
	write = adapter.ActionWriteInstance
	admin = adapter.ActionAdmin
)

// ActionAnonymous is the action of a route that needs no login. The handler
// of such a route must check the request itself (the approval callback checks
// the gate's signature). Only routes that name it skip the login.
const ActionAnonymous adapter.Action = "anonymous"

// ActionSelf is the action of a route about the caller itself (GET /v1/me,
// POST /auth/logout).
// It needs a principal but no role.
const ActionSelf adapter.Action = "self"

var routes = []route{
	{"GET", "/v1/argocd-instances", "listArgoCDInstances", read},
	{"POST", "/v1/argocd-instances", "createArgoCDInstance", admin},
	{"GET", "/v1/argocd-instances/{i}", "getArgoCDInstance", read},
	{"PATCH", "/v1/argocd-instances/{i}", "updateArgoCDInstance", admin},
	{"DELETE", "/v1/argocd-instances/{i}", "deleteArgoCDInstance", admin},
	{"PUT", "/v1/argocd-instances/{i}/credentials", "putArgoCDCredentials", admin},
	{"POST", "/v1/argocd-instances/{i}:reset-delete-breaker", "resetDeleteBreaker", admin},
	{"GET", "/v1/argocd-instances/{i}/unmanaged-clusters", "listUnmanagedClusters", read},
	{"GET", "/v1/addons", "listAddons", read},
	{"POST", "/v1/addons", "createAddon", admin},
	{"GET", "/v1/addons/{a}", "getAddon", read},
	{"PATCH", "/v1/addons/{a}", "updateAddon", admin},
	{"DELETE", "/v1/addons/{a}", "deleteAddon", admin},
	{"GET", "/v1/addons/{a}/versions", "listAddonVersions", read},
	{"POST", "/v1/addons/{a}/versions", "createAddonVersion", admin},
	{"GET", "/v1/addons/{a}/versions/{v}", "getAddonVersion", read},
	{"PATCH", "/v1/addons/{a}/versions/{v}", "updateAddonVersion", admin},
	{"DELETE", "/v1/addons/{a}/versions/{v}", "deleteAddonVersion", admin},
	{"GET", "/v1/addons/{a}/overlays", "listOverlays", read},
	{"POST", "/v1/addons/{a}/overlays", "createOverlay", admin},
	{"GET", "/v1/addons/{a}/overlays/{o}", "getOverlay", read},
	{"PATCH", "/v1/addons/{a}/overlays/{o}", "updateOverlay", admin},
	{"DELETE", "/v1/addons/{a}/overlays/{o}", "deleteOverlay", admin},
	{"GET", "/v1/clusters", "listClusters", read},
	{"POST", "/v1/clusters", "onboardCluster", admin},
	{"GET", "/v1/clusters/{c}", "getCluster", read},
	{"DELETE", "/v1/clusters/{c}", "offboardCluster", admin},
	{"PUT", "/v1/clusters/{c}/argocd-auth", "putArgoCDAuth", admin},
	{"PATCH", "/v1/clusters/{c}/argocd-endpoint", "patchArgoCDEndpoint", admin},
	{"POST", "/v1/clusters/{c}:rotate-token", "rotateClusterToken", admin},
	{"POST", "/v1/clusters/{c}:adopt", "adoptCluster", admin},
	{"GET", "/v1/clusters/{c}/capabilities", "getCapabilities", read},
	{"GET", "/v1/clusters/{c}/instances", "listInstances", read},
	{"GET", "/v1/clusters/{c}/instances/{n}", "getInstance", read},
	{"PUT", "/v1/clusters/{c}/instances/{n}", "putInstance", write},
	{"DELETE", "/v1/clusters/{c}/instances/{n}", "deleteInstance", write},
	{"POST", "/v1/clusters/{c}/instances/{n}:preview", "previewInstance", write},
	{"POST", "/v1/clusters/{c}/instances/{n}:import", "importInstance", admin},
	{"POST", "/v1/clusters/{c}/instances/{n}:adopt", "adoptInstance", write},
	{"GET", "/v1/clusters/{c}/namespaces", "listNamespaces", read},
	{"GET", "/v1/clusters/{c}/namespaces/{ns}", "getNamespace", read},
	{"PUT", "/v1/clusters/{c}/namespaces/{ns}", "putNamespace", write},
	{"DELETE", "/v1/clusters/{c}/namespaces/{ns}", "deleteNamespace", write},
	{"GET", "/v1/operations", "listOperations", read},
	{"GET", "/v1/operations/{id}", "getOperation", read},
	// Cancel needs read here; the approval service checks the role of the
	// original write (D6).
	{"POST", "/v1/operations/{id}:cancel", "cancelOperation", read},
	{"POST", "/v1/operations/{id}:approval-callback", "approvalCallback", ActionAnonymous},
	{"GET", "/v1/audit", "listAudit", read},
	{"GET", "/v1/orphans", "listOrphans", read},
	{"GET", "/v1/inventories", "listInventories", read},
	{"POST", "/v1/inventories", "createInventory", admin},
	{"POST", "/v1/inventories:test", "testInventory", admin},
	{"GET", "/v1/inventories/{i}", "getInventory", admin},
	{"PATCH", "/v1/inventories/{i}", "updateInventory", admin},
	{"DELETE", "/v1/inventories/{i}", "deleteInventory", admin},
	// It calls the service, and its answer shows clusters that are not here.
	{"GET", "/v1/inventories/{i}/clusters", "listInventoryClusters", admin},
	{"GET", "/v1/catalog-sources", "listCatalogSources", read},
	{"POST", "/v1/catalog-sources", "createCatalogSource", admin},
	{"POST", "/v1/catalog-sources:test", "testCatalogSource", admin},
	{"GET", "/v1/catalog-sources/{s}", "getCatalogSource", read},
	{"PATCH", "/v1/catalog-sources/{s}", "updateCatalogSource", admin},
	{"DELETE", "/v1/catalog-sources/{s}", "deleteCatalogSource", admin},
	// A git webhook or a catalog service calls it with no token. The handler
	// only looks the source up and sends one NOTIFY, and reads no body.
	{"POST", "/v1/catalog-sources/{s}:sync", "syncCatalogSource", ActionAnonymous},
	{"GET", "/v1/summary", "getSummary", read},
	{"GET", "/v1/me", "getMe", ActionSelf},
	// The browser login. Login and callback come before any login; the
	// callback checks the state cookie itself. Logout is self, so a cookie
	// caller needs the CSRF header.
	{"GET", "/auth/login", "authLogin", ActionAnonymous},
	{"GET", "/auth/callback", "authCallback", ActionAnonymous},
	// The token login checks the Origin and the token itself.
	{"POST", "/auth/token-login", "authTokenLogin", ActionAnonymous},
	{"POST", "/auth/logout", "authLogout", ActionSelf},
}

// Actions maps every operationId to the action it needs.
func Actions() map[string]adapter.Action {
	out := make(map[string]adapter.Action, len(routes))
	for _, rt := range routes {
		out[rt.opID] = rt.action
	}
	return out
}

// routeActions is Actions(), read once.
var routeActions = Actions()

// isAnonymous reports whether r goes to a route that needs no login. It runs
// a copy of r through a mux built from the same routes as the real one, so
// both pick the same route. A request the mux would redirect or not match is
// not anonymous.
func isAnonymous(r *http.Request) bool {
	rec := &headerRecorder{h: http.Header{}}
	matchMux.ServeHTTP(rec, r.Clone(r.Context()))
	op := rec.h.Get("X-Op")
	return op != "" && routeActions[op] == ActionAnonymous
}

// splitAction splits ".../{n}:preview" into ".../{n}", "n", "preview".
func splitAction(template string) (base, param, action string) {
	i := strings.LastIndex(template, "/")
	last := template[i+1:]
	if !strings.HasPrefix(last, "{") {
		return template, "", ""
	}
	end := strings.Index(last, "}")
	if end == len(last)-1 || last[end+1] != ':' {
		return template, "", ""
	}
	return template[:i+1] + last[:end+1], last[1:end], last[end+2:]
}

// dispatcher serves one ServeMux pattern: the plain route and its ":action" routes.
type dispatcher struct {
	param   string
	plain   http.Handler
	actions map[string]http.Handler
}

func (d *dispatcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if d.param != "" {
		v := r.PathValue(d.param)
		if i := strings.LastIndex(v, ":"); i >= 0 {
			h, ok := d.actions[v[i+1:]]
			if !ok {
				WriteProblem(w, http.StatusNotFound, "", "unknown action "+v[i:])
				return
			}
			r.SetPathValue(d.param, v[:i])
			// The span name and http.route show the action too. The
			// action is a key of the route table, never request text.
			r.Pattern += ":" + v[i+1:]
			h.ServeHTTP(w, r)
			return
		}
	}
	if d.plain == nil {
		WriteProblem(w, http.StatusNotFound, "", "")
		return
	}
	d.plain.ServeHTTP(w, r)
}

// buildMux registers every route; h gives the handler of an operationId.
func buildMux(h func(route) http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	ds := map[string]*dispatcher{}
	var order []string
	for _, rt := range routes {
		base, param, action := splitAction(rt.template)
		key := rt.method + " " + base
		d, ok := ds[key]
		if !ok {
			d = &dispatcher{actions: map[string]http.Handler{}}
			ds[key] = d
			order = append(order, key)
		}
		if action != "" {
			d.param = param
			d.actions[action] = h(rt)
		} else {
			d.plain = h(rt)
		}
	}
	for _, key := range order {
		d := ds[key]
		if len(d.actions) > 0 && d.param == "" {
			panic("route " + key + " has actions but no param")
		}
		mux.Handle(key, d)
	}
	return mux
}

var matchMux = func() *http.ServeMux {
	return buildMux(func(rt route) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Op", rt.opID)
			for _, p := range []string{"i", "a", "v", "o", "c", "n", "ns", "id", "s"} {
				if v := r.PathValue(p); v != "" {
					w.Header().Set("X-Param-"+p, v)
				}
			}
		})
	})
}()

// Match resolves a method and path to its operationId and path params.
func Match(method, path string) (opID string, params map[string]string, ok bool) {
	rec := &headerRecorder{h: http.Header{}}
	r, err := http.NewRequest(method, path, nil)
	if err != nil {
		return "", nil, false
	}
	matchMux.ServeHTTP(rec, r)
	opID = rec.h.Get("X-Op")
	if opID == "" {
		return "", nil, false
	}
	params = map[string]string{}
	for k, v := range rec.h {
		if p, found := strings.CutPrefix(k, "X-Param-"); found {
			params[strings.ToLower(p)] = v[0]
		}
	}
	return opID, params, true
}

type headerRecorder struct{ h http.Header }

func (h *headerRecorder) Header() http.Header         { return h.h }
func (h *headerRecorder) Write(b []byte) (int, error) { return len(b), nil }
func (h *headerRecorder) WriteHeader(int)             {}
