# M3 safety, approval and migration: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** changes that wait for a human before they reach ArgoCD, a way to cancel them, guards against mass deletes, a report of Applications nobody owns, and a path to take over addons that another tool installed (`:import`, then `:adopt`).

**Architecture:** a new outbound adapter interface, `ApprovalGate`, with `none` and `http`, chosen per Operation by config rules. A gated write does not touch its row: the change waits in the Operation's `params` in `WAITING_APPROVAL`. A new package, `internal/approval`, asks the gate, polls it, takes signed callbacks and, on approval, hands the Operation back to the service that owns its kind, which checks the change again and writes it. The reconciler gets a delete breaker, an hourly orphan scan and an adopt step that compares live objects with the chart before it turns auto-sync on.

**Tech stack:** as M2 (Go 1.26, `pgx/v5`, `client-go`, kin-openapi in tests). New ArgoCD API calls: `GET /api/v1/applications/{name}/managed-resources` and `status.conditions`.

**Spec:** [docs/design/2026-12-08-runtime-manager-design.md](../design/2026-12-08-runtime-manager-design.md) §6, §8, §9 (install or update, approval, offboard, endpoint, import and adopt), §11 `ApprovalGate`, §13 delete guards, §14 metrics. Roadmap: [2026-12-09-v1-roadmap.md](2026-12-09-v1-roadmap.md). M2 plan: [2026-12-10-m2-cluster-lifecycle.md](2026-12-10-m2-cluster-lifecycle.md).

## Global Constraints

All M1 and M2 Global Constraints still apply. In addition:

- **No platform names.** No employer, product, cloud, cluster or company name appears in code, comments, docs, tests, fixtures or commit messages. Platform-specific behaviour belongs in a private adapter. Before every commit, `git diff --cached` is scanned for internal names and must show none.
- Migrations are append-only: M3 adds `0003_safety.sql` and never edits `0001` or `0002`.
- Every new endpoint goes into `api/openapi.yaml` and `internal/api/routes.go`. `TestEveryOperationHasAction` keeps passing, and every API test validates its response against the spec.
- **An unapproved change never reaches ArgoCD.** While an Operation is `WAITING_APPROVAL`, the instance, namespace or cluster row it would change stays exactly as it was (same `rv`, same `generation`). No reconciler path may read the waiting change.
- **Exactly one decision per Operation.** Approve, reject, `:cancel` and supersede all move the Operation out of `WAITING_APPROVAL` with a conditional update (`WHERE state = 'WAITING_APPROVAL'`). The loser of a race gets `409` and changes nothing.
- Login material is still never stored. A gated endpoint change runs later from `params`, so it must carry no `material` and no `access.kubeconfig` (`422` "a gated endpoint change needs a login built from refs").
- An Application is deleted only by an uninstall or an offboard Operation (M1). M3 adds no other delete path; a failed adopt leaves its Application in place with auto-sync off.
- Onboarding is never gated, including the `install_selector` installs it queues.
- The e2e uses the same pinned kind, ArgoCD (v3.6.6) and chart versions as M2, and the same RBAC policy. The ArgoCD token needs nothing new: `applications, get` covers `managed-resources`.

| ArgoCD fact | Effect here |
|---|---|
| `GET /api/v1/applications/{name}/managed-resources` returns `{items: [{group, kind, namespace, name, normalizedLiveState, predictedLiveState, targetState, liveState, modified}]}`; the states are JSON strings; a missing live object has `liveState` `"null"` | Adopt compares `normalizedLiveState` with `predictedLiveState` per item, after removing tracking metadata |
| `status.conditions[]` has `{type, message}`; a resource that another Application tracks gives `SharedResourceWarning` | Adopt stops on it |
| An Application with `syncPolicy.automated` absent never syncs by itself | Adopt creates it that way, then upserts it with the driver's sync policy |
| ArgoCD v3 tracks resources with the annotation `argocd.argoproj.io/tracking-id` (`<app>:<group>/<kind>:<ns>/<name>`); older setups use the label `app.kubernetes.io/instance` | Both are tracking metadata. A new Application name changes the annotation on every object, which is not a real diff |

## Design decisions this plan makes

The user settled these in the M3 grilling (2026-12-10). Each is a ruling; change it here before Task 1 if needed.

