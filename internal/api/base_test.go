package api_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/prometheus/client_golang/prometheus"

	apispec "github.com/zufardhiyaulhaq/runtime-manager/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/statictoken"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authz/roles"
)

func TestOpenAPIValid(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(apispec.OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEveryOperationHasAction(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(apispec.OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	actions := api.Actions()
	seen := map[string]bool{}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			seen[op.OperationID] = true
			if _, ok := actions[op.OperationID]; !ok {
				t.Errorf("%s %s (%s) has no route/action", method, path, op.OperationID)
			}
		}
	}
	for id := range actions {
		if !seen[id] {
			t.Errorf("route %s is not in openapi.yaml", id)
		}
	}
	// Every action is a known one, and only the routes that say so need no
	// login. In openapi.yaml such a route has "security: []".
	known := map[adapter.Action]bool{adapter.ActionRead: true, adapter.ActionWriteInstance: true, adapter.ActionAdmin: true, api.ActionAnonymous: true, api.ActionSelf: true}
	var anon []string
	for id, a := range actions {
		if !known[a] {
			t.Errorf("route %s has unknown action %q", id, a)
		}
		if a == api.ActionAnonymous {
			anon = append(anon, id)
		}
	}
	sort.Strings(anon)
	if want := []string{"approvalCallback", "authCallback", "authLogin", "authTokenLogin", "syncCatalogSource"}; !slices.Equal(anon, want) {
		t.Errorf("anonymous routes = %v, want %v", anon, want)
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			noLogin := op.Security != nil && len(*op.Security) == 0
			if noLogin != (actions[op.OperationID] == api.ActionAnonymous) {
				t.Errorf("%s %s (%s): security: [] is %v, but the route action is %q", method, path, op.OperationID, noLogin, actions[op.OperationID])
			}
		}
	}
}

// TestAnonymousOnlyOnDeclaredRoutes checks that only the callback and the
// catalog sync routes skip the login, whatever the path or method looks like.
func TestAnonymousOnlyOnDeclaredRoutes(t *testing.T) {
	h := baseHandler(t, nil)
	for _, req := range []string{
		"POST /v1/operations/" + "00000000-0000-4000-8000-000000000000" + ":cancel",
		"GET /v1/operations/x:approval-callback",
		"PUT /v1/operations/x:approval-callback",
		"POST /v1/operations/x:approval-callbacks",
		"POST /v1/operations/x:approval-callback:cancel",
		"POST /v1/clusters/c1:approval-callback",
		"POST /v1/clusters/c1/instances/x:approval-callback",
		"POST /v1/operations/x:approval-callback/",
		"POST /v1/operations//x:approval-callback",
		"POST /v1/operations/../clusters/c1:approval-callback",
		"GET /v1/operations",
		"GET /v1/catalog-sources",
		"POST /v1/catalog-sources",
		"GET /v1/catalog-sources/git1:sync",
		"PUT /v1/catalog-sources/git1:sync",
		"POST /v1/catalog-sources/git1:syncs",
		"POST /v1/catalog-sources/git1:sync:x",
		"POST /v1/catalog-sources/x/git1:sync",
		"POST /v1/clusters/c1:sync",
		"POST /v1/addons/a1:sync",
	} {
		method, path, _ := strings.Cut(req, " ")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("{}")))
		if rec.Code != 401 {
			t.Errorf("%s with no login = %d, want 401", req, rec.Code)
		}
	}
	// The callback route itself gets past the login. This handler has no
	// approval service, so it cannot take the callback.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/operations/x:approval-callback", strings.NewReader("{}")))
	if rec.Code == 401 {
		t.Errorf("callback with no login = 401, want it past the login")
	}
	// So does the catalog sync route; this handler has no sources, so 404.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/catalog-sources/git1:sync", strings.NewReader("{}")))
	if rec.Code != 404 {
		t.Errorf("catalog sync with no login = %d, want 404 past the login", rec.Code)
	}
}

func baseHandler(t *testing.T, logs *bytes.Buffer) http.Handler {
	t.Helper()
	if logs == nil {
		logs = &bytes.Buffer{}
	}
	return api.NewHandler(api.Deps{
		Logger: slog.New(slog.NewTextHandler(logs, nil)),
		Authenticators: []adapter.Authenticator{statictoken.New([]statictoken.Token{
			{Name: "viewer", Token: "viewer-token", Groups: []string{"view"}},
			{Name: "admin", Token: "admin-token", Groups: []string{"admins"}},
		})},
		Authorizer: roles.New([]string{"admins"}, []string{"ops"}, []string{"view"}),
	})
}

func TestNoLogin401Problem(t *testing.T) {
	rec := httptest.NewRecorder()
	baseHandler(t, nil).ServeHTTP(rec, httptest.NewRequest("GET", "/v1/addons", nil))
	if rec.Code != 401 || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("code %d type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), `"status":401`) {
		t.Errorf("body = %s", rec.Body)
	}
}

func TestViewerCannotWrite403(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("PUT", "/v1/clusters/c1/instances/x", strings.NewReader(`{"addon":"x"}`))
	r.Header.Set("Authorization", "Bearer viewer-token")
	baseHandler(t, nil).ServeHTTP(rec, r)
	if rec.Code != 403 {
		t.Fatalf("code = %d", rec.Code)
	}
}

func TestUnknownRoute404Problem(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/v1/nope", nil)
	r.Header.Set("Authorization", "Bearer admin-token")
	baseHandler(t, nil).ServeHTTP(rec, r)
	if rec.Code != 404 || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("code %d type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestActionSuffixRouting(t *testing.T) {
	cases := map[string]string{
		"GET /v1/clusters/c1/instances/x":          "getInstance",
		"PUT /v1/clusters/c1/instances/x":          "putInstance",
		"POST /v1/clusters/c1/instances/x:preview": "previewInstance",
		"GET /v1/addons/a/versions/1.0.0":          "getAddonVersion",
	}
	for req, want := range cases {
		method, path, _ := strings.Cut(req, " ")
		id, params, ok := api.Match(method, path)
		if !ok || id != want {
			t.Errorf("%s → %q %v, want %s", req, id, ok, want)
		}
		if want == "previewInstance" && params["n"] != "x" {
			t.Errorf("preview param n = %q, want x", params["n"])
		}
	}
	if _, _, ok := api.Match("POST", "/v1/clusters/c1/instances/x:nope"); ok {
		t.Error("unknown action matched")
	}
}

func TestReadyzFailsWithoutMigrations(t *testing.T) {
	empty := storetest.Open(t)
	rec := httptest.NewRecorder()
	api.NewOpsHandler(empty, prometheus.NewRegistry()).ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
	if rec.Code != 503 {
		t.Errorf("empty schema readyz = %d, want 503", rec.Code)
	}
	ready := storetest.New(t)
	for _, p := range []string{"/readyz", "/healthz", "/metrics"} {
		rec = httptest.NewRecorder()
		api.NewOpsHandler(ready, prometheus.NewRegistry()).ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != 200 {
			t.Errorf("%s = %d, want 200", p, rec.Code)
		}
	}
}

func TestLogMasksBearer(t *testing.T) {
	var logs bytes.Buffer
	h := baseHandler(t, &logs)
	r := httptest.NewRequest("GET", "/v1/addons?token=admin-token", nil)
	r.Header.Set("Authorization", "Bearer admin-token")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if logs.Len() == 0 {
		t.Fatal("no request log line")
	}
	if strings.Contains(logs.String(), "admin-token") {
		t.Errorf("log holds the token: %s", logs.String())
	}
}
