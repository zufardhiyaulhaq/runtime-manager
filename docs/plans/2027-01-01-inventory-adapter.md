# Inventory adapter Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One adapter gives the clusters and their kubeconfigs, an admin adds it in the UI, and the Onboard form uses it. A cluster has labels and no `env` or `provider`.

**Architecture:** `clusterlogin.Deps` gets one source of kubeconfigs, the inventory service, in place of the access providers. The inventory service finds an inventory in the config first and then in the new table `inventories`, as `catalog.Syncer` does. The leader runs one generic set of loops for catalog sources and inventories.

**Tech Stack:** Go 1.26, PostgreSQL 17 (pgx), React 19, TanStack Query, openapi-fetch, vitest with msw.

**Spec:** `docs/design/2027-01-01-inventory-adapter.md`

## Global Constraints

- No compatibility code for `env`, `provider`, `access_providers` or `access.provider`. The strict loaders refuse them as unknown fields.
- A kubeconfig is never stored and never in an answer, a log, an audit row, an event, a trace or an error.
- A failed lookup of an inventory is an error, never "no such inventory".
- `interval_seconds` is 60 to 86400, default 3600. Names are DNS labels, and not `builtin`, `inline` or `api`.
- A new URL removes the stored token, unless the same call sends one.
- Contract `api/adapters/inventory.yaml` is version 2.0.0.
- Prose in docs: easy English, no em dashes. The prose check has 0 fail.

## Review Focus

- The inventory answers the kubeconfig call with an empty string: the same as none, with a message that says to send `access.kubeconfig`.
- The inventory answers with a kubeconfig of another cluster: the login goes to the server of that kubeconfig, and ArgoCD gets the endpoint of the inventory. The existing check of the server against the endpoint must run here too, when there is one for a pasted kubeconfig.
- An inventory is edited while an onboarding uses it: the onboarding ends with the data that it read.
- An inventory is deleted and made again with the same name and another URL: no cluster follows it by surprise, because the delete made its clusters `builtin`.
- The list has 5,000 clusters: the form stays usable, and shows a part of the list with the search box.

---

### Task 1: Labels only

**Files:**
- Create: `internal/store/migrations/0013_inventories.sql` (part 1)
- Modify: `internal/store/clusters.go`, `internal/adopt/adopt.go`, `internal/onboard/onboard.go`, `internal/inventory/inventory.go`, `internal/instances/service.go`, `internal/values/render.go`, `internal/approval/policy.go`, `internal/config/config.go`, `internal/adaptercheck/inventory.go`, `pkg/adapter/adapter.go`, `pkg/adapter/inventory/http/http.go`, `pkg/adapter/conformance/inventory.go`, `api/openapi.yaml`, `api/adapters/{inventory,events}.yaml`
- Modify: `web/src/components/cluster-fields.tsx`, `web/src/pages/{onboard,clusters,cluster}.tsx`, `web/src/pages/admin/adopt.tsx`

**Interfaces:**
- Produces: `store.Cluster` with no `Env`, `Provider`; `(*Tx).SetClusterInventoryData(name string, labels map[string]string) (bool, error)`; `values.ClusterVars{Name string; Labels map[string]string}`; `adapter.InventoryCluster{Name, Labels, Endpoint}`.

- [ ] **Step 1:** Write the migration test `TestMigrationCopiesEnvAndProviderToLabels`: a schema at version 12 with `c1 (env prod, provider kind, labels {team: x})` and `c2 (env prod, labels {env: staging})`. After the migration, `c1` has `{team: x, env: prod, provider: kind}`, `c2` has `{env: staging}`, and the 2 columns are gone.
- [ ] **Step 2:** Write `TestClusterEventHasLabels`: the data of `cluster.onboarded` has `labels` and no `env`. Change the template tests: `.Cluster.Env` is an unknown reference. Change the policy tests: a rule matches with `cluster_selector: {env: prod}` only, and the config refuses `env:`.
- [ ] **Step 3:** Run them. Expected: FAIL.
- [ ] **Step 4:** Write the migration, remove the fields, and fix the tests that used them. Env of a fixture becomes the label `env`.
- [ ] **Step 5:** Run `go vet ./... && go test ./...` with the test database, and `npm test`, `npm run lint`, `npm run build` in `web`. Expected: PASS.
- [ ] **Step 6:** Commit `feat!: a cluster has labels, and no env or provider`.

### Task 2: The inventory gives the kubeconfig

**Files:**
- Delete: `pkg/adapter/access/`, `pkg/adapter/conformance/access*.go`, `pkg/server/access*.go`, `internal/adaptercheck/access.go`, `internal/api/access_test.go`, `api/adapters/access.yaml`
- Modify: `pkg/adapter/adapter.go`, `pkg/adapter/inventory/http/http.go`, `pkg/adapter/conformance/inventory.go`, `internal/clusterlogin/login.go`, `internal/inventory/inventory.go`, `internal/onboard/onboard.go`, `internal/reconcile/offboard.go`, `internal/config/config.go`, `internal/adaptercheck/{check,inventory}.go`, `pkg/server/{server,options}.go`, migration 0013 (drop `access_provider`)