| # | Decision | Why |
|---|---|---|
| D1 | A gated write leaves its row as it is. The request (`PutRequest`, delete, adopt, namespace delete, offboard mode, endpoint `{from,to}`) and the row `rv` it saw go into `operations.params`. On approval the owning service runs the same checks again on today's catalog and, if they pass, writes the row and moves the Operation to `RUNNING` in one transaction. If the checks fail, the Operation ends `FAILED` with the check's message. Reject and `:cancel` only end the Operation. That is the spec's "restore of the previous generation": the row never moved. Spec §9 text is updated to say so. | The reconciler applies and drift-corrects from the row. A row that held an unapproved change would reach ArgoCD through any of those paths. |
| D2 | Policy rules live in the config file: `approval.gates` (named) and `approval.rules` (ordered, first match wins). A rule matches on `kinds`, cluster `env`, `cluster_selector` (labels, all must match), `addons`, `categories`; an empty list matches all. No match means gate `none`. A rule naming an unknown gate fails at start. | Same shape as the other adapter sections; reviewed like code. |
| D3 | `http` gate: `POST <url>` with `{operation_id, kind, cluster, instance, actor, approval_ref, summary, callback_url}` returns `{ref}`. `GET <url>/<ref>` returns `{state: pending\|approved\|rejected, message}`. The callback `POST /v1/operations/{id}:approval-callback` has body `{ref, state, message}` and headers `X-Approval-Timestamp` (Unix seconds) and `X-Approval-Signature: sha256=<hex HMAC-SHA256 of "<timestamp>.<body>">`. The secret comes from the env var named in the gate config. A timestamp more than 5 minutes off is refused. The callback route needs no bearer token; the signature is its authentication. | Same signing scheme the M4 webhook sink will use. |
| D4 | The gate request is sent right after the write commits (10 s timeout, best effort). The poller, which runs on the reconciler leader every `approval.poll_interval` (default 2 m), sends it again for any waiting Operation with no `gate_ref`, and asks `Status` for the rest. A gate that is down leaves the Operation waiting. | The ticket exists in seconds; a gate outage loses nothing. |
| D5 | A caller's `approval_ref` is passed to the gate in the request; with `none` it is only stored. | A caller can point at a change ticket that exists already. |
| D6 | `:cancel` works only on `WAITING_APPROVAL` (`409` otherwise, "only a waiting Operation can be cancelled; to undo a running change, PUT the older version"). It needs the role of the original write: `write-instance` for instance kinds and `namespace-delete`, `admin` for `offboard` and `update-endpoint`. It ends `CANCELLED`. A reject ends `FAILED` with "rejected by <gate>: <message>". | Spec §9 approval; a running change is undone by a new write. |
| D7 | New column `operations.started_at`, set when the Operation becomes `RUNNING`. The Operation timeout counts from it. A waiting Operation never expires in v1. | Time spent waiting for a human is not the addon's fault. |
| D8 | Delete breaker: only cascade deletes count. Per ArgoCD instance, over a sliding 60 s window, in leader memory. The 11th cascade delete is not sent: the breaker trips, the trip is stored on the `argocd_instances` row (survives a leader change), `runtime_manager_delete_breaker_tripped{argocd}` goes to 1, an error is logged, and every Operation waiting on a cascade delete shows "delete breaker tripped on ArgoCD instance <i>; an admin must reset it". Upserts and non-cascade deletes go on. Only `POST /v1/argocd-instances/{i}:reset-delete-breaker` (admin) clears it. The limit is `reconcile.max_cascade_deletes_per_minute` (default 10). | Spec §13 "stops and alerts". Non-cascade deletes leave every object on the cluster. |
| D9 | Orphan scan: every `reconcile.orphan_scan_interval` (default 1 h), per READY cluster, list project `addons-<cluster>`. An Application that no instance row and no `<cluster>-namespaces` owns is an orphan. The cluster's orphan rows are replaced by the result. Reported in a new `orphans` table, `runtime_manager_orphan_applications{argocd}` and `GET /v1/orphans?cluster=&argocd_instance=` (read). Nothing is deleted. | Spec §13 and §14. |
| D10 | `:import` (admin): body `{addon, version, namespace, release_name?, values?}`. The addon must exist; the version is any non-empty string; `release_name` defaults to the instance name. It writes an `IMPORTED`, `desired=true` row with no Operation and no Application. Allowed when the row is absent (`201`), `IMPORTED` (`200`, `If-Match` required), or `MANAGED` but fully uninstalled (`desired=false` and `observed_generation == generation`; becomes `IMPORTED`, `200`, `If-Match` required). Any other `MANAGED` row is `409` "instance is managed; uninstall it first". | Covers the M2 path "offboard orphan, onboard elsewhere, adopt": those rows are `DISABLED` and `MANAGED`. |
| D11 | `:adopt` (operator, `If-Match`) runs the `PUT` checks on the imported spec (catalog version not `missing`, Kubernetes range, `depends_on`, schema, free-form rule) except the `IMPORTED` refusal, bumps `generation` and creates an `adopt` Operation (gate applies). The reconciler then: (1) builds the Application from the row with the stored `release_name` and `syncPolicy.automated` absent and creates or upserts it; (2) waits until `status.sync.comparedTo.source` equals the desired source and `status.sync.status` is `Synced` or `OutOfSync`; (3) stops on a `SharedResourceWarning` condition; (4) if `OutOfSync`, reads `managed-resources` and compares each item's `normalizedLiveState` with `predictedLiveState` after removing tracking metadata; (5) clean: upserts the normal Application (auto-sync on), sets `MANAGED`, Operation `SUCCEEDED` "adopted"; any diff: Operation `FAILED` "adopt stopped: <up to 5 `kind/ns/name: path`>", row stays `IMPORTED`, Application stays with auto-sync off. Fix by `:import` with corrected values, then `:adopt` again. | Spec §9 "stops on SharedResourceWarning or any diff beyond tracking metadata". |
| D12 | New column `instances.release_name` (default `''`). The driver uses it as `helm.releaseName` when it is not empty, else the instance name. An adopted instance keeps it forever. | Adopt must keep the old release name, or Helm sees a new release. |
| D13 | Gated offboard keeps the cluster `READY` while it waits; on approval the M2 offboard transaction runs (cluster must still be `READY`, else `FAILED`). Gated endpoint change validates everything that needs no network at request time, returns `202`; on approval it becomes `RUNNING` and the reconciler worker runs the M2 steps from Login on, under the cluster lock (busy: next pass). Gated namespace delete creates a `namespace-delete` Operation; on approval it sets `desired=false` and ends `SUCCEEDED`. Ungated namespace delete stays as today (`204`, no Operation). | Spec §9 approval covers these kinds. |
| D14 | Onboarding's `install_selector` installs call `Instances.Put` with `PutOptions{NoGate: true}`. | Spec: onboarding is never gated. |
| D15 | A gated write answers `202` with `{instance?, operation}` (instance: the current row, unchanged, or absent for a new install). Ungated writes keep their M1/M2 codes. | A caller can tell from the code that nothing changed yet. |

## Review Focus

