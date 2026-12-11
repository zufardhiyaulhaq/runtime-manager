# M4a integrations: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** a public conformance suite per adapter interface; clusters whose details come from an inventory; an `http` access provider; a `git` catalog whose changes reach clusters; and signed webhook events for what happens in the service.

**Architecture:** 3 new outbound adapter interfaces in `pkg/adapter`: `ClusterInventory`, `CatalogSource` and `EventSink`. Adapters only fetch or send data; the core owns every rule (validation, diff, ownership, "keep the last good state"). Events come from an outbox: SQL triggers and `tx.Event` write an `events` row in the same transaction as the change, and a leader loop fans each event out to every sink with its own retry state. Catalog validation moves out of the API handlers into `internal/catalog`, so the API and the git sync share it.

**Tech stack:** as M3 (Go 1.26, `pgx/v5`, `client-go`, kin-openapi in tests). New dependency: `github.com/go-git/go-git/v5`. `sigs.k8s.io/yaml` becomes direct.

**Spec:** [docs/design/2026-12-08-runtime-manager-design.md](../design/2026-12-08-runtime-manager-design.md) §6, §8, §9 onboard, §10, §11, §14. Roadmap: [2026-12-09-v1-roadmap.md](2026-12-09-v1-roadmap.md) (M4 is split: this plan is M4a; OIDC, sessions and CSRF are M4b). M3 plan: [2026-12-11-m3-safety-approval-migration.md](2026-12-11-m3-safety-approval-migration.md).

## Global Constraints

All M1, M2 and M3 Global Constraints still apply. In addition:

- **No platform names.** No employer, product, cloud, cluster or company name appears in code, comments, docs, tests, fixtures or commit messages. A platform plugs in through an adapter (a private build, or the generic `http` adapters). Before every commit, `git diff --cached` is scanned for internal names and must show none.
- Migrations are append-only: M4a adds `0004_integrations.sql` and never edits `0001`–`0003`.
- Every new endpoint goes into `api/openapi.yaml` and `internal/api/routes.go`; `TestEveryOperationHasAction` keeps passing; every API test validates its response against the spec.
- **No secret leaves through the new paths.** Event payloads, webhook bodies, sync status, audit rows and log lines never carry values, `operations.params`, login material, kubeconfigs, tokens or HMAC secrets. An error built from an HTTP answer names the method, the redacted URL and the status code, never the body.
- **Adapters fetch; the core decides.** No adapter writes to the store or decides ownership, validity or deletes.
- **Nothing is uninstalled by a sync.** No inventory or catalog sync deletes an Application, a cluster or an instance.
- `pkg/adapter/conformance` imports only the standard library and `pkg/...` packages (never `internal/...`), and needs no Postgres, kind or network beyond `httptest`.
- Secrets come from env vars named in config (`*_env`), never from the config file. Config stays strict (`KnownFields(true)`): every new key is declared.
- An `http` adapter URL must parse with scheme `http` or `https`; a trailing `/` is trimmed. Every outbound call has a 10 s timeout.

## Design decisions this plan makes

The user settled these in the M4 grilling (2026-12-11, Q1–Q16). Rows marked *ruling* are the plan's reading of an answer; change them here before Task 1 if needed.

