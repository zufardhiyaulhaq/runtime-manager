# Adapter contracts Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One OpenAPI 3.1 contract file per HTTP adapter, a built-in `http` catalog source, tests that keep the Go adapters and the files the same, and a `runtime-manager adapter-check` command.

**Architecture:** The 5 files live in `api/adapters/` and are embedded. `internal/adaptercontract` loads them and checks a request or an answer against them with kin-openapi; tests and the checker use it. The `http` catalog source turns a JSON catalog into the same `CatalogFile` list a git source gives, so the core does not change. `internal/adaptercheck` runs black-box checks against a running service; `cmd/runtime-manager` calls it.

**Tech Stack:** Go 1.26, `github.com/getkin/kin-openapi` v0.154.0 (`openapi3`, `openapi3filter`, one of its `routers` packages), PostgreSQL for the DB tests.

**Spec:** `docs/design/2026-12-15-adapter-contracts.md`

## Global Constraints

- The wire format of the approval gate, inventory, access provider and event webhook does not change. A service built from today's docs keeps working.
- The repo is public. No employer, platform, internal or person names in code, tests, docs, commits. Example hosts are `example.com`, example IPs are `10.0.0.x`. Before each commit run the name scan from the rules file on the added lines; it must print nothing. The scan pattern itself never goes into this repo.
- No secret in an error, a log, a check line or a test failure message: no token, no secret, no kubeconfig, no answer body of an approval, inventory or access service. A schema error is shown as `<JSON pointer>: <schema keyword>` only, never the value.
- Docs are easy English: short sentences, no idioms, no em dashes, no arrows in prose.
- Commits: `git commit -s`, a conventional subject (`feat:`, `fix:`, `docs:`, `test:`), and the trailer `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- No new Go module, except a router package that is part of kin-openapi (and its own dependencies already in `go.sum`).
- Each contract file: OpenAPI `3.1.0`, `info.version: 1.0.0`, stands alone (no `$ref` to another file), and has at least one example for every request body and every answer body it documents. An answer with no documented body (a `404`, a `2xx` of an event receiver) needs none.
- Time limits: 10 seconds for approval, inventory, access and events; 1 minute for the catalog. Body limit of a catalog answer: `32 << 20` bytes.
- `make check` (generate, vet, test, clean `git diff`) passes after every task. DB tests run with the env var named by `storetest.URLEnv` set.

## Review Focus

1. A catalog answer whose `revision` equals `since` but that holds a different `addons` list: the source reports "unchanged" and nothing is applied. (Task 3, `TestFetchSameRevisionIgnoresList`.)
2. A catalog revision with characters that need escaping (`a&b c/d`): `since` is sent query-escaped, and the same value comes back as unchanged. (Task 3, `TestFetchEscapesSince`.)
3. A catalog service that answers `302` to another host: the source follows no redirect and fails with the status, not the body. (Task 3, `TestFetchNoRedirect`.)
4. A service that echoes the token or returns a kubeconfig in a failing answer: no check line holds the token or any kubeconfig text. (Task 5, `TestOutputHoldsNoSecret`.)
5. A catalog answer larger than the limit: the fetch fails as a whole, nothing partial is applied. (Task 3, `TestFetchTooLarge`.)

---

### Task 1: Contract package, inventory and access files

**Files:**
- Create: `api/adapters/embed.go`, `api/adapters/inventory.yaml`, `api/adapters/access.yaml`
- Create: `internal/adaptercontract/contract.go`, `internal/adaptercontract/contract_test.go`
- Create: `pkg/adapter/inventory/http/contract_test.go`, `pkg/adapter/access/http/contract_test.go`
- Modify: `api/openapi.yaml:13-70` (the 2 `x-…-http-protocol` extensions)
- Modify: `docs/concepts/inventories.md`, `docs/concepts/access-providers.md` (the line that points to the extension)

**Interfaces:**
- Produces, in package `adapterspec` (`api/adapters`): `var Files map[string][]byte`, keyed `"approval"`, `"inventory"`, `"access"`, `"events"`, `"catalog"` (filled with `//go:embed`; Task 1 embeds the 2 files it adds, Tasks 2 and 3 add theirs).
- Produces, in package `adaptercontract`:
  - `func Load(name string) (*openapi3.T, error)`: parses and validates `adapterspec.Files[name]` once, then caches.
  - `func ValidateRequest(name string, r *http.Request, body []byte) error`: method, path (relative to the configured url, so the test strips the server's base path), headers, query and body.
  - `func ValidateResponse(name string, r *http.Request, status int, h http.Header, body []byte) error`
  - `func Examples(name, method, path string, status int) ([][]byte, error)`: every example body of that answer, as JSON.
  - `func Clean(err error) string`: the error as `<JSON pointer>: <schema keyword>` lines, with no value. Used by tests' failure messages and the checker.

- [ ] **Step 1: Write the failing tests in `internal/adaptercontract/contract_test.go`**
  - `TestFilesValid`: for each name in `adapterspec.Files`, `Load` returns no error, `doc.OpenAPI == "3.1.0"`, `doc.Info.Version == "1.0.0"`.
  - `TestFilesStandAlone`: no file holds a `$ref` whose value does not start with `#`.
  - `TestEveryAnswerHasExample`: for every operation and every answer that documents a body, `Examples` returns at least one; every request body has an example too.
  - `TestCleanHidesValue`: validate `{"clusters":[{"name":"s3cr3t-value","endpoint":5}]}` against `GET /clusters` 200 of `inventory`; `Clean(err)` holds `/clusters/0/endpoint` and does not hold `s3cr3t-value` or `5`.
- [ ] **Step 2: Run** `go test ./internal/adaptercontract/...`. Expected: FAIL, package and files do not exist.
- [ ] **Step 3: Write `inventory.yaml` and `access.yaml`** from today's code and docs: `pkg/adapter/inventory/http/http.go`, `pkg/adapter/access/http/http.go`, `docs/concepts/inventories.md`, `docs/concepts/access-providers.md`, and the 2 extensions in `api/openapi.yaml`. Inventory: `GET /clusters` answers `{clusters: [...]}` (`clusters` required), `GET /clusters/{name}` answers one cluster or `404`; a cluster requires `name` and `endpoint.server`. Access: `POST /kubeconfig` with `{cluster: {name, env, provider, labels, endpoint, access_config}}`, answer `{kubeconfig}` (required) or `404`. Both: `bearerAuth` security marked optional, answer objects allow extra fields, and `info.description` states the client rules (10 s, no redirect, bearer token when `token_env` is set, body limit 8 MiB, any other non-2xx is a failure, an error never holds the body, inline kubeconfig only for access).
- [ ] **Step 4: Write `embed.go` and `contract.go`.** Route with a kin-openapi router built from the doc (`servers` empty, paths relative). `ValidateRequest`/`ValidateResponse` use `openapi3filter` with security checks off.
- [ ] **Step 5: Run** `go test ./internal/adaptercontract/...`. Expected: PASS.
- [ ] **Step 6: Write the drift tests.** In each adapter package, a test server that records the request and answers from the file.
  - Inventory `TestContractRequests`: `Get` and `List` send requests that pass `ValidateRequest`; with a token set, the header is `Authorization: Bearer <token>`.
  - Inventory `TestContractExamples`: each 200 example of `GET /clusters` and `GET /clusters/{name}` is accepted by `List`/`Get`; the 404 makes `Get` return an error with `errors.Is(err, adapter.ErrNotFound)`.
  - Access `TestContractRequests`: `AdminKubeconfig` sends a request that passes `ValidateRequest`.
  - Access `TestContractExamples`: each 200 example is accepted; the 404 gives `errors.Is(err, ErrNoKubeconfig)`.
- [ ] **Step 7: Run** `go test ./pkg/adapter/inventory/... ./pkg/adapter/access/...`. Expected: PASS. If an example is refused, the file is wrong, not the adapter: fix the file.
- [ ] **Step 8: Replace the 2 extensions** in `api/openapi.yaml` with `x-inventory-http-protocol: {contract: api/adapters/inventory.yaml}` and `x-access-http-protocol: {contract: api/adapters/access.yaml}`. In `inventories.md` and `access-providers.md`, the sentence that names the extension now links the contract file instead.
- [ ] **Step 9: Run** `make check`. Expected: PASS, clean diff.
- [ ] **Step 10: Commit** `feat: OpenAPI contracts for the http inventory and access provider`.

### Task 2: Approval and events files

**Files:**
- Create: `api/adapters/approval.yaml`, `api/adapters/events.yaml`; Modify: `api/adapters/embed.go`
- Create: `pkg/adapter/approval/http/contract_test.go`, `pkg/adapter/events/webhook/contract_test.go`
- Modify: `internal/store/integrations_test.go` (the `oneEvent` helper), add `internal/store/main_test.go` (or extend the existing `TestMain`), `internal/catalog/sync_test.go`
- Modify: `docs/concepts/approval.md`, `docs/concepts/events.md`

**Interfaces:**
- Consumes: `adaptercontract.Load`, `ValidateRequest`, `ValidateResponse`, `Examples`, `Clean` (Task 1).
- Produces, in `adaptercontract`: `func ValidateEvent(e adapter.Event) error` (marshals `e` as the webhook does, checks it as the body of `POST /` in `events`, and checks `e.Data` against the family schema of `e.Type`; an unknown type is an error), and `func EventTypes() ([]string, error)` (the `type` enum of `events.yaml`).

- [ ] **Step 1: Write the failing tests.**
  - Approval `TestContractRequests`: `Request` sends a body with all 8 keys, which passes `ValidateRequest`, also with `Instance == ""` and `CallbackURL == ""`; `Status` sends `GET /{ref}` with the ref path-escaped (use ref `a/b c`).
  - Approval `TestContractExamples`: each 200 example of `POST /` gives the example's `ref`; each 200 example of `GET /{ref}` gives a decision with that state.
  - Approval `TestCallbackExample`: the callback example in the file's description component (`components.schemas.Callback` with its example), signed with `Sign`, passes `VerifyCallback`.
  - Webhook `TestContractRequests`: `Send` sends `POST /` with the 4 `X-Event-*` headers and a body that passes `ValidateRequest`; no `Authorization` header.
  - `TestEventTypesMatchDocs` in `adaptercontract`: `EventTypes()` equals the 17 types of the table in `docs/concepts/events.md` plus `adapter.check`.
- [ ] **Step 2: Run** `go test ./pkg/adapter/approval/... ./pkg/adapter/events/... ./internal/adaptercontract/...`. Expected: FAIL, files missing.
- [ ] **Step 3: Write `approval.yaml`** from `pkg/adapter/approval/http/http.go` and `approval.md`: `POST /` (all 8 keys required, strings, `callback_url` and `instance` may be empty, `kind` is the enum of the 7 kinds), answer `{ref}` required non-empty; `GET /{ref}` answers `{state, message}`, `state` enum `pending|approved|rejected`. A `Callback` schema under `components.schemas`, with an example, is the body the service sends back. The description holds the 3 rules (same ref for the same `operation_id`, Status after a decision, answer within 10 s), the callback (body `{ref, state, message}`, headers `X-Approval-Timestamp` and `X-Approval-Signature: sha256=<hex>`, HMAC of `"<timestamp>.<body>"`, 5 minute window) with a pointer to `POST /v1/operations/{id}:approval-callback` in `api/openapi.yaml`, and the body limit 1 MiB. The gate's client follows redirects today, unlike the other adapters, so the file does not say "no redirect": it says a service must answer itself and must not redirect.
- [ ] **Step 4: Write `events.yaml`** from `webhook.go`, `events.md` and the triggers in `internal/store/migrations/0004_integrations.sql`, `0006_cluster_origin.sql` and `internal/catalog/{apply,sync}.go`: `POST /` with headers `X-Event-Id`, `X-Event-Type`, `X-Event-Timestamp`, `X-Event-Signature` (all required); body `{id, type, time, subject: {kind, key}, data}`, `type` an enum of the 17 types plus `adapter.check`; `data` is `{type: object}` in the body schema. Under `components.schemas`, one schema per type family documents the known fields of `data`, each with `additionalProperties: true`: `EventDataOperation` (`operation.*`), `EventDataCluster` (`cluster.*`), `EventDataInstance` (`instance.health_changed`), `EventDataBreaker` (`breaker.*`), `EventDataOrphan` (`orphan.found`), `EventDataCatalog` (`catalog.*`), `EventDataCheck` (`adapter.check`). The body's description names which schema goes with which type. Answer: any `2xx` is taken; the body is not read. The description says: no bearer token; drop a repeated `id`; refuse a bad signature and a timestamp more than 5 minutes from your clock; `adapter.check` comes only from adapter-check and may be dropped.
- [ ] **Step 5: Add `ValidateEvent` and `EventTypes`**, embed the 2 files, run Step 2's command. Expected: PASS.
- [ ] **Step 6: Write the event data tests (DB).**
  - In `internal/store/integrations_test.go`, `oneEvent` also builds the `adapter.Event` the deliverer would send for that row (see `internal/events/deliverer.go` for how), checks it with `ValidateEvent`; it records the type in a package set guarded by a mutex.
  - `TestMain` in `internal/store`: after `m.Run()`, when the DB URL is set, every type of `EventTypes()` except `catalog.synced`, `catalog.sync_failed` and `adapter.check` was recorded; else it prints the missing types and exits 1. It skips this check when the tests failed already, or when `-run`, `-skip`, `-short` or `-list` is set, because then not every test ran.
  - In `internal/catalog/sync_test.go`, the tests that read `catalog.synced` and `catalog.sync_failed` rows check them with `ValidateEvent`.
- [ ] **Step 7: Run** `go test ./internal/store/... ./internal/catalog/...` with the DB URL set. Expected: PASS. A failing family schema means the file is wrong: fix the file.
- [ ] **Step 8: Docs.** `approval.md`: link `api/adapters/approval.yaml`; fix line 8: with an empty `callback_base_url`, `callback_url` is sent as `""`. `events.md`: link `api/adapters/events.yaml`; add the 2 rules (refuse a bad signature, refuse a timestamp more than 5 minutes from your clock); add `adapter.check` to the table ("only from `runtime-manager adapter-check`; drop it").
- [ ] **Step 9: Run** `make check`. Expected: PASS.
- [ ] **Step 10: Commit** `feat: OpenAPI contracts for the http approval gate and the event webhook`.

### Task 3: Catalog file and the http catalog source

**Files:**
- Create: `api/adapters/catalog.yaml`; Modify: `api/adapters/embed.go`
- Create: `pkg/adapter/catalog/http/http.go`, `pkg/adapter/catalog/http/http_test.go`, `pkg/adapter/catalog/http/contract_test.go`
- Create: `internal/adaptercontract/catalog_copy_test.go`

**Interfaces:**
- Consumes: Task 1's `adaptercontract` functions.
- Produces, in package `http` (import path `.../pkg/adapter/catalog/http`, imported as `cathttp`):
  - `const Timeout = time.Minute`, `const MaxBody = 32 << 20`
  - `type Options struct { Name, URL, Token string; Client *nethttp.Client }`
  - `func New(o Options) (*Source, error)`: refuses an empty name, a URL that is not `http`/`https` with a host, or that holds a user, a query or a fragment.
  - `func (s *Source) Name() string`, `func (s *Source) Fetch(ctx context.Context, since string) (adapter.CatalogSnapshot, bool, error)`
  - `func ToSnapshot(body []byte, since string) (snap adapter.CatalogSnapshot, changed bool, err error)`: the JSON to files step, with every whole-answer check of the spec section 5. Used by `Fetch` and by the checker (Task 5).

- [ ] **Step 1: Write the failing tests in `http_test.go`.** A test server serves a JSON catalog per test.
  - `TestToSnapshotFiles`: the spec's example catalog gives exactly `addons/ingress/addon.yaml`, `addons/ingress/versions/4.11.0.yaml`, `addons/ingress/overlays/prod.yaml`; each file is JSON; `addon.yaml` has no `versions` or `overlays` key and keeps `name`; every other field is copied as it came (an unknown field `foo: 1` in a version is still in its file).
  - `TestToSnapshotParses`: the files of the example pass `catalog.Parse` with no error.
  - `TestToSnapshotUnknownFieldBreaksOnlyThatAddon`: 2 addons, one with an unknown field; `catalog.Parse` of the files gives an error for that addon only.
  - `TestToSnapshotWholeAnswerErrors`, table driven, each must return an error and no files: not JSON; no `revision`; empty `revision`; `addons: []`; `addons` missing with `revision != since`; 2 addons named `a`; 2 versions `1.0.0` in one addon; 2 overlays `prod` in one addon; a version with no `version`; an overlay with no `name`; names `""`, `a/b`, `.`, `..` (as addon, version and overlay name). The error names the addon and the rule and not a value of another field.
  - `TestToSnapshotUnchanged`: `revision == since` with `addons` missing gives `changed == false`, `Files == nil`, `Revision == since`.
  - `TestFetchSameRevisionIgnoresList`: `revision == since` with a different list gives `changed == false`.
  - `TestFetchEscapesSince`: with `since = "a&b c/d"` the server sees the query `since` equal to it; with `since == ""` the request has no `since` parameter.
  - `TestFetchToken`: `Authorization: Bearer <token>` when a token is set, no header when not.
  - `TestFetchNoRedirect`: a `302` gives an error that names the status; the redirect target gets no call.
  - `TestFetchStatusError`: a `500` with body `secret-body` gives an error that names the URL (scheme, host, path only) and 500 and does not hold `secret-body` or the token.
  - `TestFetchTooLarge`: a body of `MaxBody+1` bytes gives an error.
  - The 4 conformance cases as own tests: `TestFetchFirst`, `TestFetchUnchanged`, `TestFetchNewRevision`, `TestFetchCancelled` (a cancelled ctx returns an error at once).
- [ ] **Step 2: Run** `go test ./pkg/adapter/catalog/http/...`. Expected: FAIL, package missing.
- [ ] **Step 3: Implement** `ToSnapshot` and `Source`. Decode each addon, version and overlay as `map[string]json.RawMessage` so no field is lost; take `versions` and `overlays` out of the addon map; marshal the rest back as the file. Request `GET <url>/catalog` (trailing `/` of the URL trimmed) with `Accept: application/json`. Client: `Timeout`, `CheckRedirect` returns `nethttp.ErrUseLastResponse`, the otel transport as the other adapters use. Errors use `safeurl.Shown`.
- [ ] **Step 4: Run** Step 2's command. Expected: PASS.
- [ ] **Step 5: Write `catalog.yaml`:** `GET /catalog` with optional query `since`; answer `{revision (required, non-empty), addons}`; `CatalogAddon` = the writable properties of `Addon` in `api/openapi.yaml` plus `versions` (array of `CatalogVersion`) and `overlays` (array of `CatalogOverlay`), `additionalProperties: false`; `CatalogVersion` = writable `AddonVersion` with `missing` left out of the `status` enum (only runtime-manager sets it), `additionalProperties: false`; `CatalogOverlay` = writable `Overlay`, `additionalProperties: false`. Each keeps the `required` list of its API schema, and `CatalogAddon` also requires `versions` and `overlays`. The 3 schemas are flat (no `allOf`), because `additionalProperties: false` does not work across `allOf`. The description holds the rules of spec section 5 (unchanged by revision only, empty list is a failure, the whole-answer errors, 1 minute, 32 MiB, no redirect, bearer token when set, a broken addon keeps its last good state).
- [ ] **Step 6: Write the contract tests.**
  - `contract_test.go`: `Fetch` sends a request that passes `ValidateRequest`; each 200 example passes `ToSnapshot` and the files pass `catalog.Parse` with no error.
  - `catalog_copy_test.go` `TestCatalogSchemasMatchAPI`: for the 3 pairs (`CatalogAddon`/`Addon`, `CatalogVersion`/`AddonVersion`, `CatalogOverlay`/`Overlay`), the property names of the catalog schema (without `versions`, `overlays`) equal the API schema's property names without the read-only ones (`source`, `addon`, `created_at`, `updated_at`, and any other marked `readOnly`), the `required` lists are equal (`CatalogAddon` also requires `versions` and `overlays`), and each property's schema, resolved, marshals to the same JSON. The one allowed difference is `missing` in the version `status` enum.
- [ ] **Step 7: Run** `go test ./pkg/adapter/catalog/http/... ./internal/adaptercontract/...`. Expected: PASS.
- [ ] **Step 8: Run** `make check`. Expected: PASS.
- [ ] **Step 9: Commit** `feat: an http catalog source and its OpenAPI contract`.

### Task 4: Config and wiring for `type: http`

**Files:**
- Modify: `internal/config/config.go:142-160` (the `CatalogSource` comment) and `resolveCatalogSources` (around line 525), `internal/config/config_test.go`
- Modify: `pkg/server/catalogs.go`, `pkg/server/catalog_wiring_test.go`
- Create: `docs/concepts/http-catalog.md`; Modify: `docs/reference/configuration.md:138-149`, `docs/concepts/git-catalog.md` (one line that links the HTTP catalog), `docs/README.md` (index line)

**Interfaces:**
- Consumes: `cathttp.New(cathttp.Options{Name, URL, Token})` (Task 3).

- [ ] **Step 1: Write the failing tests.**
  - Config, table driven: `{name: c, type: http, url: https://catalog.example.com/api}` loads; `http://` loads; `token_env` set reads the token; `branch` or `path` with type `http` is refused (`branch and path are only for type git`); a URL with a user, a query or a fragment is refused; `ftp://` is refused (`url must start with http:// or https://`); no `url` is refused. An error never holds the URL or the token.
  - Wiring: a config with a `type: http` source builds a `*cathttp.Source`; an added source whose `Name()` is `http` is refused at start with `an added catalog source may not be named http; that is a built-in type`.
- [ ] **Step 2: Run** `go test ./internal/config/... ./pkg/server/...`. Expected: FAIL.
- [ ] **Step 3: Implement.** In `resolveCatalogSources`, type `http` takes `url` and `token_env`, and refuses `branch` and `path`; other added types still refuse all 4. In `buildCatalogSources`, reserve `http` next to `git`, and build `cathttp.New` for it. Search for other code that knows the type `git` (API, UI, Helm chart, the sync loop and its time limit) and make it work for `http` too. Update the comments and the unknown-type error (`the built-in types are git and http`).
- [ ] **Step 4: Run** Step 2's command. Expected: PASS.
- [ ] **Step 5: Docs.** `http-catalog.md`: config, the call, the JSON with the spec's example, unchanged, the whole-answer errors, strict fields, that the git rules apply (link to the section "How a sync applies the files" of `git-catalog.md`), the sync webhook, a link to `api/adapters/catalog.yaml` and to `adapter-check catalog`. `configuration.md`: `type` says `git` and `http` are built in; `url`, `token_env` rows say which type takes what (`http`: `http://` or `https://`, token sent as `Authorization: Bearer`).
- [ ] **Step 6: Run** `make check` and the name scan. Expected: PASS, nothing printed by the scan.
- [ ] **Step 7: Commit** `feat: catalog sources of type http`.

### Task 5: adapter-check for inventory, access and catalog, and the command

**Files:**
- Create: `internal/adaptercheck/check.go`, `internal/adaptercheck/inventory.go`, `internal/adaptercheck/access.go`, `internal/adaptercheck/catalog.go`, `internal/adaptercheck/check_test.go`
- Modify: `cmd/runtime-manager/main.go`; Create: `cmd/runtime-manager/main_test.go`

**Interfaces:**
- Consumes: `adaptercontract.ValidateResponse`, `Clean` (Task 1); `cathttp.ToSnapshot` (Task 3); `catalog.Parse`; `kubeconfig.RESTConfig` from `pkg/adapter/kubeconfig`.
- Kinds `approval` and `events` come in Task 6. Until then `Run` answers "unknown kind" for them, but the CLI already has all flags.
- Produces:
  - `type Options struct { URL, Token string; Secret []byte; Request []byte; CreateTicket bool; Wait time.Duration; Client *http.Client; Now func() time.Time }`
  - `func Run(ctx context.Context, kind string, o Options, out io.Writer) (failed bool, err error)`: `err` is for a run that cannot start (unknown kind, a missing required option); `failed` is true when any check line is `FAIL`.
  - Each check writes one line: `PASS <check>`, `FAIL <check>: <reason>` or `SKIP <check>: <reason>`. Check names: inventory `list`, `names`, `labels`, `get`, `not-found`; access `request`, `kubeconfig`, `not-found`; catalog `fetch` (status, time limit and the whole-answer rules of `ToSnapshot`), `files` (the answer matches `catalog.yaml`, and `catalog.Parse` finds no broken addon), `unchanged`. A check whose input failed is `SKIP <check>: needs <earlier check>`.
  - CLI: `runtime-manager adapter-check <kind> --url URL [--token-env NAME] [--secret-env NAME] [--request FILE] [--create-ticket] [--wait DURATION]`. A named env var that is empty or unset is an error that names the variable. Exit 0 when nothing failed, 1 when a check failed, 2 for a usage error.

- [ ] **Step 1: Write the failing tests in `check_test.go`**, each with a fake service (`httptest.Server`):
  - `TestInventoryGood`: a correct fake gives `PASS` for all 5 checks.
  - `TestInventoryBad`, table driven, one broken fake per row, the named check is `FAIL`: duplicate names (`names`); a label key `Bad Key` (`labels`); `GET /clusters/a` differs from its list entry (`get`); an unknown name answers 200 (`not-found`); a list entry without `endpoint` (`list`, the reason is a JSON pointer).
  - `TestInventoryGetsAtMost20`: with 50 clusters, at most 20 `GET /clusters/{name}` calls are made.
  - `TestAccessGood` and `TestAccessBad`: no `--request` is a run error; a request file that does not match `access.yaml` is `FAIL request`; a kubeconfig that names a file (`client-certificate: /x`) is `FAIL kubeconfig`; the missing cluster (name `adapter-check-missing`, server `https://adapter-check.invalid`) answering 200 is `FAIL not-found`.
  - `TestCatalogGood` and `TestCatalogBad`: a broken addon (unknown field) is `FAIL files` and names the addon; an answer without `revision` is `FAIL fetch`; `GET /catalog?since=<revision>` answering a new revision is `FAIL unchanged`.
  - `TestSlowAnswerFails`: an inventory fake that sleeps past a lowered limit fails its check (the limit comes from `Options.Client.Timeout` when set, else 10 s, or 1 minute for catalog).
  - `TestOutputHoldsNoSecret`: fakes that put the token in every answer and a full kubeconfig in failing answers; the whole output does not hold the token, `BEGIN CERTIFICATE`, `client-key-data` or `token:`.
- [ ] **Step 2: Run** `go test ./internal/adaptercheck/...`. Expected: FAIL, package missing.
- [ ] **Step 3: Implement** the 3 kinds. Every answer is checked with `ValidateResponse` before its content is used (for the catalog this is part of `files`, after `fetch`); a schema failure is `FAIL <check>: ` + `Clean(err)`. A kubeconfig is checked with `kubeconfig.RESTConfig` and then dropped; its error text is shown only when it is a `*kubeconfig.Error`. The client follows no redirect.
- [ ] **Step 4: Run** Step 2's command. Expected: PASS.
- [ ] **Step 5: Write the CLI test** `TestAdapterCheckCommand` in `cmd/runtime-manager/main_test.go` (build the binary with `go build` into `t.TempDir()`, or move the dispatch into a `run(args []string, env func(string) string, out io.Writer) int` and test that): unknown kind gives exit 2; `--token-env EMPTY_VAR` with the var unset gives exit 2 and a message naming `EMPTY_VAR`; a good inventory fake gives exit 0; a bad one gives exit 1.
- [ ] **Step 6: Implement** the `adapter-check` subcommand with its own `flag.FlagSet`, next to `version`. `--request FILE` is read from disk.
- [ ] **Step 7: Run** `go test ./cmd/... ./internal/adaptercheck/...`. Expected: PASS.
- [ ] **Step 8: Run** `make check`. Expected: PASS.
- [ ] **Step 9: Commit** `feat: adapter-check for inventory, access and catalog services`.

### Task 6: adapter-check for approval and events, and the docs

**Files:**
- Create: `internal/adaptercheck/approval.go`, `internal/adaptercheck/events.go`; Modify: `internal/adaptercheck/check_test.go`
- Create: `docs/reference/adapter-check.md`
- Modify: `docs/concepts/adapters.md`, `docs/concepts/inventories.md`, `docs/concepts/access-providers.md`, `docs/concepts/approval.md`, `docs/concepts/events.md`, `docs/concepts/http-catalog.md` (a line that links `adapter-check` each), `docs/upgrading.md` (the `0.1.0` entry), `docs/README.md` (index lines for the reference page and the contracts)

**Interfaces:**
- Consumes: `Run`, `Options` and the line format (Task 5); `adaptercontract.ValidateEvent` (Task 2); `Sign(secret []byte, t time.Time, body []byte) (timestamp, signature string)` exported by `pkg/adapter/approval/http` (the event webhook uses the same scheme; `pkg/adapter/internal/hmacsig` cannot be imported from `internal/adaptercheck`).
- Check names: approval `request`, `same-ref`, `status`, `decision`; events `signed`, `repeat`, `bad-signature`, `old-timestamp`.

- [ ] **Step 1: Write the failing tests.**
  - `TestApprovalNeedsCreateTicket`: without `CreateTicket`, `Run` returns an error and makes no call.
  - `TestApprovalGood`: a fake that keeps refs by `operation_id` gives `PASS` for `request`, `same-ref`, `status`, and `SKIP decision: --wait not set`. The fake sees 2 `POST /` calls with the same `operation_id`, all 8 keys, `kind` `install`, `cluster` and `instance` `adapter-check`, `callback_url` `""`, and a `summary` that says it is a test.
  - `TestApprovalNewRefEachTime`: a fake that gives a new ref per request is `FAIL same-ref`.
  - `TestApprovalWait`: with `Wait` set and a fake that turns `approved` after 2 polls, `decision` is `PASS`; a fake that stays `pending` is `FAIL decision: no decision within <wait>`; a fake that goes back to `pending` after a decision is `FAIL decision`. Use a short poll interval through an unexported test hook.
  - `TestEventsNeedSecret`: without `Secret`, `Run` returns an error.
  - `TestEventsGood`: a fake that checks the signature and a 5 minute window gives `PASS` for all 4. The 4 bodies are `adapter.check` events that pass `ValidateEvent`; `repeat` sends the same `X-Event-Id` and body as `signed`.
  - `TestEventsTakesBadSignature` and `TestEventsTakesOldTimestamp`: a fake that takes everything is `FAIL bad-signature` and `FAIL old-timestamp`. The old timestamp is `Now() - 10 minutes`, signed correctly for that timestamp.
- [ ] **Step 2: Run** `go test ./internal/adaptercheck/...`. Expected: FAIL.
- [ ] **Step 3: Implement** both kinds. The `operation_id` and the event `id` are random UUIDs (v4), as the server sends; `approval_ref` is `adapter-check-<random hex>`; the event has `subject` `{kind: adapter_check, key: adapter-check}`, `data` `{message: "test event from runtime-manager adapter-check"}`. Poll every 5 s while `Wait` lasts.
- [ ] **Step 4: Run** Step 2's command and `go test ./cmd/...`. Expected: PASS.
- [ ] **Step 5: Docs.**
  - `adapter-check.md`: the command, each flag, the table of checks per kind with its side effects (one ticket; a real admin kubeconfig that is checked in memory and dropped; 4 test events), the exit codes, and that output never holds a secret.
  - `adapters.md`: a section "Write an adapter service" with a table of the 5 contract files (kind, file, config type, concept doc) and how to use `adapter-check`; a note that the Go-only adapters have no HTTP contract.
  - Each concept doc gets one line that links `adapter-check <kind>`.
  - `upgrading.md` `0.1.0` entry: the 5 contract files; catalog type `http` and the reserved name `http`; the event type `adapter.check`; the command; the 2 replaced extensions in `api/openapi.yaml`; receivers should refuse bad signatures and old timestamps.
- [ ] **Step 6: Run** `make check` and the name scan on all commits of the branch. Expected: PASS, nothing printed by the scan.
- [ ] **Step 7: Commit** `feat: adapter-check for approval gates and event receivers` (code) and `docs: adapter contracts and adapter-check` (docs).
