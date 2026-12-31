# Catalog source in the UI: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An admin adds, tests, edits and deletes a git or HTTP catalog source in the UI, with no restart.

**Architecture:** UI sources live in a new table `catalog_sources`. `catalog.Syncer` looks a source up in the config first, then in the table. The leader compares its sync loops with that list on a notification and once a minute.

**Tech Stack:** Go 1.26, PostgreSQL 17 (pgx), React 19, TanStack Query, openapi-fetch, vitest + msw.

**Spec:** [docs/design/2026-12-31-catalog-source-ui.md](../design/2026-12-31-catalog-source-ui.md)

## Global Constraints

- `interval_seconds` is 60 to 86400, default 300.
- `file://` is refused by the API with `422`. The config still takes it.
- `builtin`, `inline`, `api` and every name in the config are refused for a UI source.
- A write to a config source is `409`: `source <s> is set in the server config; change it there`.
- The token is never in an answer, a log, an audit row, an event or an error.
- A failed lookup of the sources is an error, never "no such source".
- One `:test` call at a time in each replica; a second one is `429`.
- No em dashes in prose, and easy English in all texts. Commits are signed off (`-s`).
- Test first: each test must fail for the right reason before the code is written.

## Decisions this plan adds

- **Identity of a row** is `rv` and `created_at` together. A source that is deleted and made again has `rv` 1 again, so `rv` alone is not enough.
- **`GET /v1/catalog-sources/{s}`** answers with the UI source when there is one, also a hidden one, so its `ETag` can be read for the delete. Otherwise it answers with the config source, without an `ETag`.
- **`hidden: true`** in the list marks a UI source whose name is in the config too. `PATCH` on it is `409`, `DELETE` works and keeps the `sync_status` row, because the config source uses it.
- **Token ref:** `db://catalog-source/<name>/token/<random>`, a new one for each save.
- **Control characters** in the token or the path are `422`. PostgreSQL refuses a NUL, and a pasted newline would break the login.

## Review Focus

1. A token pasted with a newline at its end: the UI trims it, and the API refuses control characters with a clear message (Tasks 5, 6).
2. A source that is deleted and made again with the same name while a sync of the old one runs: the old sync writes nothing (Task 3).
3. The database fails during an API write to an addon of a UI source: the call fails, and the addon keeps its owner (Task 3).
4. An edit of the folder only: the stored token stays, and the next sync reads in full (Tasks 4, 5).
5. A `:test` whose caller goes away: the read stops, and the next test is not refused (Task 5).

---

### Task 1: Build a source from a spec

**Files:** Create `internal/catalog/source.go`, `internal/catalog/source_test.go`. Modify `pkg/server/catalogs.go`, `pkg/adapter/catalog/git/git_test.go`.

**Interfaces, produces:**
```go
type Spec struct{ Name, Type, URL, Branch, Path, Token string }
func Build(s Spec) (adapter.CatalogSource, error)      // git and http; used for the config
func (s *Spec) Check() error                           // the rules for a UI source; fills Branch, cleans Path and URL
```

- [ ] Write `TestSpecCheck`: refuses type `x`, `file:///srv`, `ssh://`, a user in the URL, a query, branch or path with `http`, `..` in the path, `\x00` in the path, `"t\n"` as token. It accepts git `https://` and http `http://`. After it, a git `Branch` is `main` and `Path` `/catalog/` is `catalog`. No error holds the URL or the token, and none says `token_env`.
- [ ] Run `go test ./internal/catalog -run TestSpecCheck`. Expected: does not compile.
- [ ] Implement both. `Build` holds the 2 cases of `buildCatalogSources`, which then calls it.
- [ ] Write `TestRedirectDropsTheToken` in the git tests: TLS server A answers `/info/refs` with a redirect to TLS server B on another port. `Fetch` with a token fails or works, and B never sees an `Authorization` header. A must see one, so the test proves something.
- [ ] Run `go test ./internal/catalog ./pkg/adapter/catalog/... ./pkg/server`. Expected: PASS. Commit.

### Task 2: The table and its store

**Files:** Create `internal/store/migrations/0012_catalog_sources.sql`, `internal/store/catalog_sources.go`, `internal/store/catalog_sources_test.go`. Modify `internal/store/sync_status.go`.