| # | Decision | Why |
|---|---|---|
| D1 | One package `pkg/adapter/conformance`, one exported function per interface: `CredentialStore`, `ApprovalGate`, `Authenticator`, `ClusterAccessProvider`, `ClusterAuthStrategy`, `ClusterInventory`, `CatalogSource`, `EventSink`. `credtest` and `approvaltest` move into it and are deleted. No suite for `Driver`, `Authorizer`, `ArgoCDRegistry`. | Q2. One place for a private build to import. |
| D2 | Adapters return data only: an inventory returns cluster details; a catalog source returns raw files and a revision. The core parses, validates, diffs and applies. | Q3. Every source, private ones too, behaves the same. |
| D3 | An inventory is a lookup. `POST /v1/clusters` with `inventory: <name>` reads env, provider, labels and endpoint from it; giving any of those 4 fields as well is `400`. `inventory` empty or `builtin` works as today. A cluster's inventory may change on a later `POST` (audited). | Q4, Q14. |
| D4 | Re-read: every `inventories[].interval` (default 1 h), on the leader, `List` the inventory. For each cluster it owns: changed env, provider or labels are written (`rv` bumps, workers re-render, audit actor `inventory:<name>`); a different endpoint is not applied, it sets `inventory_note` ("inventory reports endpoint <x>; move it with PATCH .../argocd-endpoint"); a cluster missing from the list gets `inventory_missing = true` (cleared when it returns). A failed `List` changes nothing and records the error. Never onboards or offboards. | Q4. Spec §15: no generator-style mass change. |
| D5 | The inventory owns env, provider and labels of its clusters. Today only `POST /v1/clusters` can set them, so D3's `400` is the whole guard. Cluster names stay unique across inventories (the primary key). | Q5. |
| D6 | `http` inventory: `GET <url>/clusters/<name>` → `{name, env, provider, labels, endpoint: {server, ca_data?, insecure?}}` (`404` = not found); `GET <url>/clusters` → `{clusters: [...]}`. `http` access provider: `POST <url>/kubeconfig` with `{cluster: {name, env, provider, labels, endpoint, access_config}}` → `{kubeconfig: "<base64>"}` (`404` = none for this cluster). Both send `Authorization: Bearer <token>` when `token_env` is set. Documented in README and openapi (as `x-` protocol docs). | Q6. |
| D7 | `git` catalog source uses go-git with in-memory storage, a single-branch depth-1 fetch. URLs `https://` (optional token from `token_env`, sent as basic-auth password) and `file://` only; SSH later. Config per source: `name, type: git, url, branch (default main), path (default ""), token_env, interval (default 5m)`. | Q7, Q13. |
| D8 | File format: under `<path>/addons/<a>/`: `addon.yaml`, `versions/<v>.yaml`, `overlays/<o>.yaml`. Each file is the API body of `POST /v1/addons`, `.../versions` or `.../overlays` in YAML; the name comes from the path (a `name`/`version` field, if present, must match). Unknown fields or unknown files inside an addon folder are errors. Git may use status `available`, `default`, `deprecated`, `blocked`; `missing` is set only by the core. | Q12. One format, one validator. |
| D9 | Apply rules, per addon, all or nothing: an addon with any invalid file keeps its last good state and its error is reported. An addon owned by another source (or by the API) is skipped and reported. Present files are upserted. A version in the DB but not in git becomes `missing` (row kept). An overlay of this source not in git is deleted. An addon of this source gone from git keeps its row; all its versions become `missing` and its overlays are deleted. Nothing is uninstalled. | Q8. |
| D10 | API writes (`PATCH`/`DELETE` addon, any write to its versions or overlays) to an addon whose `source` is not `api` are `409` "addon <a> is owned by catalog source <s>; change it in git". Creating an addon whose name exists is `409` as today. | Q8 + spec §10. |
| D11 | Sync trigger: anonymous `POST /v1/catalog-sources/{name}:sync` ignores the body and returns `202`; it sends `pg_notify('runtime_manager', 'catalog-sync:<name>')`. The leader runs the source's sync at most once per 10 s per source (calls in between merge). Unknown name: `404`. | Q9. Content always comes from git. |
| D12 | *Ruling:* events are written in the same transaction as the change by **SQL triggers** on the rows (so no code path can forget one) plus `(*Tx).Event` for catalog sync. Types: `operation.waiting_approval\|running\|succeeded\|failed\|superseded\|cancelled` (a reject is `operation.failed` with "rejected by …" in `message`), `cluster.onboarded` (→ `READY` from `ONBOARDING`), `cluster.offboarded` (→ `OFFBOARDED`), `cluster.inventory_missing` (false → true), `instance.health_changed`, `breaker.tripped`, `breaker.reset`, `orphan.found` (a new orphan row), `catalog.synced` (a sync that changed rows), `catalog.sync_failed` (only when the error text changes, not every 5 min). | Q10, Q16. Triggers cover the reconciler paths the audit log misses. |
| D13 | Event body: `{id, type, time, subject: {kind, key}, data}`. `data` holds ids, names, states, `message`, generations and an API `path`, never values or params. Each sink filters by `types` (prefix match; empty = all). | Q10. |
| D14 | Delivery: the leader fans out each new event once (`events.fanned_out = false` → one `event_deliveries` row per matching sink → `true`, one transaction), so a late-committing transaction is never skipped. Each delivery is sent on its own: `2xx` = delivered; anything else retries after `10s·2^attempts` (max 1 h); 24 h after the event it is `DEAD`. A sink added later gets only new events; deliveries of a removed sink are deleted. Events and deliveries are deleted 7 days after the event when no delivery is `PENDING`. Metrics: `runtime_manager_event_deliveries_pending{sink}`, `runtime_manager_event_deliveries_dead_total{sink}`. | Q11. At least once; a failing sink never blocks others. |
| D15 | Webhook headers: `X-Event-Id`, `X-Event-Type`, `X-Event-Timestamp` (Unix seconds), `X-Event-Signature: sha256=<hex HMAC-SHA256 of "<timestamp>.<body>">`, the same scheme as the M3 approval gate (reuse its `Sign`). | Q11. |
| D16 | Changes that come from git are not gated, like API catalog changes. Each sync that changed rows writes one audit row (actor `catalog:<source>`, action `sync`, object `catalog_source/<name>`, `after: {revision, addons}`). | Q16. |
| D17 | Read-only status: `GET /v1/inventories` and `GET /v1/catalog-sources` list configured sources with `{name, type, last_attempt_at, last_success_at, revision, error, errors: {<addon>: msg}}` from a `sync_status` table. Clusters gain `inventory`, `inventory_missing`, `inventory_note` in their JSON. | Q15. |
| D18 | *Ruling:* config: `inventories: [{name, type: http, url, token_env, interval}]`, `access_providers: [{name, type: http, url, token_env}]`, `catalog_sources: [...]` (D7), `events: {sinks: [{name, type: webhook, url, secret_env, types}]}`. Names are DNS labels, unique per section; `builtin`, `inline` and `api` are reserved. `WithClusterInventory`, `WithCatalogSource`, `WithEventSink` add private adapters (a config entry may name their `type`). | Q15. Same shape as `approval.gates`. |

