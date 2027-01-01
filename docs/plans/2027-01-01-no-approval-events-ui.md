# Remove approval and add event webhooks in the UI: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A change starts as soon as it is confirmed, and an admin manages event webhooks in the UI with no restart.

**Architecture:** The approval package, its adapter and every gated path go. Operation kinds move to `internal/store`. Event sinks get a table and the same API shape as inventories. The deliverer asks `internal/eventsink.Service` for the sinks at the start of each pass, and the fan-out reads the rows in its own transaction.

**Tech Stack:** Go 1.26, PostgreSQL 17 (pgx), React 19, TanStack Query, openapi-fetch, vitest with msw, kind for the end-to-end tests.

**Spec:** `docs/design/2027-01-01-no-approval-events-ui.md`

## Global Constraints

- No compatibility code for `approval`, `approval_ref`, `WAITING_APPROVAL` or `CANCELLED`. The columns `approval_ref`, `gate` and `gate_ref` of `operations` and the state check stay in the database for 0.8.0.
- Version 0.8.0 starts and works on the schema of migration 0014.
- A webhook secret has at least 16 characters. It is never in a log, an error, an answer, an audit row, an event or a trace.
- A new URL keeps the secret. An empty `types` means every event. Each type must be a prefix of a known type.
- No event is lost when the sinks cannot be read.
- Prose in docs: easy English, no em dashes. The prose check has 0 fail.

## Review Focus

- The database fails while the leader reads the sinks: no event is marked as given out, and the next pass sends it.
- A webhook is deleted while a pass sends to it: no delivery row stays, and the pass ends with no error.
- A webhook is deleted and made again with the same name and another URL: it gets none of the old events.
- Two sinks, one with a secret that cannot be read: the other one gets its events on time.
- The config has a sink with the name of a stored one: the config one is used, and the UI shows the stored one as hidden.

---

### Task 1: Remove approval from the server

**Files:** delete `internal/approval`, `pkg/adapter/approval`, `pkg/adapter/conformance/approval.go`, `pkg/server/approval*.go`, `internal/adaptercheck/approval.go`, `internal/clusterops/gated.go`, `api/adapters/approval.yaml`, `internal/api/{gated,gated_cluster,approval_endpoints}_test.go`. Change `internal/{api,instances,namespaces,clusterops,reconcile,onboard,store,config,adaptercheck,adaptercontract}`, `pkg/{adapter,server}`, `cmd/runtime-manager`, `api/openapi.yaml`.

**Produces:**
- `store.Kind{Install,Update,Uninstall,Adopt,Offboard,UpdateEndpoint}`
- `namespaces.Service.Delete(...) error`
- `clusterops.Service.EndEndpoint(ctx, op) error`: ends an endpoint change that a stopped server left `RUNNING`

- [ ] **Step 1:** Tests: the config key `approval` is refused as unknown; the 2 routes answer `404`; `approval_ref` in an instance write is refused as unknown; each write of section 4 of the spec has its one status and body; an endpoint change left `RUNNING` ends `FAILED` with the text to send it again. Run: FAIL.
- [ ] **Step 2:** Write the code. `go vet ./...` and all Go tests: PASS. Commit.

### Task 2: Migration and store for event sinks

**Files:** `internal/store/migrations/0014_event_sinks.sql`, `internal/store/event_sinks.go`, `internal/store/events.go`, and their tests

**Produces:**
- `store.EventSink{Name, URL, Types, SecretRef, RV, CreatedAt, UpdatedAt}`, with `CreateEventSink`, `UpdateEventSink(s, rv)`, `DeleteEventSink(name, rv)` on `*Tx`, and `GetEventSink`, `ListEventSinks` on `*Store`
- `(*Store).FanOut(ctx, config []SinkFilter) (int, error)`: reads the stored sinks in each of its transactions with `FOR SHARE`. A config name wins.
- `(*Store).DropUnknownDeliveries(ctx, config []string) error`
- `(*Store).SinkStats(ctx) (map[string]SinkStat, error)` with `SinkStat{Pending, Dead int; LastError string; LastDelivered *time.Time}`

- [ ] **Step 1:** Tests: the migration ends a waiting and a cancelled Operation with their texts and writes no event; create, update and delete with a wrong `rv`; a delete removes the delivery rows; the fan-out uses config and stored sinks; the stats. Run: FAIL.
- [ ] **Step 2:** Write the code. `go test ./internal/store`: PASS. Commit.

### Task 3: Sinks in the leader

**Files:** `internal/eventsink/service.go`, `internal/events/deliverer.go`, `pkg/server/{events,server}.go`, `internal/config/config.go`

**Produces:**
- `eventsink.Service{Store, Config map[string]Configured, Creds, Log}` with `InConfig(name) bool`, `Sinks(ctx) (map[string]adapter.EventSink, error)`, `Statuses(ctx) ([]Status, error)`, `StatusOf(row, stat) Status`, `Test(ctx, Spec) (TestResult, error)`
- `eventsink.Types []string`, every event type, and `eventsink.CheckTypes([]string) error`
- `events.Deliverer.Sinks` is an interface with the method `Sinks(ctx)`

- [ ] **Step 1:** Tests: each line of the Review Focus; a type that matches nothing stops the config and names it. Run: FAIL.
- [ ] **Step 2:** Write the code. `go test ./internal/eventsink ./internal/events ./pkg/server ./internal/config`: PASS. Commit.

### Task 4: API

**Files:** `internal/api/event_sinks.go`, `internal/api/{routes,handlers}.go`, `api/openapi.yaml`, `api/adapters/events.yaml` (3.0.0)

- [ ] **Step 1:** Tests: create, read, change, delete and test; `If-Match`; `409` for a config name; a short secret; a wrong type; a new URL keeps the secret; the marker secret is in no answer, log or audit row; the fourth test at the same time gets `429`. Run: FAIL.
- [ ] **Step 2:** Write the code. `go test ./internal/api`: PASS. Commit.

### Task 5: UI

**Files:** `web/src/pages/admin/events.tsx`, `web/src/pages/admin/event-sink-dialog.tsx`, `web/src/routes.tsx`, `web/src/components/{sidebar,status-badge}.tsx`, `web/src/pages/{operation,overview,install,cluster,cluster-login,namespace-dialogs}.tsx`

- [ ] **Step 1:** Tests: the dialogs, **Make one**, the type choices, a failing webhook, a config one; no Cancel button and no waiting text. Run: FAIL.
- [ ] **Step 2:** Write the code. `npm run lint`, `npm run test`, `npm run build`: PASS. Commit.

### Task 6: Chart, docs and end-to-end tests

**Files:** `charts/runtime-manager/**`, `docs/**`, `README.md`, `test/e2e/**`, `web/e2e/**`

- [ ] **Step 1:** Remove approval from the chart comments, the docs and the end-to-end tests. Rewrite `docs/concepts/events.md` for the UI. Add `docs/upgrading.md` `## Unreleased`. Add an end-to-end test that makes a webhook through the API and checks the signature of an event.
- [ ] **Step 2:** `make chart-test`, `go vet -tags e2e ./...`, the prose check and the link check: PASS. Commit.
