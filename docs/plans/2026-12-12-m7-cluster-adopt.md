# M7: Adopt Clusters That ArgoCD Already Has: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** runtime-manager manages addons on clusters whose ArgoCD cluster record already exists, without writing to that record or touching existing Applications.

**Architecture:**
- A new `origin` column (`onboarded` | `adopted`) on `clusters` decides the treatment.
- `POST /v1/clusters/{c}:adopt` finds the existing record by name, stores the cluster with `origin=adopted`, creates only the AppProject, and reaches READY through the normal ONBOARDING to READY step, so the event trigger fires.
- Credential actions refuse adopted clusters.
- `DELETE /v1/clusters/{c}` becomes a "release" for adopted clusters: it never deletes the record or a ServiceAccount.

**Tech Stack:** Go 1.26, PostgreSQL 17 (pgx), ArgoCD REST API (`internal/argocd`), React + TypeScript UI (`web/`), kind e2e.

**Spec:** `docs/design/2026-12-12-m7-cluster-adopt.md`. The decisions there (origin table §3, API §4) are binding. The owner confirmed them in a grilling round on 2026-12-13: labels from the record plus the request; nothing written to the record; same name, no mapping; separate event types; release on the same `DELETE`; admin to adopt with no approval gate; `in-cluster` adoptable; bulk by a shell loop.

## Global Constraints

The M1–M6 Global Constraints still apply. In addition:

- **Never write to an adopted record.** runtime-manager never creates, upserts, updates or deletes the ArgoCD cluster record of an `origin=adopted` cluster. It never reads or changes that record's login either. The only ArgoCD writes allowed for an adopted cluster are the AppProject `addons-<c>` and the Applications of its own instances.
- **No auto-install on adopt.** `install_selector` is never applied to an adopted cluster.
- **Origin is fixed from ONBOARDING until OFFBOARDED.** Only a new onboard or adopt of an OFFBOARDED name sets it again. In every other state, onboard on an adopted name returns `409`, and adopt on an onboarded name returns `409`.
- **Events.** `cluster.adopted` (ONBOARDING to READY, adopted) and `cluster.released` (to OFFBOARDED, adopted). Onboarded clusters keep `cluster.onboarded` and `cluster.offboarded`. Every cluster event's data gains `origin`.
- **No platform names** in code, docs, tests, fixtures or commits. Examples use `example.com` and `10.0.0.x`.
- **Text.** Plain, easy English. New docs pass `skills/prose-slop-check/check.py`.

## Review Focus

1. **A credential path that still pushes for an adopted cluster.** Check every caller of `clusterlogin.Push`, `PushNew` and `CreateCluster`. Task 4 adds a test per path (rotate, auth, endpoint, refresh) asserting `ClusterCalls` shows no write for an adopted cluster.
2. **Release deletes the record.** A user releases an adopted cluster and expects their ArgoCD record and its login to stay. Task 4 tests that the record is still listed after release, in both modes.
3. **Adopting a record whose name or server clashes.** Cases: two records with one name; a server used by another runtime-manager cluster; a name that fails the name rules. Each gets a clear `409`/`422` and `adoptable: false` with a reason (Tasks 2 and 3).
4. **The event trigger.** A consumer that listens only for `cluster.onboarded` must not see adopted clusters, and the reverse. Task 1 tests all 4 types and the `origin` field.
5. **Re-adopt after release.** Release, then adopt the same record again. This must work, and the record must still be untouched (Task 4).

---

### Task 1: Store: cluster origin and events

**Files:**
- Create: `internal/store/migrations/0006_cluster_origin.sql`
- Modify: `internal/store/clusters.go` (`Cluster.Origin`, the `UpsertCluster` column list, scans), the list filter
- Test: `internal/store/clusters_test.go`, `internal/store/events_test.go` (or the existing event-trigger tests)

**Interfaces:**
- Produces:
  - `store.OriginOnboarded = "onboarded"` and `store.OriginAdopted = "adopted"`.
  - The `Cluster.Origin string` field, with JSON `origin`.
  - The cluster list filter gains `Origin string`.

- [ ] **Step 1: Failing tests.**
  - `TestClusterOriginDefault`: an existing-style upsert with no origin reads back `onboarded`.
  - `TestClusterOriginAdopted`: an upsert with `adopted` reads back `adopted`.
  - `TestClusterEventsByOrigin`: drive ONBOARDING to READY to OFFBOARDING to OFFBOARDED for one onboarded and one adopted cluster. Assert the event types `cluster.onboarded`, `cluster.offboarded`, `cluster.adopted`, `cluster.released`, each with `data.origin`.
  - `TestClusterOriginAfterOffboarded`: an upsert over an OFFBOARDED row with the other origin reads back the new origin.
  - `TestListClustersOriginFilter`.