**Interfaces, produces:**
```go
type CatalogSource struct { Name, Type, URL, Branch, Path string; IntervalSeconds int; TokenRef string /* json:"-" */; RV int64 /* json:"-" */; CreatedAt, UpdatedAt time.Time }
func (s *Store) GetCatalogSource(ctx, name string) (CatalogSource, error)
func (s *Store) ListCatalogSources(ctx) ([]CatalogSource, error)
func (t *Tx) CatalogSourceNames() ([]string, error)
func (t *Tx) CreateCatalogSource(c CatalogSource) (CatalogSource, error)
func (t *Tx) UpdateCatalogSource(c CatalogSource, ifMatch int64) (CatalogSource, error)
func (t *Tx) DeleteCatalogSource(name string, ifMatch int64) error
func (t *Tx) DeleteSyncStatus(kind, name string) error
func (t *Tx) PutSyncStatus(st SyncStatus) error           // the Store one calls it
func (t *Tx) HoldCatalogSource(c CatalogSource) error      // FOR SHARE; ErrConflict when rv or created_at differ or the row is gone
func (s *Store) AddonOwners(ctx) (map[string]string, error) // addon name to source
```

The migration is the table of the spec, and a trigger `catalog_sources_notify` that sends the payload `catalog-sources` on `runtime_manager`. It does not use `notify_change()`, which would wake every ArgoCD worker.

- [ ] Write tests: create, read, list by name; a second create of a name is `ErrConflict` or the error that other creates give; update and delete with a wrong `rv`; `HoldCatalogSource` on a changed, a deleted, and a deleted and remade row; the notification payload.
- [ ] Run `go test ./internal/store -run CatalogSource`. Expected: does not compile. Implement. Run again. Expected: PASS. Commit.

### Task 3: The syncer looks sources up

**Files:** Modify `internal/catalog/sync.go`, `internal/catalog/apply.go`, `internal/api/catalog.go`, `internal/api/catalog_sources.go`, `pkg/server/server.go`. Test in `internal/catalog/sync_test.go`, `internal/api/catalog_owner_test.go`.

**Interfaces, produces:**
```go
type Info struct{ URL, Branch, Path string; Interval time.Duration; HasToken bool }
type Syncer struct { /* + */ Infos map[string]Info; Creds adapter.CredentialStore; Log *slog.Logger }
func (s *Syncer) Has(ctx, name string) (bool, error)
func (s *Syncer) InConfig(name string) bool
func (s *Syncer) Known(tx *store.Tx) (func(string) bool, error)   // config and table names, for the owner checks
type Status struct { /* + */ ManagedIn, URL, Branch, Path string; IntervalSeconds int; HasToken, Hidden bool }
func Apply(ctx, st, source, parsed, rev, configured, guard func(*store.Tx) error) (Result, error)
```

`guard` runs first in each addon transaction of `Apply`, and in the transaction of `finish`. For a UI source it is `HoldCatalogSource`; for a config source it is nil. The lock order is the source row, then the addon row. When the guard fails, `Sync` returns nil and writes no status.

- [ ] Write tests: a UI source syncs; the config wins over a UI source of the same name; `Statuses` lists both, one hidden; a delete, an edit, and a delete with a remake during `Fetch` each write no addon and no status; a closed pool makes `Sync` fail with no takeover; an addon of a UI source is `409` in the API; an addon write fails with `500` when the names cannot be read.
- [ ] Run `go test ./internal/catalog ./internal/api -run 'Source|Owner|Sync'`. Expected: FAIL. Implement. Run again. Expected: PASS.
- [ ] At server start, log a warning for each UI source that the config hides. Commit.

### Task 4: The leader follows the table

**Files:** Create `internal/reconcile/catalog.go` (move `syncCatalog` there). Modify `internal/reconcile/manager.go`, `internal/reconcile/catalog_test.go`, `pkg/server/server.go`.

**Interfaces, produces:**
```go
type CatalogLoop struct{ Every time.Duration; Key string }
type CatalogSyncer interface {
	Sync(ctx context.Context, name string, full bool) error
	Loops(ctx context.Context) (map[string]CatalogLoop, error)
}
```
`CatalogIntervals` goes away. `Deps.CatalogListEvery` is new (0 means 1 minute). `Key` is `config` or `<rv>/<created_at>`. The payload `catalog-sources` goes to the list only, not to the ArgoCD workers.

Rules: a new name starts a loop, whose first sync is full. A new `Key` or `Every` cancels the loop and starts a new one, which waits until the old one ended. A name that is gone cancels its loop. When `Loops` fails, no loop stops, and it tries again after 5 seconds.