## Review Focus

1. **One broken addon in a good commit.** Expected: the other addons apply; the broken one keeps its last good rows; its error shows in `GET /v1/catalog-sources`. Test: Task 9 `TestSyncBrokenAddonKeepsLastGood`.
2. **The version a running instance uses disappears from git.** Expected: the version becomes `missing`, the instance and its Application stay unchanged, new installs of it are refused. Test: Task 9 `TestVersionGoneKeepsRunningInstance`.
3. **The inventory is down, or answers an empty list.** Expected: down changes nothing but the status error; empty sets `inventory_missing` on its clusters and nothing else (no label wipe, no offboard). Test: Task 5 `TestInventoryErrorOrEmptyChangesNothing`.
4. **One sink answers 500 forever.** Expected: another sink still gets every event promptly; the failing sink's deliveries back off and end `DEAD` after 24 h. Test: Task 3 `TestFailingSinkDoesNotBlockOthers`.
5. **Two transactions commit their events out of order.** Expected: the fan-out never skips the later-committed event. Test: Task 2 `TestFanOutNoSkipOnLateCommit`.

## File structure

```
internal/store/migrations/0004_integrations.sql
internal/store/events.go, sync_status.go, clusters.go, catalog.go
pkg/adapter/adapter.go                          ClusterInventory, CatalogSource, EventSink and their types
pkg/adapter/conformance/                        one suite per interface (D1)
pkg/adapter/inventory/http/, access/http/       http adapters
pkg/adapter/catalog/git/                        git source
pkg/adapter/events/webhook/                     webhook sink
internal/catalog/                               shared validation, snapshot parse, apply
internal/inventory/                             onboard lookup, re-read
internal/events/                                fan-out and delivery
internal/config/, pkg/server/                   new sections, With... options, wiring
internal/reconcile/manager.go                   leader loops
internal/api/                                   sources status, :sync, 409 ownership, onboard inventory
test/e2e/                                       git catalog, inventory, access http, webhook
```

---

### Task 1: Conformance package and suites for existing adapters

**Files:** create `pkg/adapter/conformance/{doc.go,credential.go,approval.go,authn.go,access.go,authstrategy.go}`; delete `pkg/adapter/credential/credtest/`, `pkg/adapter/approval/approvaltest/`; change the adapter tests that called them; add calls from `statictoken`, `inline` and the 4 strategy tests.

**Interfaces:**
- Produces (all `func(t *testing.T, ...)`, each runs `t.Run` subtests):
  - `CredentialStore(t, s adapter.CredentialStore, ref func(name string) string)` — today's credtest, unchanged behaviour.
  - `ApprovalGate(t, newGate func(t *testing.T) (adapter.ApprovalGate, GateController))`, `type GateController interface{ Decide(ref string, d adapter.ApprovalDecision) }` — today's approvaltest.
  - `Authenticator(t, a adapter.Authenticator, f AuthFixture)`, `type AuthFixture struct{ Valid, Anonymous, Invalid func() *http.Request; Subject string }`.
  - `ClusterAccessProvider(t, newProvider func(t *testing.T, kubeconfigs map[string][]byte) adapter.ClusterAccessProvider)`.
  - `ClusterAuthStrategy(t, s adapter.ClusterAuthStrategy, f StrategyFixture)`, `type StrategyFixture struct{ Input adapter.LoginInput; BadConfig json.RawMessage }`.