**Interfaces:**
- Produces:
  - `adapter.KubeconfigSource interface { Kubeconfig(ctx context.Context, name string) ([]byte, error) }` and `InventoryCluster.HasKubeconfig bool`
  - `clusterlogin.Deps.Inventory clusterlogin.InventoryKubeconfigs`, with `Kubeconfig(ctx context.Context, inventory, cluster string) ([]byte, error)`; `nil, nil` means none
  - `(*inventory.Service).Kubeconfig(ctx, inventory, cluster string) ([]byte, error)`

- [ ] **Step 1:** Write table test `TestKubeconfigOrder` in `clusterlogin`: request, then `kubeconfig_ref`, then inventory; a ref that fails stops and the inventory is not called; a `builtin` cluster never calls it; no source gives a 422 that says `send access.kubeconfig`.
- [ ] **Step 2:** Write the HTTP client tests: the third call, `404`, bad base64, an empty string, `401`, a redirect; and a marker token that is in no error.
- [ ] **Step 3:** Write the API tests: onboard from an inventory with no kubeconfig in the request; rotate, change of address and a gated change of address with no kubeconfig; offboard removes the ServiceAccount; `access.provider` is a 400.
- [ ] **Step 4:** Run them. Expected: FAIL.
- [ ] **Step 5:** Write the code. `clusterlogin.Deps.Kubeconfig` holds the order of section 5 of the spec. It uses the code of `inline` for the ref.
- [ ] **Step 6:** `adapter-check inventory --kubeconfig-of NAME`; `adapter-check access` is an unknown kind.
- [ ] **Step 7:** Run all Go tests. Expected: PASS. Commit `feat!: an inventory gives the kubeconfig, and access providers are gone`.

### Task 3: Inventories in the database, the API and the leader

**Files:**
- Create: `internal/store/inventories.go`, `internal/inventory/{source,test}.go`, `internal/api/inventories.go`, and a test for each
- Modify: `internal/store/migrations/0013_inventories.sql`, `internal/reconcile/{catalog,manager}.go`, `internal/api/routes.go`, `pkg/server/server.go`, `api/openapi.yaml`

**Interfaces:**
- Consumes: `inventory.Service` of task 2.
- Produces:
  - `store.Inventory{Name, URL string; IntervalSeconds int; TokenRef string; RV int64; CreatedAt, UpdatedAt time.Time}` with `GetInventory`, `ListInventories`, `CreateInventory`, `UpdateInventory`, `DeleteInventory`, `HoldInventory`, and `(*Tx).ReleaseInventoryClusters(name string) ([]Cluster, error)`
  - `inventory.Service` gets `Creds`, `Infos`, `Log`, and `InConfig`, `Has`, `Loops`, `Clusters`, `Test`, `StatusOf`
  - The API of section 7 of the spec

- [ ] **Step 1:** Write the store, service, API and leader tests, from the tests of the catalog sources. New cases: a delete makes the clusters `builtin` with one audit row each and clears their flags; a re-read that runs during an edit or a delete writes nothing; `GET /clusters` of an inventory says which clusters are there already and calls no kubeconfig; a name in the config and in the table.
- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Write the code. Make the loops of `reconcile/catalog.go` generic over what they run, and use them for both.
- [ ] **Step 4:** Run all Go tests with `-race` for `reconcile`, `inventory` and `api`. Expected: PASS.
- [ ] **Step 5:** Commit `feat: add, test, edit and delete inventories through the API`.

### Task 4: The UI

**Files:**
- Create: `web/src/pages/admin/inventory-dialog.tsx`, `web/src/components/inventory-cluster-picker.tsx`, and a test for each
- Modify: `web/src/pages/admin/sources.tsx`, `web/src/pages/onboard.tsx`, `web/src/pages/cluster-actions.tsx`, `web/src/pages/cluster.tsx`

**Interfaces:**
- Consumes: the API of task 3, with the generated `schema.d.ts`.

- [ ] **Step 1:** Write the tests of section 11 of the spec for the UI, and: the warning for `http://`, a viewer sees no buttons, the delete dialog says how many clusters use the inventory, a list of 5,000 clusters shows the first 100 that match.
- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Write the dialogs and the form.
- [ ] **Step 4:** Run `npm test`, `npm run lint`, `npm run build`, the bundle size check, and look at each screen in a browser with the real server. Expected: PASS.
- [ ] **Step 5:** Commit `feat(ui): add an inventory and onboard from it`.

### Task 5: Docs, chart and end-to-end test

**Files:**
- Delete: `docs/concepts/access-providers.md`
- Modify: `README.md`, `docs/README.md`, `docs/concepts/{adapters,addon-catalog,approval,clusters,inventories,ui}.md`, `docs/reference/{adapter-check,configuration}.md`, `docs/setup/argocd.md`, `docs/tutorials/first-addon.md`, `docs/upgrading.md`, `charts/runtime-manager/{README.md,values.yaml}`, `test/e2e/e2e_test.go`

- [ ] **Step 1:** Change the e2e test: the inventory serves the kubeconfig, it is added through the API, the cluster is onboarded from it with no kubeconfig, and the offboard removes the ServiceAccount.
- [ ] **Step 2:** Update the docs. "What a kubeconfig may hold" moves to `clusters.md`.
- [ ] **Step 3:** Run the prose check, the link check, `make readme`, `make chart-test`, `go vet -tags e2e ./test/e2e`. Expected: PASS.
- [ ] **Step 4:** Commit `docs: one adapter for clusters`.