1. **Callback and poll decide at the same moment.** Expected: one decision wins; the row is written at most once; the other path gets `409` or sees a finished Operation and does nothing. Test: Task 3 `TestApproveRaceOneWinner`.
2. **The catalog changes while a change waits.** Expected: the version is `blocked` before approval; on approval the Operation ends `FAILED` with the check's message and the row is untouched. Test: Task 4 `TestApprovedButVersionBlockedFails`.
3. **A late approval for a superseded Operation.** Expected: a newer `PUT` supersedes the waiting one; a callback for the old one gets `409`; nothing from the old request is applied. Test: Task 6 `TestCallbackOnSupersededIs409`.
4. **Adopt before ArgoCD has compared.** Expected: an empty or stale `status.sync` is "waiting", never "clean"; auto-sync stays off. Test: Task 10 `TestAdoptWaitsForComparison`.
5. **The breaker trips in the middle of an uninstall-mode offboard.** Expected: deletes stop at 10, the offboard Operation shows the breaker message, a leader change keeps the trip, and after the reset the offboard finishes with no Application deleted twice. Test: Task 7 `TestBreakerTripsMidOffboardThenResumes`.

## File structure

```
internal/store/migrations/0003_safety.sql
internal/store/operations.go, orphans.go, argocd_instances.go, instances.go
pkg/adapter/adapter.go                     ApprovalGate, ApprovalRequest, ApprovalDecision, CallbackVerifier
pkg/adapter/approval/none/, http/          built-in gates
pkg/adapter/approval/approvaltest/         shared ApprovalGate test suite
internal/config/config.go                  approval section, reconcile breaker and orphan settings
internal/approval/                         policy, request, poll, callback, cancel, decide
internal/instances/                        gated Put/Delete, Apply, Import, Adopt
internal/clusterops/                       gated offboard and endpoint, Apply, RunEndpoint
internal/namespaces/                       namespace delete (gated) and its applier
internal/reconcile/                        poller, breaker, orphans, adopt, gated endpoint
internal/argocd/, pkg/argocd/, argocdfake  conditions, managed-resources
internal/api/                              cancel, approval-callback, import, adopt, orphans, reset-delete-breaker
pkg/server/                                WithApprovalGate, wiring
test/e2e/                                  gated install, cancel, reject, adopt, orphan
```

---

### Task 1: Migration, store and spec text

**Files:** create `internal/store/migrations/0003_safety.sql`, `internal/store/orphans.go`; change `internal/store/operations.go`, `instances.go`, `argocd_instances.go`, `internal/reconcile/worker.go` (timeout from `StartedAt`), store tests, `api/openapi.yaml`; change spec §9 "Install or update" and "Approval" to state D1, add `GET /v1/orphans` and `POST /v1/argocd-instances/{i}:reset-delete-breaker` to §8, and add "an admin resets the breaker" to §13.

**Interfaces:**
- Produces:
  - `Operation.StartedAt *time.Time` (`json:"started_at"`), `Operation.Gate string` (`json:"gate"`), `Operation.GateRef string` (`json:"gate_ref"`). `CreateOperation` sets `started_at = now()` when the state is `RUNNING`.
  - `Instance.ReleaseName string` (`json:"release_name"`); `PutInstance` writes it on insert and update.
  - `(*Tx).GetOperationForUpdate(id string) (Operation, error)`.
  - `(*Tx).StartWaitingOperation(id string, targetGen int64) (bool, error)`: `WAITING_APPROVAL` → `RUNNING`, sets `target_generation`, `started_at`; false when the state was not `WAITING_APPROVAL`.
  - `(*Tx).FinishWaitingOperation(id, state, msg string) (bool, error)` and `(*Store).FinishWaitingOperation(ctx, id, state, msg string) (bool, error)`: same condition.
  - `(*Store).WaitingOperations(ctx) ([]Operation, error)`; `(*Store).SetOperationGateRef(ctx, id, ref string) error`.
  - `(*Tx).SetInstanceManagementMode(cluster, name, mode string) error` (bumps `rv`).
  - `(*Store).TripDeleteBreaker(ctx, argocd, msg string) error`, `(*Store).ResetDeleteBreaker(ctx, argocd string) (ArgoCDInstance, error)`; `ArgoCDInstance.DeleteBreakerTrippedAt *time.Time`, `DeleteBreakerMessage string`.
  - `(*Store).ReplaceOrphans(ctx, argocd, cluster string, apps []Orphan) error`, `(*Store).ListOrphans(ctx, OrphanFilter{Cluster, ArgoCDInstance}, Page) ([]Orphan, string, error)`, `(*Store).CountOrphans(ctx) (map[string]int, error)`; `Orphan{ArgoCDInstance, Cluster, Project, Name string; FirstSeen, LastSeen time.Time}`.

```sql
ALTER TABLE operations ADD COLUMN started_at timestamptz;
UPDATE operations SET started_at = created_at;
ALTER TABLE operations ADD COLUMN gate text NOT NULL DEFAULT '';
ALTER TABLE operations ADD COLUMN gate_ref text NOT NULL DEFAULT '';
CREATE INDEX operations_waiting ON operations (created_at) WHERE state = 'WAITING_APPROVAL';
ALTER TABLE instances ADD COLUMN release_name text NOT NULL DEFAULT '';
ALTER TABLE argocd_instances ADD COLUMN delete_breaker_tripped_at timestamptz;
ALTER TABLE argocd_instances ADD COLUMN delete_breaker_message text NOT NULL DEFAULT '';
CREATE TABLE orphans (
  argocd_instance text NOT NULL REFERENCES argocd_instances(name) ON DELETE CASCADE,
  cluster text NOT NULL, project text NOT NULL, name text NOT NULL,
  first_seen timestamptz NOT NULL DEFAULT now(), last_seen timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (argocd_instance, project, name));
-- An approved Operation must wake the worker even when no row changed (endpoint change).
CREATE TRIGGER operations_started AFTER UPDATE OF state ON operations
  FOR EACH ROW WHEN (OLD.state = 'WAITING_APPROVAL' AND NEW.state = 'RUNNING')
  EXECUTE FUNCTION notify_change();
```
The trigger uses a new function `notify_all()` that sends `pg_notify('runtime_manager', '*')` (all workers wake; approvals are rare). `notify_change()` is left as it is.