- [ ] Write tests with a fake `Loops`: add, change, remove, a lost notification (the minute tick finds it), an error stops nothing, two loops of one name never sync at the same time. Keep `TestSyncCoalesces` and `TestFirstSyncOfTermIsFull`.
- [ ] Run `go test -race ./internal/reconcile -run 'Catalog|Sync'`. Expected: FAIL. Implement. Run again. Expected: PASS. Commit.

### Task 5: The API

**Files:** Modify `internal/api/catalog_sources.go`, `routes.go`, `handlers.go`, `api/openapi.yaml`. Create `internal/catalog/test_source.go`, `internal/api/catalog_sources_write_test.go`.

**Interfaces, produces:** the calls of section 5 of the spec, and
```go
var ErrTestBusy = errors.New("another test runs now; try again when it is done")
type TestResult struct { Revision string; Addons []TestAddon; Gone []string }
type TestAddon struct { Name string; Versions, Overlays int; Error string }
func (s *Syncer) Test(ctx, spec Spec) (TestResult, error)
```
operationIds: `createCatalogSource`, `getCatalogSource`, `updateCatalogSource`, `deleteCatalogSource`, `testCatalogSource`. All but the read are for `admin`.

`PATCH` takes `url`, `branch`, `path`, `interval_seconds` and `token`; `name` and `type` cannot change. The order for a token is: store it under a new ref, write the row, delete the old ref. When the row write fails, the new ref is deleted.

- [ ] Write tests: each call as viewer, operator and admin; `If-Match` missing (`428`) and old (`412`); every rule of the Global Constraints; a new URL drops the token, a new folder keeps it, `""` removes it, a new URL with a token keeps the new one; the old credential row is gone after each; delete keeps the addon and removes the token and the status; a hidden source; `:test` with errors, an owned addon, `gone`, a stored token with the same URL and none with another URL, `422` for a source that cannot be read, `429` for a second one, and a free slot after a caller that went away.
- [ ] Write `TestCatalogSourceTokenStaysSecret`: create, edit, test and fail with the token `s3cret-token`. It is in no answer, log line, audit row, event or sync status.
- [ ] Run `go test ./internal/api -run CatalogSource`. Expected: FAIL. Implement, with the OpenAPI entries. Run again, then `make generate`. Expected: PASS, and `web/src/api/schema.d.ts` has the new types. Commit.

### Task 6: The UI

**Files:** Create `web/src/pages/admin/catalog-source-dialog.tsx`, `catalog-source-dialog.test.tsx`. Modify `web/src/pages/admin/sources.tsx`, `sources.test.tsx`.

**Interfaces, produces:** `SourceDialog({ source, open, onOpenChange })`, where no `source` means Add; `DeleteSourceDialog({ source, open, onOpenChange })`.

- The fields, the test result and the two warnings are the ones of section 4 of the spec.
- A test result goes away when a field changes, so it never describes other values.
- The token is trimmed, lives in component state only, and is cleared when the dialog closes. In Edit its hint is `Leave empty to keep the stored token`, or, after a change of the URL, `The URL changed, so the stored token is removed. Enter it again.`
- Edit has a **Remove token** checkbox when a token is stored.
- A `412` offers **Reload**, as the namespace dialog does, with the fields locked while it loads.
- The page subtitle becomes: `Where clusters and addons come from. Inventories are set in the server config.`

- [ ] Write tests for each line above, the body of each call, the role check, and a config source with **Sync now** only.
- [ ] Run `npm test -- --run src/pages/admin`. Expected: FAIL. Implement. Then run `npm test`, `npm run lint`, `npm run build` and `npm run size`. Expected: PASS. Commit.
- [ ] Open the dialogs in Chromium with a mocked API at 1280 and 390 pixels, and run axe. Expected: 0 problems.

### Task 7: Docs and e2e

**Files:** Modify `docs/concepts/git-catalog.md`, `http-catalog.md`, `ui.md`, `docs/upgrading.md`, `test/e2e/e2e_test.go`.

- [ ] Docs: how to add a source in the UI, what an edit and a delete do, and the name rule. `upgrading.md` gets `## Unreleased` with the migration and the rollback text of section 9.
- [ ] e2e subtest `TestE2ECatalogSource`: add an HTTP source through the API, wait for its addon, delete the source, and check that the addon is still there and can be edited.
- [ ] Run all: `go build ./...`, `go vet ./...`, `go vet -tags e2e,ui ./test/e2e/...`, `go test ./...` with the test database, the web checks, the name scan and the prose check. Expected: all pass. Commit.