- [ ] **Step 1: Move the 2 suites.** `git mv` the code into the new package under the names above; update `db_test.go`, `k8ssecret_test.go`, `approval/http/http_test.go`, `approval/none/none_test.go`. Run `go test ./pkg/adapter/...` — Expected: PASS, same subtests as before.
- [ ] **Step 2: Write `Authenticator` and test it against `statictoken`.** Subtests: `valid` (ok, no error, `Subject` equals `f.Subject`), `anonymous` (ok false, err nil — the chain moves on), `invalid` (never ok), `name` (non-empty). Also a self-test in `conformance` with a deliberately broken authenticator that returns `ok=true` for `Invalid`, run through a fake `testing.TB` recorder, asserting the suite reports a failure. Run, watch the self-test fail before the check exists, then pass.
- [ ] **Step 3: Write `ClusterAccessProvider` and run it on `inline`** (factory stores each kubeconfig with a credential ref). Subtests: known cluster returns the exact bytes; unknown cluster returns an error and no bytes; cancelled context returns an error (wrap in a provider whose store blocks, if needed); `Name()` non-empty.
- [ ] **Step 4: Write `ClusterAuthStrategy` and run it on the 4 strategies** with the fixtures their tests already build. Subtests: `Name()` non-empty; with `ConfigValidator`, `BadConfig` is refused; `Login(f.Input)` returns a config whose server equals `f.Input`'s endpoint server; a second `Login` also succeeds; `NeedsBootstrap() == false` implies `Login` works with `Input.Kubeconfig == nil`; cancelled context returns an error.
- [ ] **Step 5:** `go test ./...` and `go vet ./...` — Expected: PASS. Commit `test: add public conformance suites for existing adapter interfaces`.

### Task 2: Migration, outbox, triggers and spec text

**Files:** create `internal/store/migrations/0004_integrations.sql`, `internal/store/events.go`, `internal/store/sync_status.go`; change `internal/store/clusters.go`; tests `internal/store/integrations_test.go`; spec §6 (new tables, cluster columns), §9 onboard step 1 (D3), §10 (D8–D11), §11 (D12–D15); roadmap M4 row split into M4a and M4b.

**Interfaces:**
- Produces:
  - `Cluster.InventorySource string` (`json:"inventory"`, written on insert **and** on conflict update), `Cluster.InventoryMissing bool` (`json:"inventory_missing"`), `Cluster.InventoryNote string` (`json:"inventory_note"`).
  - `(*Tx).SetClusterInventoryData(name, env, provider string, labels map[string]string) (changed bool, err error)` (bumps `rv` only when changed); `(*Store).SetInventoryFlags(ctx, name string, missing bool, note string) error` (no `rv` bump).
  - `type Event struct{ ID string; Seq int64; Type, SubjectKind, SubjectKey string; At time.Time; Data json.RawMessage }`; `(*Tx).Event(typ, subjectKind, subjectKey string, data any) error`.
  - `(*Store).FanOut(ctx, sinks []SinkFilter) (int, error)`, `SinkFilter{Name string; Types []string}`.
  - `(*Store).DueDeliveries(ctx, now time.Time, limit int) ([]Delivery, error)`, `Delivery{EventID, Sink string; Attempts int; Event Event}`; `(*Store).MarkDelivered(ctx, eventID, sink string) error`; `(*Store).MarkFailed(ctx, eventID, sink, msg string, next time.Time, dead bool) error`; `(*Store).DropDeliveriesExcept(ctx, sinks []string) error`; `(*Store).PurgeEvents(ctx, before time.Time) (int, error)`; `(*Store).DeliveryCounts(ctx) (pending map[string]int, err error)`.
  - `SyncStatus{Kind, Name, Revision, Error string; Errors map[string]string; LastAttemptAt, LastSuccessAt *time.Time}`; `(*Store).PutSyncStatus(ctx, SyncStatus) error`; `(*Store).ListSyncStatus(ctx, kind string) ([]SyncStatus, error)`.