- [ ] **Step 2: Run them.** They fail.
- [ ] **Step 3: Implement.**
  - Write the migration: add the column with `CHECK`, then `CREATE OR REPLACE FUNCTION cluster_event()` with the type chosen by `NEW.origin` and `'origin', NEW.origin` in every `jsonb_build_object`.
  - Update the store code. An empty `Origin` in `UpsertCluster` means `onboarded`.
  - Where a contract test or the OpenAPI `Cluster` schema needs `origin` now, add it in this task, with the event schemas and event type lists (config, events, conformance) that name the cluster events.
- [ ] **Step 4: Run** `go test ./internal/store/...` with the test DB. They pass.
- [ ] **Step 5: Commit** `feat(store): cluster origin and adopted/released events`.

### Task 2: List unmanaged ArgoCD records

**Files:**
- Create: `internal/adopt/unmanaged.go` (package `adopt`)
- Modify: `internal/api/routes.go`, `internal/api/handlers.go`, `api/openapi.yaml`, `web/src/api/schema.d.ts` (`make generate`)
- Test: `internal/api/adopt_test.go`

**Interfaces:**
- Consumes: `argocd.Client.ListClusters(ctx, "", "")`, `store` cluster lookups, and the cluster name validation used by onboard.
- Adds `Labels map[string]string` (JSON `labels,omitempty`) to `api.Cluster` (pkg/argocd/types.go) so the record's labels are read. The fake stores and returns them. Onboard never sets it, so onboard's writes do not change.
- Produces:
  - `adopt.Service` with `Unmanaged(ctx, instance string) ([]Candidate, error)`.
  - `Candidate{Name, Server, ServerVersion, ConnectionState string; Adoptable bool; Reason string}`.
  - The route `GET /v1/argocd-instances/{i}/unmanaged-clusters` (role read), operationId `listUnmanagedClusters`.

- [ ] **Step 1: Failing tests.** Seed the fake ArgoCD with `PutCluster` and assert on the response:
  - Records with no runtime-manager row are listed as adoptable.
  - A record whose name is an onboarded READY cluster is not listed.
  - A record of an OFFBOARDED cluster is listed.
  - Two records with one name: `adoptable:false`, reason "2 records named X".
  - A server used by another runtime-manager cluster: `adoptable:false`.
  - A name used by a cluster of another ArgoCD instance: listed, `adoptable:false`.
  - Two ArgoCD instances, both with `https://kubernetes.default.svc`: the second one's record is not refused because of its server.
  - A name that fails the rules: `adoptable:false`.
  - The `in-cluster` record (`https://kubernetes.default.svc`) is listed as adoptable.
  - An unknown instance returns `404`.
- [ ] **Step 2: Run them.** They fail.
- [ ] **Step 3: Implement.** Read the records through `Registry.Get` and then `NewArgoCD`, as onboard does. Sort the list by name.
- [ ] **Step 4: Run** `go test ./internal/api/... ./internal/adopt/...`. They pass. Then run `make generate`.
- [ ] **Step 5: Commit** `feat(api): list ArgoCD cluster records runtime-manager does not manage`.

### Task 3: Adopt a cluster

**Files:**
- Create: `internal/adopt/adopt.go`
- Modify: `internal/clusterlogin/push.go` (`PushNew`), `internal/api/routes.go` (`{"POST", "/v1/clusters/{c}:adopt", "adoptCluster", admin}`), `internal/api/handlers.go`, `internal/onboard/onboard.go` (adopted-name check), `api/openapi.yaml` (`AdoptClusterRequest`, `AdoptClusterPlan`, `Cluster.origin`, `?origin=` on the cluster list)
- Test: `internal/api/adopt_test.go`

**Interfaces:**
- Consumes: Task 1 (`Origin`) and Task 2 (`adopt.Service`, record lookup). `onboard.Project(cluster, repos)` and `onboard.ProjectName`.
- Produces:
  - `adopt.Service.Adopt(ctx, p adapter.Principal, name string, req Request, dryRun bool) (store.Cluster, *Plan, bool, error)`.
  - `Request{ArgoCDInstance, Env, Provider string; Labels map[string]string}`.
  - `Plan{Record Candidate; Env, Provider string; Labels map[string]string; Project string; ProjectExists bool; AppsInProject []string}`.