- [ ] **Tests:**
```go
TestMigrate0003Idempotent          // Migrate twice; last name "0003_safety.sql"; old operations have started_at = created_at
TestStartWaitingOnce               // WAITING op: StartWaitingOperation → true, RUNNING, started_at set; second call → false
TestFinishWaitingIgnoresRunning    // RUNNING op: FinishWaitingOperation → false, state unchanged
TestWaitingOperationsList
TestReleaseNameRoundTrip
TestBreakerTripAndReset            // trip sets time+message; reset clears and returns the row
TestReplaceOrphansKeepsFirstSeen   // same app seen twice keeps first_seen, moves last_seen; an app gone from the list is removed
TestTimeoutCountsFromStartedAt     // reconcile: op created 20 min ago but started 1 min ago is not timed out
```
- [ ] **Run, see fail. Implement. Run, see pass.** openapi: `Operation` gets `started_at`, `gate`, `gate_ref`; `kind` enum adds `adopt`, `namespace-delete`; `Instance` gets `release_name`; `ArgoCDInstance` gets `delete_breaker_tripped_at`, `delete_breaker_message`.
- [ ] **Commit:** `feat: add approval, breaker, orphan and release name columns`.

### Task 2: ApprovalGate interface, built-in gates, config and policy

**Files:** change `pkg/adapter/adapter.go`, `internal/config/config.go`, `pkg/server/options.go`, `pkg/server/server.go`; create `pkg/adapter/approval/none/`, `pkg/adapter/approval/http/`, `pkg/adapter/approval/approvaltest/approvaltest.go`, `internal/approval/policy.go`, tests; README section "Approval".

**Interfaces:**
- Produces in `pkg/adapter`:
```go
type ApprovalRequest struct {
	OperationID, Kind, Cluster, Instance, Actor, ApprovalRef, Summary, CallbackURL string
}
type ApprovalState string // "pending", "approved", "rejected"
type ApprovalDecision struct{ State ApprovalState; Message string }
type ApprovalGate interface {
	Name() string
	Request(ctx context.Context, r ApprovalRequest) (ref string, err error)
	Status(ctx context.Context, ref string) (ApprovalDecision, error)
}
// CallbackVerifier is optional: a gate that takes callbacks checks them.
type CallbackVerifier interface {
	VerifyCallback(header http.Header, body []byte, now time.Time) (ref string, d ApprovalDecision, err error)
}
```
- `none.New()`: `Request` returns `"none"`, `Status` returns approved. The policy treats gate `none` as "not gated", so it is never asked in practice.
- `http.New(http.Options{Name, URL, Secret []byte, Token string, Client *http.Client})`: D3 protocol; `Token`, when set, is sent as `Authorization: Bearer`. `VerifyCallback` checks D3 headers in constant time and the 5-minute window.
- `approvaltest.Run(t, newGate func(t) (adapter.ApprovalGate, Controller))` where `Controller{Decide(ref string, d ApprovalDecision)}` lets the suite move a ticket; it checks request → pending → approved and → rejected, and `ctx` cancellation.
- Config:
```yaml
approval:
  poll_interval: 2m          # default
  callback_base_url: ""      # used to build callback_url; empty = no callback_url sent
  gates:
    - {name: change-board, type: http, url: https://approvals.example.com/api, secret_env: RM_APPROVAL_SECRET, token_env: RM_APPROVAL_TOKEN}
  rules:
    - {kinds: [install, update, uninstall, adopt], env: [prod], cluster_selector: {tier: critical}, addons: [], categories: [], gate: change-board}
reconcile:
  max_cascade_deletes_per_minute: 10
  orphan_scan_interval: 1h
```
- `server.WithApprovalGate(g adapter.ApprovalGate)` adds or replaces a gate by `Name()` (same `byName` rules as other adapters).
- `approval.Policy` with `func NewPolicy(rules []config.ApprovalRule, gates map[string]adapter.ApprovalGate) (*Policy, error)` and `func (p *Policy) GateFor(s Subject) string` (`""` = not gated); `Subject{Kind string; Cluster store.Cluster; Addon store.Addon /* zero for cluster kinds */}`.

- [ ] **Tests:**
```go
approvaltest.Run for none (trivial controller) and http (against an httptest approval server)
TestHTTPCallbackSignature          // good signature ok; wrong secret, body changed, timestamp 6 min old → error
TestPolicyFirstMatchWins           // 2 matching rules → first gate; no match → ""; empty lists match all
TestPolicySelectorAllLabels        // {tier: critical, zone: a} needs both labels
TestPolicyUnknownGateFailsStart    // NewPolicy error names the gate
TestConfigApprovalDefaults         // poll_interval 2m, max_cascade_deletes_per_minute 10, orphan_scan_interval 1h; unknown key → error
TestWithApprovalGateReplacesBuiltin
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add ApprovalGate with none and http gates`.

### Task 3: Approval service

**Files:** create `internal/approval/service.go`, tests.