```sql
ALTER TABLE clusters ADD COLUMN inventory_missing boolean NOT NULL DEFAULT false;
ALTER TABLE clusters ADD COLUMN inventory_note text NOT NULL DEFAULT '';
CREATE TABLE events (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), seq bigserial UNIQUE,
  type text NOT NULL, subject_kind text NOT NULL, subject_key text NOT NULL,
  at timestamptz NOT NULL DEFAULT now(), data jsonb NOT NULL DEFAULT '{}',
  fanned_out boolean NOT NULL DEFAULT false);
CREATE INDEX events_new ON events (seq) WHERE NOT fanned_out;
CREATE TABLE event_deliveries (
  event_id uuid NOT NULL REFERENCES events(id) ON DELETE CASCADE, sink text NOT NULL,
  state text NOT NULL DEFAULT 'PENDING' CHECK (state IN ('PENDING','DELIVERED','DEAD')),
  attempts int NOT NULL DEFAULT 0, next_at timestamptz NOT NULL DEFAULT now(),
  last_error text NOT NULL DEFAULT '', PRIMARY KEY (event_id, sink));
CREATE INDEX event_deliveries_due ON event_deliveries (next_at) WHERE state = 'PENDING';
CREATE TABLE sync_status (
  kind text NOT NULL CHECK (kind IN ('inventory','catalog')), name text NOT NULL,
  revision text NOT NULL DEFAULT '', error text NOT NULL DEFAULT '', errors jsonb NOT NULL DEFAULT '{}',
  last_attempt_at timestamptz, last_success_at timestamptz, PRIMARY KEY (kind, name));
-- plus one AFTER trigger function per table (operations INSERT/UPDATE OF state,
-- clusters UPDATE OF state/inventory_missing, instances UPDATE OF health,
-- argocd_instances UPDATE OF delete_breaker_tripped_at, orphans INSERT) that
-- INSERTs into events with the D12 type and a D13 data object built with
-- jsonb_build_object from named columns only (never params, values or config).
```

- [ ] **Step 1: Write failing store tests:** `TestEventTriggers` (one subtest per D12 trigger type: make the row change through the store, assert exactly one event of that type with the expected `subject` and `data` keys, and that `data` has no `params`/`values` key); `TestNoEventWithoutStateChange` (an update that keeps `state`/`health` writes none); `TestOrphanUpsertEventsOnlyNew` (a second `ReplaceOrphans` with the same app writes no new `orphan.found`); `TestFanOutNoSkipOnLateCommit` (tx A inserts an event and stays open, tx B inserts and commits, `FanOut` runs, A commits, `FanOut` runs again: both events have one delivery each); `TestFanOutFiltersByPrefix`; `TestDeliveryLifecycle` (due → failed with `next_at` → not due before it → delivered; dead stops being due); `TestPurgeKeepsPending`; `TestClusterInventoryColumns` (upsert writes `inventory_source` on conflict; `SetClusterInventoryData` bumps `rv` only on change).
- [ ] **Step 2:** Run with `RUNTIME_MANAGER_TEST_DATABASE_URL` set. Expected: FAIL (no tables).
- [ ] **Step 3:** Write the migration, triggers and store code.
- [ ] **Step 4:** Run `go test ./internal/store/...` — Expected: PASS, no skips. Run the whole suite — Expected: PASS (existing tests unaffected by triggers).
- [ ] **Step 5:** Update the spec text; commit `feat: add the event outbox, inventory columns and sync status`.

### Task 3: EventSink, webhook adapter and delivery loop

**Files:** `pkg/adapter/adapter.go`; create `pkg/adapter/events/webhook/`, `pkg/adapter/conformance/events.go`, `internal/events/`; change `internal/config`, `internal/reconcile/manager.go`, `internal/metrics`, `pkg/server/{options,server}.go`, README "Events".

**Interfaces:**
- Consumes: Task 2 store events API; M3 `approval/http.Sign(secret []byte, t time.Time, body []byte) (ts, sig string)` (move it to an internal `pkg/adapter/internal/hmacsig` if a cycle appears).
- Produces:
  - `adapter.Event{ID, Type string; Time time.Time; Subject EventSubject; Data json.RawMessage}`, `adapter.EventSubject{Kind, Key string}`; `adapter.EventSink interface{ Name() string; Send(ctx context.Context, e Event) error }`.
  - `webhook.New(webhook.Options{Name, URL string; Secret []byte; Client *http.Client}) (*Sink, error)`.
  - `conformance.EventSink(t, newSink func(t *testing.T) (adapter.EventSink, Receiver))`, `type Receiver interface{ Received() []adapter.Event; FailNext(n int) }`.
  - `events.Deliverer{Store; Sinks map[string]adapter.EventSink; Filters []store.SinkFilter; Now func() time.Time; Metrics}`; `(*Deliverer).Pass(ctx) error` (fan out, send due deliveries with at most 4 in flight per sink, mark, purge hourly).
  - `server.WithEventSink(s adapter.EventSink) Option`; config `events.sinks`, `events.interval` (default 5 s).

