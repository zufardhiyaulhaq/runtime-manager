package api

import (
	"net/http"
	"strings"
)

// route is one operation of api/openapi.yaml. Every route needs the login,
// except an open one: its handler checks the request itself, or does nothing
// that a stranger may not do.
type route struct {
	method, template, opID string
	open                   bool
}

// open marks the routes that need no login.
const open = true

var routes = []route{
	{"GET", "/v1/argocd-instances", "listArgoCDInstances", false},
	{"POST", "/v1/argocd-instances", "createArgoCDInstance", false},
	{"GET", "/v1/argocd-instances/{i}", "getArgoCDInstance", false},
	{"PATCH", "/v1/argocd-instances/{i}", "updateArgoCDInstance", false},
	{"DELETE", "/v1/argocd-instances/{i}", "deleteArgoCDInstance", false},
	{"PUT", "/v1/argocd-instances/{i}/credentials", "putArgoCDCredentials", false},
	{"POST", "/v1/argocd-instances/{i}:reset-delete-breaker", "resetDeleteBreaker", false},
	{"GET", "/v1/argocd-instances/{i}/unmanaged-clusters", "listUnmanagedClusters", false},
	{"GET", "/v1/addons", "listAddons", false},
	{"POST", "/v1/addons", "createAddon", false},
	{"GET", "/v1/addons/{a}", "getAddon", false},
	{"PATCH", "/v1/addons/{a}", "updateAddon", false},
	{"DELETE", "/v1/addons/{a}", "deleteAddon", false},
	{"GET", "/v1/addons/{a}/versions", "listAddonVersions", false},
	{"POST", "/v1/addons/{a}/versions", "createAddonVersion", false},
	{"GET", "/v1/addons/{a}/versions/{v}", "getAddonVersion", false},
	{"PATCH", "/v1/addons/{a}/versions/{v}", "updateAddonVersion", false},
	{"DELETE", "/v1/addons/{a}/versions/{v}", "deleteAddonVersion", false},
	{"GET", "/v1/addons/{a}/overlays", "listOverlays", false},
	{"POST", "/v1/addons/{a}/overlays", "createOverlay", false},
	{"GET", "/v1/addons/{a}/overlays/{o}", "getOverlay", false},
	{"PATCH", "/v1/addons/{a}/overlays/{o}", "updateOverlay", false},
	{"DELETE", "/v1/addons/{a}/overlays/{o}", "deleteOverlay", false},
	{"GET", "/v1/clusters", "listClusters", false},
	{"POST", "/v1/clusters", "onboardCluster", false},
	{"GET", "/v1/clusters/{c}", "getCluster", false},
	{"DELETE", "/v1/clusters/{c}", "offboardCluster", false},
	{"PUT", "/v1/clusters/{c}/argocd-auth", "putArgoCDAuth", false},
	{"PATCH", "/v1/clusters/{c}/argocd-endpoint", "patchArgoCDEndpoint", false},
	{"POST", "/v1/clusters/{c}:rotate-token", "rotateClusterToken", false},
	{"POST", "/v1/clusters/{c}:adopt", "adoptCluster", false},
	{"GET", "/v1/clusters/{c}/capabilities", "getCapabilities", false},
	{"GET", "/v1/clusters/{c}/instances", "listInstances", false},
	{"GET", "/v1/clusters/{c}/instances/{n}", "getInstance", false},
	{"PUT", "/v1/clusters/{c}/instances/{n}", "putInstance", false},
	{"DELETE", "/v1/clusters/{c}/instances/{n}", "deleteInstance", false},
	{"POST", "/v1/clusters/{c}/instances/{n}:preview", "previewInstance", false},
	{"POST", "/v1/clusters/{c}/instances/{n}:import", "importInstance", false},
	{"POST", "/v1/clusters/{c}/instances/{n}:adopt", "adoptInstance", false},
	{"GET", "/v1/clusters/{c}/namespaces", "listNamespaces", false},
	{"GET", "/v1/clusters/{c}/namespaces/{ns}", "getNamespace", false},
	{"PUT", "/v1/clusters/{c}/namespaces/{ns}", "putNamespace", false},
	{"DELETE", "/v1/clusters/{c}/namespaces/{ns}", "deleteNamespace", false},
	{"GET", "/v1/operations", "listOperations", false},
	{"GET", "/v1/operations/{id}", "getOperation", false},
	{"GET", "/v1/audit", "listAudit", false},
	{"GET", "/v1/orphans", "listOrphans", false},
	{"GET", "/v1/event-sinks", "listEventSinks", false},
	{"POST", "/v1/event-sinks", "createEventSink", false},
	{"POST", "/v1/event-sinks:test", "testEventSink", false},
	{"GET", "/v1/event-sinks/{s}", "getEventSink", false},
	{"PATCH", "/v1/event-sinks/{s}", "updateEventSink", false},
	{"DELETE", "/v1/event-sinks/{s}", "deleteEventSink", false},
	{"GET", "/v1/inventories", "listInventories", false},
	{"POST", "/v1/inventories", "createInventory", false},
	{"POST", "/v1/inventories:test", "testInventory", false},
	{"GET", "/v1/inventories/{i}", "getInventory", false},
	{"PATCH", "/v1/inventories/{i}", "updateInventory", false},
	{"DELETE", "/v1/inventories/{i}", "deleteInventory", false},
	// It calls the service, and its answer shows clusters that are not here.
	{"GET", "/v1/inventories/{i}/clusters", "listInventoryClusters", false},
	{"GET", "/v1/catalog-sources", "listCatalogSources", false},
	{"POST", "/v1/catalog-sources", "createCatalogSource", false},
	{"POST", "/v1/catalog-sources:test", "testCatalogSource", false},
	{"GET", "/v1/catalog-sources/{s}", "getCatalogSource", false},
	{"PATCH", "/v1/catalog-sources/{s}", "updateCatalogSource", false},
	{"DELETE", "/v1/catalog-sources/{s}", "deleteCatalogSource", false},
	// A git webhook or a catalog service calls it with no token. The handler
	// only looks the source up and sends one NOTIFY, and reads no body.
	{"POST", "/v1/catalog-sources/{s}:sync", "syncCatalogSource", open},
	{"GET", "/v1/summary", "getSummary", false},
	{"GET", "/v1/me", "getMe", false},
	// The token login checks the Origin and the token itself.
	{"POST", "/auth/token-login", "authTokenLogin", open},
	{"POST", "/auth/logout", "authLogout", false},
}

// Open tells for every operationId whether it needs no login.
func Open() map[string]bool {
	out := make(map[string]bool, len(routes))
	for _, rt := range routes {
		out[rt.opID] = rt.open
	}
	return out
}

// openRoutes is Open(), read once.
var openRoutes = Open()

// isOpen reports whether r goes to a route that needs no login. It runs
// a copy of r through a mux built from the same routes as the real one, so
// both pick the same route. A request the mux would redirect or not match is
// not open.
func isOpen(r *http.Request) bool {
	rec := &headerRecorder{h: http.Header{}}
	matchMux.ServeHTTP(rec, r.Clone(r.Context()))
	op := rec.h.Get("X-Op")
	return openRoutes[op]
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