- [ ] **Step 1: Failing tests.**
  - `TestAdoptCluster`:
    1. Seed a foreign record `c1` with server `https://10.0.0.11:6443`.
    2. Call `POST /v1/clusters/c1:adopt`. It returns `201`, with `origin:"adopted"`, state READY and the server taken from the record.
    3. `ClusterCalls` shows **no** cluster create, upsert or delete.
    4. The AppProject `addons-c1` exists.
    5. No instance was made, even with a catalog addon whose `install_selector` matches the labels.
    6. The event `cluster.adopted` was emitted.
  - `TestAdoptClusterLabelsFromRecord`: a record with labels `env=prod, region=a` and a request with `labels {region: b, tier: x}` and no `env` gives env `prod` and labels `env=prod, region=b, tier=x`. A record with no `env` label and a request with no `env` gives `422`.
  - `TestAdoptClusterDryRun`: returns `200` with a Plan and writes nothing: no row, no project, no event.
  - `TestAdoptClusterIdempotent`: same spec gives `200`, the same row. A different spec gives `409`.
  - `TestAdoptClusterNotFound`: `404`.
  - `TestAdoptClusterDuplicateName`: `409`.
  - `TestAdoptClusterServerTaken`: `409`.
  - `TestOnboardAdoptedName409`.
  - `TestAdoptOnboardedName409`.
  - `TestAdoptForeignProject409`: a project `addons-c1` without the managed-by label gives `409`, no row, and the project unchanged.
  - `TestAdoptResumesOnboarding`: the project upsert fails once, the row stays ONBOARDING with origin `adopted`, and the same call again gives READY.
  - `TestOnboardOverHalfAdopted409`: onboard on that ONBOARDING adopted row gives `409`, and `ClusterCalls` shows no write. Without this check, `prev` would make `PushNew` treat the owner's record as its own.
  - `TestOnboardSameServerForeignRecord409`: ArgoCD has a record with the same name and server that runtime-manager did not make. Onboard gives `409`, the message names `:adopt`, and nothing is written: no ArgoCD write and no cluster row. The same call a second time gives the same `409`. A retry of a half-done onboard (`prev` is that server) still upserts.
  - `TestAdoptClusterNeedsAdmin`.
  - `TestAdoptClusterInactiveInstance409`.
- [ ] **Step 2: Run them.** They fail.
- [ ] **Step 3: Implement** design §4 steps 1 to 7.
  - Merge the labels and default `env` and `provider` from the record labels, as design §4 step 3 says. Copy once; never re-read them later.
  - Write the row with `origin=adopted`, `auth_strategy="external"`, `{}` configs, `inventory_source` builtin, state ONBOARDING.
  - Upsert the project.
  - Set READY in one transaction with an audit entry `adopt`.
  - Take the same cluster lock as onboard.
  - In onboard, check for a record that is not ours before step 0 writes the row. If the row were written first, the refused call would leave the server in it, and the next call would read that server as `prev` and replace the owner's login.
  - Adopt answers `201` with the cluster when this call made it READY, `200` with the cluster when it was READY already, and `200` with the Plan for a dry run. A dry run runs every check, so it returns the same `404`, `409` or `422` as the real call.
  - Read the Kubernetes version from the record's `Info.ServerVersion` when it is set.
  - `auth_strategy="external"` must be accepted by any code that looks up a strategy for a READY cluster. Make the lookup return a clear "adopted" error, never a panic.
- [ ] **Step 4: Run** `go test ./...` with the test DB. It passes. Then run `make generate`.
- [ ] **Step 5: Commit** `feat: adopt a cluster that ArgoCD already has`.

### Task 4: Ownership guards and release

**Files:**
- Modify: `internal/clusterops/clusterops.go` (`Rotate`, `SetAuth`), `internal/clusterops/endpoint.go` (`MoveEndpoint`), `internal/clusterops/gated.go`, `internal/reconcile/refresh.go`, `internal/reconcile/offboard.go` (`deleteRecords` and `cleanup` skipped when adopted; Operation kind or message says "release"), `internal/clusterops/offboard.go` (any check)
- Test: `internal/api/adopt_guard_test.go`, `internal/reconcile/*_test.go`

**Interfaces:**
- Consumes: `Cluster.Origin`.
- Produces: the error message "cluster <c> is adopted: its ArgoCD login belongs to the record's owner" (`409`).