- [ ] **Step 1: Conformance + webhook tests first.** `conformance.EventSink` subtests: `delivers` (event arrives with same id, type, subject, data), `failure is an error` (`FailNext(1)` → `Send` returns error), `cancelled context`. Webhook test runs the suite against an `httptest` receiver that verifies the D15 signature, plus `TestWebhookSignature` (headers present, HMAC matches, body is the D13 JSON) and `TestWebhookErrorHasNoBody` (a 500 answer whose body contains `SECRET` gives an error string without it).
- [ ] **Step 2:** Run — Expected: FAIL. Implement `EventSink`, `webhook`, the suite. Run — Expected: PASS.
- [ ] **Step 3: Deliverer tests** (Postgres + fake sinks): `TestFailingSinkDoesNotBlockOthers` (sink A always errors, sink B fine; 20 events; B gets 20 within 2 passes; A's deliveries have growing `next_at`; with the clock moved 24 h, A's are `DEAD` and the dead counter is 20), `TestBackoffCapsAtOneHour`, `TestRemovedSinkDeliveriesDropped`, `TestSinkAddedLaterGetsOnlyNew`.
- [ ] **Step 4:** Implement `internal/events`, the leader loop (`Manager.lead` starts it next to `pollApprovals`; also wakes on the existing NOTIFY so new events go out within a second), config, metrics, wiring. Run the full suite — Expected: PASS.
- [ ] **Step 5:** README "Events" section (types, body, headers, retries, how to verify a signature). Commit `feat: send signed webhook events from an outbox`.

### Task 4: ClusterInventory interface and the http inventory

**Files:** `pkg/adapter/adapter.go`; create `pkg/adapter/inventory/http/`, `pkg/adapter/conformance/inventory.go`; change `internal/config`, `pkg/server/options.go`.

**Interfaces:**
- Produces: `adapter.InventoryCluster{Name, Env, Provider string; Labels map[string]string; Endpoint Endpoint}`; `adapter.ClusterInventory interface{ Name() string; Get(ctx, name string) (InventoryCluster, error); List(ctx) ([]InventoryCluster, error) }`; `adapter.ErrNotFound`; `invhttp.New(Options{Name, URL, Token string; Client *http.Client}) (*Inventory, error)`; `conformance.ClusterInventory(t, newInv func(t *testing.T, seed []adapter.InventoryCluster) adapter.ClusterInventory)`; `server.WithClusterInventory`; config `inventories`.

- [ ] **Step 1: Failing tests.** Suite subtests: `get` (each seeded cluster comes back equal), `not found` (`errors.Is(err, adapter.ErrNotFound)`), `list` (all seeded, any order), `empty list` (seed nil → empty, no error), `cancelled context`. `http` tests: the suite against an `httptest` server implementing D6; `TestHTTPInventorySendsToken`; `TestHTTPInventoryBadJSONIsError`; `TestHTTPInventoryErrorHasNoBody`. Config tests: unknown `type`, duplicate or reserved name, missing `token_env` variable all fail at load.
- [ ] **Step 2:** Run — FAIL. Implement. Run — PASS. Commit `feat: add the ClusterInventory interface and the http inventory`.

### Task 5: Onboard from an inventory and re-read it

**Files:** create `internal/inventory/`; change `internal/onboard/onboard.go`, `internal/api/{clusters.go,routes.go}`, `internal/reconcile/manager.go`, `pkg/server/server.go`, `api/openapi.yaml`, README "Inventories".

**Interfaces:**
- Consumes: Task 4 interface; Task 2 `SetClusterInventoryData`, `SetInventoryFlags`, sync status.
- Produces: `onboard.Request.Inventory string` (`json:"inventory"`); `inventory.Service{Store; Inventories map[string]adapter.ClusterInventory; Now}`; `(*Service).Lookup(ctx, inv, name string) (adapter.InventoryCluster, error)`; `(*Service).Resync(ctx, inv string) error`; route `GET /v1/inventories` (`listInventories`, read).

- [ ] **Step 1: Failing API and service tests:** `TestOnboardFromInventory` (fields come from the inventory; `inventory` shown in the cluster JSON), `TestOnboardInventoryWithFieldsIs400` (each of env, provider, labels, endpoint), `TestOnboardUnknownInventoryIs422`, `TestOnboardClusterNotInInventoryIs422`, `TestOnboardInventoryDownIs502` (and no cluster row), `TestResyncUpdatesLabels` (label change → `rv` bump, audit actor `inventory:<name>`, workers notified), `TestResyncEndpointOnlyNotes` (endpoint unchanged, `inventory_note` set), `TestResyncMissingFlag` (absent → flag + one `cluster.inventory_missing` event; back → flag cleared), `TestInventoryErrorOrEmptyChangesNothing` (Review Focus 3), `TestResyncIgnoresOtherSources` (builtin clusters untouched), `TestListInventories`.
- [ ] **Step 2:** Run — FAIL. Implement the lookup in `onboard()` before step 0, the re-read loop on the leader (per inventory, its interval, first run at leader start), the route and openapi. Run — PASS, full suite PASS.
- [ ] **Step 3:** README "Inventories" (D3–D6 protocol). Commit `feat: onboard clusters from an inventory and keep their labels current`.

