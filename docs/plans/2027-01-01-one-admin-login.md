# One admin login Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One admin token is the only login. Roles, groups, SSO and the 2 login adapters are gone.

**Architecture:** `internal/login.Login` holds the token and does both checks: the bearer header and the session cookie. The API middleware asks it once per request, and a route is open or not. Services get the actor as a string in place of a `Principal`.

**Tech Stack:** Go 1.26, PostgreSQL 17 (pgx), React 19, TanStack Query, openapi-fetch, vitest with msw, kind for the end-to-end tests.

**Spec:** `docs/design/2027-01-01-one-admin-login.md`

## Global Constraints

- No compatibility code for `auth`, roles, groups or `allow_freeform_values`.
- No migration. Nothing in the code reads or writes `login_states`, `sessions.groups` or `addons.allow_freeform_values`.
- The token has at least 32 characters. It is never in a log, an error, an answer, an event or the database. It is compared in constant time.
- A session lives 12 hours, and 2 hours with no request. Both are constants.
- The actor of a person or a script is `admin`. `system:refresh`, `system:auto-install` and `gate:<name>` stay.
- Open routes: `authTokenLogin`, `approvalCallback`, `syncCatalogSource`. Every other route answers `401` with no login.
- Prose in docs: easy English, no em dashes. The prose check has 0 fail.

## Review Focus

- The env var has a line break at the end, as `echo token | base64` makes it: the token works without it.
- A wrong bearer token with a good cookie: `401`. One request has one login.
- A Basic header from a proxy in front, with a good cookie: logged in, and the CSRF check still runs.
- An Operation that 0.7.0 stored with `freeform_role: false` and that waits for approval: 0.8.0 can read and apply it.
- The database is down while a browser has a cookie: `401` with a fixed text and a warning in the log, as today. A bearer token still passes the login.

---

### Task 1: Config

**Files:** `internal/config/config.go`, `internal/config/config_test.go`

**Produces:** `Config.AdminToken string`; key `admin_token_env`.

- [ ] **Step 1:** `TestAdminToken`: `RM_ADMIN_TOKEN` by default; another name with `admin_token_env`; an empty one and one with 31 characters fail, and the error has the env name and `32`, and not the token; 32 characters pass; a line break at the end is removed. `TestConfigRemovedSettings` gets `auth`: the error has `auth` and `RM_ADMIN_TOKEN`. Run: FAIL.
- [ ] **Step 2:** Remove `Auth`, `OIDC`, `StaticToken`, `Roles`, `resolveOIDC` and their tests. Run `go test ./internal/config`: PASS. Commit.

### Task 2: Login and API

**Files:** `internal/login/{login,session}.go` (rewritten), `internal/store/login.go`, `internal/api/{auth,me,routes,server,handlers}.go`, `pkg/server/{server,options}.go`, `internal/ui/handler.go`, `internal/metrics/metrics.go`, `internal/reconcile/manager.go`. Delete `pkg/adapter/authn`, `pkg/adapter/authz`, `internal/fakeidp`, `pkg/server/login.go`, `pkg/adapter/conformance/authn*.go`.

**Produces:**
- `login.Actor = "admin"`, `login.MaxAge`, `login.Idle`
- `login.Login{Store, Token, Key, ExternalURL, Metrics, Logger}` with `Check(r) (csrf string, ok bool, err error)`, `TokenLogin`, `Logout`
- `store.CreateSession(ctx, idHash, subject, maxAge)`, `store.LookupSession(ctx, idHash, idle) (bool, error)`, `store.PurgeSessions(ctx, idle) (int64, error)`
- `api.Deps.Login *login.Login`; `api.OpenRoutes() map[string]bool` (operationId to open)
- `ui.Config{Version}`

- [ ] **Step 1:** Tests in `internal/login`: a good and a wrong bearer token; the cookie of a token login; a changed token ends the session; a session id with no MAC (as SSO made it) is refused; the Review Focus lines for the headers and the database. In `internal/api`: `TestEveryRouteNeedsLogin` walks the routes with no login and with a wrong token. `GET /v1/me` has only `csrf_token`. Run: FAIL.
- [ ] **Step 2:** Write the code. Every test that logs in as another role uses the admin token, and the tests of roles go. Run `go test ./internal/login ./internal/api ./pkg/server ./internal/store`: PASS. Commit.

### Task 3: Actor in the services, and free-form values

**Files:** `internal/{instances,approval,clusterops,namespaces,onboard,adopt,reconcile,catalog}`, `internal/store/catalog.go`, `pkg/adapter/adapter.go`, `pkg/adapter/catalog/http/body.go`, `api/openapi.yaml`, `api/adapters/catalog.yaml`

**Produces:** service methods take `actor string` where they took `p adapter.Principal`. `approval.ErrForbidden`, `Service.Authz` and `instances.Service.Authorizer` are gone.

- [ ] **Step 1:** Tests: the audit row, the Operation and the event of a change have the actor `admin`; values outside the schema install on an addon whose column is `false`, gated and not gated; a waiting Operation with `freeform_role: false` in its params is applied; a catalog file with `allow_freeform_values` is an error of that addon. Run: FAIL.
- [ ] **Step 2:** Write the code. Run `go vet ./...` and all Go tests: PASS. `go mod tidy` removes `go-oidc` and `go-jose`. Commit.

### Task 4: UI

**Files:** `web/src/**`; delete `lib/roles.ts`, `pages/forbidden.tsx`, `pages/login-off.tsx`.

- [ ] **Step 1:** Tests: the login page has the token form only; the sidebar has **Log out** and no name; a 401 goes to the login page; each page shows its buttons; the install page always has the free-form box; the addon dialog has no free-form switch. Run: FAIL.
- [ ] **Step 2:** Write the code. `npm run lint`, `npm run test`, `npm run build`: PASS. Commit.

### Task 5: Chart, docs and end-to-end tests

**Files:** `charts/runtime-manager/**`, `docs/**`, `README.md`, `test/e2e/**`

- [ ] **Step 1:** Chart: no `auth` in the values, no check for it in `_helpers.tpl`; the chart tests follow. `make readme chart-test`: PASS.
- [ ] **Step 2:** End to end: remove Dex. The login test uses `POST /auth/token-login` and the UI page. The e2e package compiles with its build tag.
- [ ] **Step 3:** Docs, and `## Unreleased` in `docs/upgrading.md` with the steps of section 5 of the spec. Commit.

### Task 6: Whole branch

- [ ] **Step 1:** All Go tests with the race detector, all web tests, chart tests, a server of 0.7.0 on a database that this branch used, and the real server in a browser.
- [ ] **Step 2:** An independent review, one pass of fixes with a test for each, the name scans, then the PR.