- [ ] **Step 1: Failing tests.**
  - `TestAdoptedRotateToken409`, `TestAdoptedArgoCDAuth409` and `TestAdoptedEndpoint409`: each asserts `409` and that `ClusterCalls` shows no write.
  - `TestRefreshSkipsAdopted`: an adopted cluster whose refs "changed" gets no push.
  - `TestReleaseAdoptedKeepsRecord`, for `mode=orphan` and `mode=uninstall`:
    - after an instance install, release;
    - the record is still listed with the same server;
    - no cleanup ran (no access provider call);
    - the project is gone;
    - instance Applications follow the mode;
    - the state is OFFBOARDED;
    - the event is `cluster.released`.
  - `TestReleaseThenOnboard409`: after a release, onboard with the same name and server gives `409` and the record is unchanged.
  - `TestReadoptAfterRelease`: adopt again gives READY, and the record is untouched.
  - `TestOffboardOnboardedUnchanged`: the existing behaviour stays (the record is deleted).
- [ ] **Step 2: Run them.** They fail.
- [ ] **Step 3: Implement.** Put one check at the top of each credential path, also where an approved or running change is applied (`gated.go`, `runEndpoint`). In the reconciler `refresh`, skip adopted clusters. In `offboard`, branch on origin.
- [ ] **Step 4: Run** `go test ./...`. It passes.
- [ ] **Step 5: Commit** `feat: refuse login changes on adopted clusters and release them without touching the record`.

### Task 5: UI

**Files:**
- Modify: `web/src/pages/clusters.tsx` (origin column/badge and filter), `web/src/pages/cluster.tsx` (badge; hide Rotate token and credential actions; "Release" label and confirm text when adopted)
- Create: `web/src/pages/adopt.tsx` (route `/argocd-instances/:i/adopt` or `/clusters/adopt` with an instance picker: unmanaged list, then per-row form with env, provider and labels, then the dry-run preview, then Adopt)
- Modify: `web/src/routes.tsx`, the nav, `web/e2e/ui.spec.ts`
- Test: unit tests next to the pages (follow the existing pattern), Playwright

- [ ] **Step 1: Failing tests.** Unit tests:
  - the badge shows for `origin:"adopted"`;
  - the Rotate button is absent;
  - the delete button reads "Release";
  - the adopt page renders candidates, disables non-adoptable rows and shows their reason.
- [ ] **Step 2: Run them.** They fail.
- [ ] **Step 3: Implement.** Reuse the onboard form's env, provider and labels inputs. The adopt page calls dry-run first, and Adopt is enabled after the preview.
- [ ] **Step 4: Run** `make web` (lint, test, build, size). It passes.
- [ ] **Step 5: Commit** `feat(ui): adopt clusters and show adopted ones`.

### Task 6: e2e on kind

**Files:**
- Modify: `test/e2e/e2e_test.go` (a new subtest `TestE2EAdoptCluster` in `TestE2E`, plus a Playwright step if `TestE2EUI` covers clusters)

- [ ] **Step 1: Write the subtest.**
  1. On target 2, create a ServiceAccount, a ClusterRoleBinding and a token with kubectl.
  2. Register the record **directly in ArgoCD** through its API, as "someone else". Use a unique name, for example `brownfield`.
  3. Call `GET unmanaged-clusters` and check that it lists the record as adoptable.
  4. Adopt it.
  5. Install podinfo through runtime-manager and wait for Healthy.
  6. Release it with `mode=uninstall`.
  7. Check that the ArgoCD record is still listed with the same server, that the token Secret still exists on target 2, and that podinfo is gone.
  8. Adopt again and get READY.
  9. Clean up the record and the SA yourself at the end.
- [ ] **Step 2: Run** `make e2e`. All subtests pass. Then run `make e2e-down`.
- [ ] **Step 3: Commit** `test(e2e): adopt and release a cluster ArgoCD already has`.

### Task 7: Docs

**Files:**
- Modify: `docs/concepts/clusters.md` (a section "Adopt a cluster ArgoCD already has", with the origin table from design §3), `docs/concepts/events.md` (2 new types, the `origin` field), `docs/concepts/import-and-adopt.md` (link: adopt the cluster first, then its addons), `README.md` (one line under features)
- Create: a bulk example in `docs/concepts/clusters.md`. It is a short shell loop over `unmanaged-clusters` with `dry_run=true`, then a real run, with the labels and env taken from the record name or a CSV.

- [ ] **Step 1: Write the docs.** Run the prose check on each changed doc. It exits 0.
- [ ] **Step 2: Run** `make check`. It passes.
- [ ] **Step 3: Commit** `docs: adopt clusters ArgoCD already has`.