### Task 6: The http access provider

**Files:** create `pkg/adapter/access/http/`; change `internal/config`, `pkg/server/server.go`, `internal/onboard` (provider name must exist: today's check), README "Access providers", openapi `x-` protocol doc.

**Interfaces:**
- Consumes: `adapter.ClusterAccessProvider`, Task 1 `conformance.ClusterAccessProvider`.
- Produces: `accesshttp.New(Options{Name, URL, Token string; Client *http.Client}) (*Provider, error)`; config `access_providers`.

- [ ] **Step 1: Failing tests:** the conformance suite against an `httptest` server; `TestAccessHTTPBodyHasNoSecrets` (request body has `access_config` but no `BootstrapKubeconfig`, no auth material); `TestAccessHTTPNotFound`; `TestAccessHTTPBadBase64IsError`; `TestAccessHTTPErrorHasNoBody`; an onboard test with `access.provider: <http name>` and `serviceaccount-token` that gets its bootstrap kubeconfig from the server and stores nothing of it (no `credentials` row, no audit value).
- [ ] **Step 2:** Run — FAIL. Implement, wire as a built-in named by config. Run — PASS. Commit `feat: add the http cluster access provider`.

### Task 7: Shared catalog validation and API ownership

**Files:** create `internal/catalog/validate.go`; change `internal/api/catalog.go`, catalog API tests, openapi (409 on catalog writes).

**Interfaces:**
- Produces: `catalog.CheckAddon(a store.Addon) error`, `catalog.CheckVersion(v store.AddonVersion) error`, `catalog.CheckOverlay(o store.Overlay) error` — the same rules and messages as today's handlers (`*catalog.Invalid{Title, Detail string}` so handlers keep their 422 titles); `catalog.ErrOwned` via `catalog.CheckOwner(a store.Addon) error`.

- [ ] **Step 1: Failing tests:** `TestCatalogWriteToGitAddonIs409` (table over PATCH/DELETE addon, POST/PATCH/DELETE version, POST/PATCH/DELETE overlay; body names the source), `TestCheckFunctionsMatchAPI` (each invalid case of today's API tests also fails the pure function with the same detail).
- [ ] **Step 2:** Run — FAIL. Move the checks, add the owner check inside each write transaction (after `lockRV`). Run — PASS, existing catalog tests unchanged. Commit `refactor: share catalog validation and refuse API writes to source-owned addons`.

### Task 8: CatalogSource interface and the git source

**Files:** `pkg/adapter/adapter.go`; create `pkg/adapter/catalog/git/`, `pkg/adapter/conformance/catalog.go`; change `go.mod`, `internal/config`, `pkg/server/options.go`.

**Interfaces:**
- Produces: `adapter.CatalogFile{Path string; Data []byte}`, `adapter.CatalogSnapshot{Revision string; Files []CatalogFile}`; `adapter.CatalogSource interface{ Name() string; Fetch(ctx context.Context, since string) (snap CatalogSnapshot, changed bool, err error) }` (`changed == false` when the revision equals `since`; then `Files` is nil); `git.New(Options{Name, URL, Branch, Path, Token string}) (*Source, error)`; `conformance.CatalogSource(t, newSource func(t *testing.T) (adapter.CatalogSource, Publisher))`, `type Publisher interface{ Publish(files map[string]string) (revision string) }`; `server.WithCatalogSource`; config `catalog_sources`.

- [ ] **Step 1: Failing tests.** Suite subtests: `first fetch` (all published files, paths relative to the source path, revision non-empty), `unchanged` (fetch with that revision → `changed == false`), `new publish` (new revision, deleted file gone), `cancelled context`. Git tests run the suite with a `Publisher` that commits to a temp repo through go-git and a `file://` URL; `TestGitPathPrefix` (files outside `path` not returned); `TestGitBranch`; `TestGitRejectsSSHURL`; `TestGitTokenNotInError` (an `https` URL to an `httptest` server answering 401 with the token: the error text has no token).
- [ ] **Step 2:** Run — FAIL. Implement with go-git (in-memory storer kept between fetches; first fetch clones, later fetches `Fetch` and reset). If go-git's `file://` transport needs the `git` binary, note it in the README: `file://` is for tests and local use; the image needs `https`. Run — PASS. Commit `feat: add the CatalogSource interface and the git source`.

### Task 9: Catalog sync core, trigger and status

**Files:** create `internal/catalog/{snapshot.go,apply.go,sync.go}`; change `internal/store/catalog.go` (upserts, mark missing, delete overlays by source), `internal/reconcile/manager.go`, `internal/api/{routes.go,catalog_sources.go}`, `pkg/server/server.go`, openapi, README "Git catalog".

**Interfaces:**
- Consumes: Task 7 checks, Task 8 interface, Task 2 `Tx.Event`, sync status.
- Produces: `catalog.Parse(snap adapter.CatalogSnapshot) (map[string]AddonFiles, map[string]error)`; `catalog.Apply(ctx, st *store.Store, source string, parsed map[string]AddonFiles, rev string) (Result, error)`, `Result{Changed []string; Errors map[string]string}`; `catalog.Syncer{Store; Sources map[string]adapter.CatalogSource; Now}` with `(*Syncer).Sync(ctx, name string) error`; routes `GET /v1/catalog-sources` (`listCatalogSources`, read) and `POST /v1/catalog-sources/{s}:sync` (`syncCatalogSource`, `ActionAnonymous`).

- [ ] **Step 1: Failing parse tests** (pure): every D8 error (bad YAML, unknown field, unknown file, name mismatch, `status: missing`, two defaults, invalid per Task 7) is an error of that addon only; files outside `addons/` ignored.
- [ ] **Step 2: Failing apply/sync tests** (Postgres): `TestSyncCreatesAddon`, `TestSyncBrokenAddonKeepsLastGood` (Review Focus 1), `TestVersionGoneKeepsRunningInstance` (Review Focus 2: also no instance or Operation row changes and `Desired` still renders), `TestVersionBackFromMissing`, `TestOverlayGoneDeleted`, `TestAddonGoneAllMissing`, `TestSkipAddonOwnedElsewhere`, `TestDefaultMovesBetweenVersions` (no unique-index error), `TestSyncAuditAndEvent` (one audit row + one `catalog.synced` when rows changed; none when unchanged), `TestSyncFailedEventOnlyOnChange`, `TestFetchErrorChangesNothing`, `TestSyncCoalesces` (5 triggers within 10 s → 1 fetch), `TestSyncRouteAnonymous` (`202` without a token; `404` unknown; body ignored), `TestListCatalogSources`.
- [ ] **Step 3:** Run — FAIL. Implement parse, apply (one transaction per addon), syncer, the leader loop (per source: interval ticker + `catalog-sync:<name>` notifications, 10 s minimum gap), routes, openapi. Run — PASS, full suite PASS.
- [ ] **Step 4:** README "Git catalog" (layout, ownership, missing rule, webhook URL). Commit `feat: sync the catalog from git`.

### Task 10: e2e

**Files:** `test/e2e/e2e_test.go` (new subtests), `test/e2e/testdata/catalog/` (seed files), a test-side helper for the inventory, access and webhook servers (in the test process, on `127.0.0.1`), the runtime-manager config written by the test.

- [ ] **Step 1:** Add subtests, after the M3 ones and before offboarding:
  - `TestE2EGitCatalog`: a `file://` repo with `podinfo` `CHART_OLD` (default); `:sync`; install on target 1; commit `CHART_NEW` as default and an overlay value; `:sync`; `PUT` the instance to `CHART_NEW`; the Application on ArgoCD shows `CHART_NEW` and the overlay value. Then delete `CHART_OLD` from git: it becomes `missing`, nothing is uninstalled.
  - `TestE2EInventoryOnboard`: the `http` inventory serves target 2 with labels; offboard target 2 (`orphan`), onboard it again with `inventory`; change a label in the test server; trigger resync (short `interval` in the e2e config); the cluster shows the new label.
  - `TestE2EAccessHTTP`: onboard with `access.provider` set to the `http` provider serving target 1's admin kubeconfig and `serviceaccount-token`; the onboard succeeds and no `credentials` row holds the kubeconfig.
  - `TestE2EWebhookEvents`: the receiver collects events; after the subtests above it has `operation.running` and `operation.succeeded` for the git install, `cluster.onboarded`, and `catalog.synced`; every signature verifies.
- [ ] **Step 2:** `make e2e` — Expected: every M1–M4a subtest PASS, none skipped. Report any real-ArgoCD mismatch with evidence; never paper over it in the test.
- [ ] **Step 3:** Commit `test: e2e for the git catalog, inventory, http access and webhook events`.

## Not in M4a

- OIDC, `session` and CSRF (M4b).
- SSH for git; moving an addon from the API to git; a `GET /v1/events` API; replay of dead events.
- Gating catalog changes.