**Interfaces:**
- Consumes: Task 1 store calls, Task 2 `Policy` and gates.
- Produces:
```go
// Applier writes an approved change. It runs its own transaction, locks the
// Operation row, and calls tx.StartWaitingOperation (or FinishWaitingOperation
// for kinds that finish at once). A returned *Refused means the change failed
// its checks: the service ends the Operation FAILED with its message.
type Applier func(ctx context.Context, op store.Operation) error
type Refused struct{ Msg string }

type Service struct {
	Store    *store.Store
	Policy   *Policy
	Gates    map[string]adapter.ApprovalGate
	Appliers map[string]Applier // by Operation kind
	Authz    adapter.Authorizer // for Cancel (D6)
	CallbackBase string
	Log      *slog.Logger
	Now      func() time.Time
}
func (s *Service) GateFor(sub Subject) string
func (s *Service) Requested(ctx context.Context, op store.Operation, summary string) // after commit: gate.Request (10 s), SetOperationGateRef; errors are logged only
func (s *Service) Poll(ctx context.Context) error                                     // every waiting op: Request if no ref, else Status; decide
func (s *Service) Callback(ctx context.Context, id string, h http.Header, body []byte) error
func (s *Service) Cancel(ctx context.Context, p adapter.Principal, id string) (store.Operation, error)
func (s *Service) decide(ctx context.Context, op store.Operation, d adapter.ApprovalDecision) error
```
- Errors: `ErrNotWaiting` (`409`), `ErrBadSignature` (`401`), `ErrNotFound` (`404`), `ErrForbidden` (`403`, `Cancel` checks D6 with the `Authorizer`).
- `decide`: approved → `Appliers[op.Kind](ctx, op)`; `*Refused` → `FinishWaitingOperation(FAILED, msg)`; rejected → `FinishWaitingOperation(FAILED, "rejected by <gate>: <msg>")`; pending → nothing. Every decision writes an audit row (`approve`, `reject`, `cancel`, actor `gate:<name>` or the principal) in the same transaction as the state change. A callback whose `ref` is not the Operation's `gate_ref` is `ErrBadSignature`.
- `params` keys written by every gated caller: `{"request": <kind-specific>, "rv": <row rv seen>}`.

- [ ] **Tests** (fake gate with a controllable decision, fake appliers):
```go
TestPollRequestsMissingRef         // waiting op with no gate_ref → Request called, ref stored
TestPollApprovedCallsApplier
TestPollRejectedFails              // FAILED "rejected by g: no"
TestRefusedApplierFails            // applier returns &Refused{"version blocked"} → FAILED with that text
TestCallbackApproves               // signed body → applier ran once
TestCallbackWrongRef401
TestCancelWaiting                  // → CANCELLED, audit "cancel"
TestCancelRunning409
TestCancelNeedsAdminForOffboard    // operator → ErrForbidden
TestApproveRaceOneWinner           // Poll and Callback approve at once (barrier in the applier) → applier commits once; other path sees finished op
TestGateDownKeepsWaiting           // Request/Status errors → still WAITING, logged
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add approval service`.

### Task 4: Gated instance writes

**Files:** change `internal/instances/service.go`, `internal/onboard/autoinstall.go`, `internal/api/instances.go`, `api/openapi.yaml`, tests.

**Interfaces:**
- Consumes: Task 3 `Service.GateFor`, `Requested`, `Applier`, `Refused`.
- Produces:
  - `instances.Service.Approval *approval.Service` (nil = nothing is gated).
  - `type PutOptions struct{ NoGate bool }`; `Put(ctx, p, cluster, name string, req PutRequest, ifMatch *int64, opts PutOptions) (inst store.Instance, op *store.Operation, created bool, err error)`. Gated: `inst` is the current row (zero when none), `created=false`, `op.State == WAITING_APPROVAL`.
  - `Delete` gains the same gating (no options).
  - `func (s *Service) Apply(ctx context.Context, op store.Operation) error`: the Applier for `install`, `update`, `uninstall` (and `adopt`, Task 10).
- Split `Put` and `Delete` so the gated path and `Apply` share one commit function. In a gated write: `check` runs (a bad request is still `4xx` at once), `sameSpec` still returns `200` with no Operation, then one transaction: lock row, `rv` check, `SupersedeRunning` (also supersedes an older waiting Operation), `CreateOperation{State: WAITING_APPROVAL, Gate, Params: {"request": req, "rv": rv}}`, audit `<kind>-requested`. Then `Requested` after commit.
- `Apply`: decode `params`; transaction: `GetOperationForUpdate` (not waiting → return nil), lock row, `rv` differs → `&Refused{"the instance changed while this Operation waited"}`, run `check` again → its error as `&Refused`, commit as an ungated write would, then `StartWaitingOperation(op.ID, newGeneration)` instead of creating an Operation.
- Subject for the policy: kind, the cluster, the addon of the request (uninstall: the row's addon).
- Onboarding auto-installs pass `PutOptions{NoGate: true}`.
- API: gated `PUT`/`DELETE` answer `202 {instance?, operation}`.

- [ ] **Tests** (API harness with a gate rule for addon `gated`):
```go
TestGatedInstallWaits              // 202, op WAITING_APPROVAL; GET instance 404; no Application in the fake after 3 reconciler passes
TestGatedUpdateKeepsRow            // version 1 → PUT version 2: 202; row rv, generation, version unchanged; Application unchanged
TestApproveInstallRuns             // decide(approved) → row written, op RUNNING then SUCCEEDED (fake status Synced/Healthy)
TestApprovedButVersionBlockedFails // version set to blocked while waiting → approve → FAILED, no row
TestGatedUninstall                 // DELETE → 202; row desired=true until approved; then uninstall runs
TestNewerPutSupersedesWaiting      // second PUT → first op SUPERSEDED; second WAITING
TestAutoInstallNotGated            // install_selector addon matching a gate rule installs at onboarding with no wait
TestUngatedUnchanged               // addon with no rule: M1 codes and behaviour
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: gate instance writes`.

### Task 5: Gated cluster and namespace writes

**Files:** create `internal/namespaces/service.go`; change `internal/clusterops/offboard.go`, `endpoint.go`, `clusterops.go`, `internal/api/namespaces.go`, `internal/api/clusterops.go`, `internal/reconcile/worker.go` (or a new `endpoint.go`), `api/openapi.yaml`, tests.

**Interfaces:**
- Consumes: Task 3; M2 `Offboard`, `MoveEndpoint`.
- Produces:
  - `clusterops.Service.Approval *approval.Service`.
  - `Offboard` gated: cluster stays `READY`, Operation `offboard` `WAITING_APPROVAL` with `params {"request": {"mode": m}, "rv": rv}`, `202`.
  - `func (s *Service) ApplyOffboard(ctx context.Context, op store.Operation) error`: cluster not `READY` → `&Refused`; else the M2 offboard transaction, with `StartWaitingOperation` in place of `CreateOperation`.
  - `MoveEndpoint` gated: after the checks that need no network (merge, trim, server required, CA rule, `ValidateConfig`), `material` or `access.kubeconfig` present → `422` "a gated endpoint change needs a login built from refs"; else Operation `update-endpoint` `WAITING_APPROVAL`, `params {"request": {"from", "to"}}`, `202 {cluster, operation}`.
  - `func (s *Service) ApplyEndpoint(ctx context.Context, op store.Operation) error`: cluster not `READY` → `&Refused`; else `StartWaitingOperation(op.ID, 0)`.
  - `func (s *Service) RunEndpoint(ctx context.Context, op store.Operation) error`: takes the cluster lock (busy: return nil, next pass tries again), then the M2 `MoveEndpoint` steps from Login on with empty input, finishing the same Operation. Extract the shared body from `MoveEndpoint` so both paths use it.
  - The reconciler `pass` calls `RunEndpoint` for each `RUNNING` `update-endpoint` Operation of a READY cluster (`RunningClusterOperation(cluster, "update-endpoint")`). M2 synchronous endpoint Operations never stay `RUNNING`, so only approved ones are found.
  - Namespace delete gated: Operation `namespace-delete`, `params {"request": {"namespace": ns}, "rv": rv}`, `202 {operation}`. Move the namespace delete out of the handler into a new `internal/namespaces` package: `func (s *Service) Delete(ctx, p, cluster, ns string, ifMatch int64) (*store.Operation, error)` (nil Operation when ungated) and the Applier `func (s *Service) ApplyDelete(ctx context.Context, op store.Operation) error`: row `rv` differs → `&Refused`; else `desired=false`, audit, `FinishWaitingOperation(SUCCEEDED, "namespace removed from management")`.
- Subject: kind + cluster; no addon.

- [ ] **Tests:**
```go
TestGatedOffboardKeepsReady        // 202; cluster READY; instances desired=true; approve → OFFBOARDING, op RUNNING, reconciler finishes it
TestGatedEndpointNeedsRefs         // body with material → 422; nothing recorded
TestGatedEndpointRunsAfterApproval // provided-token with token_ref: 202; approve → worker runs it; ArgoCD record at new server; op SUCCEEDED
TestGatedEndpointLockBusyRetries   // cluster lock held by the test → op stays RUNNING; released → finishes
TestGatedNamespaceDelete           // 202; row desired=true; approve → desired=false, op SUCCEEDED
TestCancelGatedOffboard            // :cancel path via approval.Cancel → CANCELLED, cluster READY
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: gate offboard, endpoint change and namespace delete`.

### Task 6: Cancel and callback endpoints, poller, wiring

**Files:** change `internal/api/routes.go`, `handlers.go`, `server.go`/`auth.go` (anonymous route), new `internal/api/operations.go` handlers, `internal/reconcile/manager.go` (poller), `pkg/server/server.go`, `api/openapi.yaml`, tests.

**Interfaces:**
- Routes:
  - `POST /v1/operations/{id}:cancel` → `cancelOperation`, route action `read`; the handler enforces D6 through `approval.Service.Cancel`. `200 {operation}`.
  - `POST /v1/operations/{id}:approval-callback` → `approvalCallback`, a new route action `anonymous` that the authentication wrapper lets through without a principal. Reads the raw body (max 64 KiB), calls `Callback`. `204`; `401` bad signature; `404`; `409` not waiting.
- `reconcile.Deps.Approval *approval.Service`; the leader runs `Poll` every `approval.poll_interval` (own ticker, errors logged).
- `pkg/server` builds gates (built-ins + `WithApprovalGate`), `Policy`, the `approval.Service` with appliers `install/update/uninstall/adopt → instances.Apply`, `offboard → ApplyOffboard`, `update-endpoint → ApplyEndpoint`, `namespace-delete → namespaces.ApplyDelete`, and passes it to instances, clusterops, the namespaces service, the API (`Services.Approval`) and the reconciler.

- [ ] **Tests:**
```go
TestEveryOperationHasAction        // still passes with the new routes
TestCancelEndpoint                 // operator cancels a waiting install → 200 CANCELLED; viewer → 403
TestCallbackNoBearerNeeded         // signed callback without Authorization → 204; unsigned → 401
TestCallbackOnSupersededIs409
TestPollerRunsOnLeader             // poll_interval 50ms in the harness: rejected decision ends the op without a callback
TestServerWiresApproval            // pkg/server with a config naming an http gate starts; unknown gate in a rule fails start
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add cancel and approval callback`.

### Task 7: Delete breaker

**Files:** change `internal/reconcile/worker.go`, `offboard.go`, `manager.go`, `internal/metrics/metrics.go`, `internal/api/argocd_instances.go` (reset), routes, openapi, tests.

**Interfaces:**
- Produces:
  - `reconcile.ErrBreakerTripped`.
  - `func (m *Manager) deleteApp(ctx context.Context, c *argocd.Client, argocdName, name, appNS, project string, cascade bool) error`: every `DeleteApplication` call site goes through it. Non-cascade: send, count in `runtime_manager_application_deletes_total{argocd,cascade="false"}`. Cascade: if the instance row is tripped → `ErrBreakerTripped`; drop window entries older than 60 s; if the window already holds `max` entries → `TripDeleteBreaker`, gauge 1, error log, `ErrBreakerTripped`; else send, record, count.
  - Callers turn `ErrBreakerTripped` into `progress(op, "delete breaker tripped on ArgoCD instance <i>; an admin must reset it", "")` and go on with the rest of the pass (it is not worker-wide).
  - Metrics: `runtime_manager_delete_breaker_tripped{argocd}` gauge (set from the row each pass), `runtime_manager_application_deletes_total{argocd,cascade}` counter.
  - Route `POST /v1/argocd-instances/{i}:reset-delete-breaker` (admin) → `200` ArgoCD instance; audit `reset-delete-breaker`. Clearing also empties the window.

- [ ] **Tests** (`max_cascade_deletes_per_minute: 3` in tests):
```go
TestBreakerStopsFourthCascade      // 4 cascade uninstalls in one minute → 3 deleted, 4th op shows breaker message; row tripped; gauge 1
TestNonCascadeNotCounted           // 5 orphan-policy uninstalls → all deleted, not tripped
TestBreakerWindowSlides            // Now advanced 61 s between deletes → never trips
TestBreakerSurvivesLeaderChange    // new Manager on the same DB: tripped row → cascade delete refused
TestResetDeleteBreaker             // admin reset → deletes go on; operator → 403
TestBreakerTripsMidOffboardThenResumes // uninstall-mode offboard of 5 cascade instances, max 3 → 3 deleted, op shows message; reset → finishes; fake Deletes() has each app once
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add delete breaker`.

### Task 8: Orphan report

**Files:** create `internal/reconcile/orphans.go`; change `worker.go` (call it), `metrics.go`, `internal/api/` (list handler), routes, openapi, tests.

**Interfaces:**
- Produces:
  - `func (m *Manager) orphans(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster) error`: runs for a READY cluster when its last scan is older than `orphan_scan_interval` (time kept in leader memory per cluster; a new leader scans at once). `ListApplications("addons-"+cl.Name)`; owned = every instance row's Application name (any mode, any `desired`) plus `<cluster>-namespaces`; the rest → `ReplaceOrphans`. An error is logged and not worker-wide.
  - Housekeep sets `runtime_manager_orphan_applications{argocd}` from `CountOrphans`.
  - `GET /v1/orphans?cluster=&argocd_instance=&limit=&cursor=` (read) → `{items: [{argocd_instance, cluster, project, name, first_seen, last_seen}], next_cursor}`.

- [ ] **Tests:**
```go
TestOrphanReported                 // fake PutApp("addons-c1", "c1-stray") → listed; never in fake Deletes()
TestOwnedNotOrphan                 // instance apps (incl. DISABLED and IMPORTED rows) and c1-namespaces are not listed
TestOrphanGoneIsRemoved            // app removed from the fake → next scan drops the row
TestOrphanScanInterval             // second pass inside the interval makes no list call
TestOrphanMetric
TestListOrphansAPI                 // filters, pagination, response matches openapi
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: report orphan applications`.

### Task 9: ArgoCD conditions and managed resources, release name, import

**Files:** change `pkg/argocd/types.go`, `internal/argocd/client.go`, `internal/argocd/argocdfake/fake.go`, `pkg/adapter/adapter.go` (`DriverInput.ReleaseName`), `pkg/adapter/driver/argocdhelm/driver.go`, `internal/instances/service.go`, `internal/api/instances.go`, routes, openapi, tests.

**Interfaces:**
- Produces:
  - `ApplicationStatus.Conditions []Condition` with `Condition{Type, Message string}`.
  - `type ResourceDiff struct{ Group, Kind, Namespace, Name, NormalizedLiveState, PredictedLiveState, TargetState, LiveState string; Modified bool }`; `func (c *Client) ManagedResources(ctx context.Context, name, appNamespace, project string) ([]ResourceDiff, error)` (`GET /api/v1/applications/{name}/managed-resources?appNamespace=&project=`).
  - Fake: `SetConditions(app string, cs []argocd.Condition)`, `SetManagedResources(app string, items []argocd.ResourceDiff)`, the GET route; `SetStatus` keeps conditions.
  - `DriverInput.ReleaseName string`; the driver uses it when not empty, else `Instance`. `instances.DriverInput(...)` passes `row.ReleaseName`.
  - `func (s *Service) Import(ctx context.Context, p adapter.Principal, cluster, name string, req ImportRequest, ifMatch *int64) (store.Instance, bool /*created*/, error)` with `ImportRequest{Addon, Version, Namespace, ReleaseName string; Values map[string]any}`, D10 rules, audit `import`. Cluster must be `READY`; name and namespace must be DNS labels; `version` not empty.
  - Route `POST /v1/clusters/{c}/instances/{n}:import` (admin) → `201`/`200` instance with ETag.

- [ ] **Tests:**
```go
TestManagedResourcesDecode         // fake items round-trip; 404 app → ErrNotFound
TestConditionsDecode
TestDriverReleaseName              // ReleaseName "legacy" → helm.releaseName "legacy"; empty → instance name
TestImportCreates                  // 201, IMPORTED, desired true, release_name default = name; no Operation, no Application
TestImportOverImportedNeedsIfMatch // 428 without; 200 with; values replaced
TestImportOverDisabledManaged      // uninstalled MANAGED row → 200 IMPORTED
TestImportOverLiveManaged409
TestImportUnknownAddon422
TestImportNeedsAdmin               // operator → 403
TestPutOnImported409               // M1 rule still holds
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add import and ArgoCD diff calls`.

### Task 10: Adopt

**Files:** create `internal/reconcile/adopt.go`; change `internal/reconcile/worker.go` (route `IMPORTED` rows with a running `adopt` Operation to it), `internal/instances/service.go` (`Adopt`, `Apply` for `adopt`), `internal/api/instances.go`, routes, openapi, tests.

**Interfaces:**
- Produces:
  - `func (s *Service) Adopt(ctx context.Context, p adapter.Principal, cluster, name string, ifMatch int64) (*store.Operation, error)`: row must be `IMPORTED` (`409` "instance is not imported"); runs `check` on `{addon, version, namespace, values}` with the `IMPORTED` refusal skipped; version `missing` → `422`; one transaction: `rv` check, `generation+1`, Operation `adopt` (`RUNNING`, or `WAITING_APPROVAL` when gated), audit `adopt`. Route `POST /v1/clusters/{c}/instances/{n}:adopt` (write, `If-Match`) → `202 {operation}`.
  - `func StripTracking(obj map[string]any)`: deletes `metadata.annotations["argocd.argoproj.io/tracking-id"]`, `metadata.labels["app.kubernetes.io/instance"]`, and an annotations or labels map that is then empty.
  - `func (m *Manager) adopt(ctx, c, inst, cl, i store.Instance, op *store.Operation) error`: D11 steps. Desired = `Instances.Desired` with `SyncPolicy.Automated = nil` (sync options kept). Waiting states call `progress` (timeout counts from `started_at`). A diff summary lists up to 5 items as `kind/namespace/name: <first differing JSON path>`. On clean: `UpsertApplication(normal desired)` inside `IfClusterReady`, then one transaction: `SetInstanceManagementMode(MANAGED)`, `FinishOperation(SUCCEEDED, "adopted")`, audit `adopted`. After that the normal pass owns the instance.

- [ ] **Tests:**
```go
TestAdoptCleanBecomesManaged       // fake: Synced after compare → upsert with automated; row MANAGED; op SUCCEEDED
TestAdoptCreatesWithoutAutoSync    // first upsert has no syncPolicy.automated and releaseName "legacy"
TestAdoptWaitsForComparison        // empty status, then status with an old comparedTo → still waiting, no auto-sync
TestAdoptTrackingOnlyDiffIsClean   // OutOfSync; items differ only in tracking-id and app.kubernetes.io/instance → clean
TestAdoptValuesDiffStops           // replicas 1 vs 2 → FAILED "adopt stopped: Deployment/demo/legacy: spec.replicas"; row IMPORTED; app kept, auto-sync off; no delete
TestAdoptMissingObjectStops        // liveState "null" → FAILED
TestAdoptSharedResourceStops       // condition SharedResourceWarning → FAILED with its message
TestAdoptNotImported409
TestAdoptMissingVersion422
TestGatedAdoptWaits                // gate rule for kind adopt → WAITING; approve → runs
TestReimportThenAdoptAgain         // after a stop: :import corrected values, :adopt → clean
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add adopt`.

### Task 11: kind e2e

**Files:** change `test/e2e/e2e_test.go` (config in `startServer`, new subtests), `test/e2e/setup.sh` only if a fixture is needed, README "Approval" and "Import and adopt".

The in-process server config gets an `http` gate pointing at an `httptest` approval server inside the test, `poll_interval: 5s`, `orphan_scan_interval: 10s`, and a rule `{kinds: [install, update], addons: [podinfo-gated], gate: e2e-gate}`. The catalog gets addon `podinfo-gated` (same chart as `podinfo`).

New subtests, chained after the M2 ones and before the offboards:
- `TestE2EGatedInstall`: `PUT` → `202 WAITING_APPROVAL`; the gate got one request; after 20 s ArgoCD has no `<cluster>-podinfo-gated`; signed callback `approved` → Operation `SUCCEEDED` (6 min); the Deployment exists on the target.
- `TestE2EGatedCancel`: `PUT` a new version → waiting; `:cancel` → `CANCELLED`; the instance and the Application still show the old version.
- `TestE2EGatedReject`: `PUT` → waiting; the gate answers `rejected` on poll → `FAILED` "rejected by e2e-gate"; row unchanged.
- `TestE2EAdopt`: with the admin token, create Application `legacy-podinfo` in project `default` on target-2, chart podinfo `CHART_OLD`, `releaseName: legacy`, namespace `legacy`, values `{replicaCount: 1}`, auto-sync; wait `Healthy`; record the Deployment UID; delete it with `cascade=false`. `:import` with `{replicaCount: 2}` → `:adopt` → `FAILED` "adopt stopped" (6 min); the Deployment still has 1 replica. `:import` with `{replicaCount: 1}` → `:adopt` → `SUCCEEDED`; instance `MANAGED`; the Application has auto-sync on; same Deployment UID.
- `TestE2EOrphanReported`: with the admin token, create an Application in `addons-<target-1>`; within 1 min `GET /v1/orphans?cluster=` lists it; it still exists in ArgoCD; delete it with the admin token at the end.

- [ ] **Run** `make e2e` after `make e2e-down`. Expect every subtest to pass, M1 and M2 ones included, and no kind cluster or Postgres container left after `make e2e-down`.
- [ ] **Commit:** `test: e2e for approval, cancel, reject, adopt and orphans`.

---

## Spec coverage

| Spec | Task |
|---|---|
| §6 Operation states `WAITING_APPROVAL`, `CANCELLED`; `management_mode` | 1, 3, 9, 10 |
| §8 `:import`, `:adopt`, `:cancel`, `:approval-callback`; `approval_ref` | 3, 4, 6, 9, 10 |
| §9 install or update waits in `WAITING_APPROVAL` (D1); approval poll and callback; reject and cancel restore | 3, 4, 6 |
| §9 gate covers install, update, uninstall, adopt, namespace delete, offboard, endpoint change; onboarding never gated | 4, 5, 10 |
| §9 import and adopt (auto-sync off, same `releaseName`, stop on `SharedResourceWarning` or diff, clean → `MANAGED`) | 9, 10 |
| §11 `ApprovalGate` `none`, `http`, policy rules first match | 2 |
| §13 delete guards: orphan report, breaker above 10 per minute per instance | 7, 8 |
| §14 metrics: orphans | 8 |
| Roadmap M3 "done when" e2e | 11 |

Left for later milestones on purpose: forgetting an `IMPORTED` row that will never be adopted (`DELETE` on it stays `409`, spec §8); events for approval and breaker trips (`EventSink`, M4); the per-addon Operation timeout (spec §9 says "per addon"; M1 has one global value); approval pages in the UI (M5).
