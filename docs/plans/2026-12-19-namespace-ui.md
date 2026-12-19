# Namespace management in the UI Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Users create, edit and stop managing namespaces from the cluster page, with no catalog setup, because the server carries the `system-namespaces` chart reference itself.

**Architecture:** A small package `internal/nschart` holds the built-in chart reference. The config can override it (`namespaces.chart`). `instances.Service.NamespacesApp` builds the namespaces Application from that reference through the `argocd-helm` driver, with no catalog lookup. One helper gives the AppProject source repos (catalog repos plus the chart repo) to onboard, adopt and the reconcile worker. The API refuses the reserved addon name and protected namespace names. The web Namespaces tab gets Create, Edit, Stop managing and Manage again.

**Tech Stack:** Go 1.26, PostgreSQL 17 (tests use `storetest`), React + Vite + TS, vitest + msw.

**Spec:** `docs/design/2026-12-19-namespace-ui.md`

## Global Constraints

- Built-in chart: repo `https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases`, chart `system-namespaces`, version `0.1.0` (must equal `charts/system-namespaces/Chart.yaml`).
- Config block `namespaces.chart` with `repo_url` (required in the block, `http` or `https`), `chart` (default `system-namespaces`), `target_revision` (default the built-in version). A bad value stops the server at start.
- Reserved addon name `system-namespaces`: API write answers `422` with `system-namespaces is built in; set namespaces.chart in the config to change its chart`. A git or HTTP catalog entry with this name is skipped, with the reason in the source `errors`.
- Protected names on create: `kube-system`, `kube-public`, `kube-node-lease`, `default`, and the namespace of the cluster's ArgoCD instance. A managed row with such a name stays editable.
- Annotation prefixes `argocd.argoproj.io/` and `helm.sh/` stay refused.
- The namespaces Application never prunes; each Namespace keeps `Prune=false,Delete=false`.
- No new endpoint. Operators and admins act; viewers only read.
- Public repo: no employer, platform, internal or person names in code, tests, docs or commits. No em dashes or arrows in prose. Docs pass `prose-slop-check` with 0 fail.
- Commits: `git commit -s`, message ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Never push.
- User-facing text in easy English: short sentences, no idioms.

## Review Focus

- **Upgrade from 0.3.0 with the old catalog addon:** the namespaces Application is rewritten to the built-in reference and no namespace is deleted. Pinned by `TestNamespacesAppBuiltInChart` asserting no prune.
- **Project repos stay stable:** the same list on every pass, sorted, with no duplicate when the catalog already uses the chart repo. Otherwise every pass rewrites every AppProject. Pinned by `TestProjectReposDedupSorted`.
- **Protected names only on create:** editing a managed `default` row must still work. Pinned by `TestNamespacePutProtectedExistingRowEditable`.
- **Protected check needs the cluster's ArgoCD namespace:** a missing cluster still answers `404`, not `500`. Pinned by `TestNamespacePutProtectedNames` (missing-cluster case).
- **Edit after someone else changed the row:** the UI shows a reload offer, not a raw error. Pinned by the `412` case in `namespaces.test.tsx`.

---

### Task 1: Built-in chart reference and the config block

**Files:**
- Create: `internal/nschart/nschart.go`, `internal/nschart/nschart_test.go`
- Modify: `internal/config/config.go` (struct near line 24, `Load` near line 234)
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces: package `nschart` with `const AddonName = "system-namespaces"`, `const Version = "0.1.0"`, `const DefaultRepoURL = "https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases"`, `type Chart struct { RepoURL, Chart, TargetRevision string }`, `func Default() Chart`.
- Produces: in `config`, `Namespaces Namespaces \`yaml:"namespaces"\`` on `Config`; `type Namespaces struct { Chart NamespacesChart \`yaml:"chart"\` }`; `type NamespacesChart struct { RepoURL string \`yaml:"repo_url"\`; Chart string \`yaml:"chart"\`; TargetRevision string \`yaml:"target_revision"\` }`; `func (c Config) NamespaceChart() nschart.Chart` (the default when `repo_url` is empty, else the block with defaults filled).

- [ ] **Step 1: Write the failing tests**

`nschart_test.go`: `TestVersionMatchesChart` reads `../../charts/system-namespaces/Chart.yaml`, parses `version`, and asserts it equals `nschart.Version`. `TestDefault` asserts `Default() == Chart{DefaultRepoURL, "system-namespaces", Version}`.

`config_test.go` (use the file's existing temp-config helper):
- `TestNamespacesChartDefault`: no `namespaces` block, `cfg.NamespaceChart() == nschart.Default()`.
- `TestNamespacesChartOverride`: `namespaces: {chart: {repo_url: https://charts.example.com}}` gives `{https://charts.example.com, system-namespaces, 0.1.0}`.
- `TestNamespacesChartNoRepo`: `namespaces: {chart: {chart: x}}`, `Load` errors and the error contains `namespaces.chart.repo_url`.
- `TestNamespacesChartBadScheme`: `repo_url: ftp://charts.example.com`, error contains `http or https`.

- [ ] **Step 2: Run, expect FAIL**

Run: `go test -count=1 ./internal/nschart/ ./internal/config/ -run 'Version|Default|NamespacesChart'`
Expected: build failure (package and fields missing).

- [ ] **Step 3: Implement** the package and the config fields. In `Load`, after the existing checks: if any field of the block is set and `repo_url` is empty, fail; parse `repo_url` with `net/url` and require scheme `http` or `https`; fill `chart` and `target_revision` defaults.

- [ ] **Step 4: Run, expect PASS** (same command).

- [ ] **Step 5: Commit** `feat(config): built-in namespace chart and namespaces.chart`.

---

### Task 2: NamespacesApp from the built-in chart, and project repos

**Files:**
- Modify: `internal/instances/service.go` (`Service` line 65, consts line 121, `NamespacesApp` line 933)
- Modify: `internal/reconcile/worker.go:63`, `internal/onboard/onboard.go:372`, `internal/adopt/adopt.go:284`, `internal/adopt/unmanaged.go:47` (add `Instances *instances.Service`)
- Modify: `pkg/server/server.go:194` and `:220` (wire `NamespaceChart: cfg.NamespaceChart()` and `Instances: inst` on `adopt.Service`)
- Test: `internal/reconcile/namespaces_test.go`, plus a project-repos test in `internal/instances/` (new `namespaces_test.go`) and the existing onboard/adopt project tests

**Interfaces:**
- Consumes: `nschart.Chart`, `nschart.AddonName`, `nschart.Default()` (Task 1).
- Produces: `Service.NamespaceChart nschart.Chart` (zero value means `nschart.Default()`); `func (s *Service) ProjectRepos(ctx context.Context) ([]string, error)`; `instances.NamespacesAddon = nschart.AddonName`.

- [ ] **Step 1: Write the failing tests**

- `TestNamespacesAppBuiltInChart` (reconcile `namespaces_test.go`, replaces the "catalog has no system-namespaces addon yet" case at line 28): empty catalog, one desired row `team-a`. The written Application has `source.repoURL`, `chart`, `targetRevision` equal to the env's `NamespaceChart`, label `runtime-manager.io/managed-by: runtime-manager`, values `namespaces[0].name == "team-a"`, and `syncPolicy.automated.prune == false`. The cluster `last_error` has no `namespaces:` text.
- `TestNamespacesAppChartMoves`: change `NamespaceChart.TargetRevision` to `0.2.0`, run a pass, the Application is rewritten with `0.2.0`, and the row stays desired.
- `TestProjectReposDedupSorted` (instances): catalog repos `[https://b.example.com, https://charts.example.com]`, chart repo `https://charts.example.com`, result `[https://b.example.com, https://charts.example.com]`. With chart repo `https://a.example.com`, the result starts with it. Two calls give equal slices.
- In the onboard and adopt tests that check the AppProject: assert `spec.sourceRepos` contains the chart repo with an empty catalog.

Remove `e.addon("system-namespaces", ...)` lines in reconcile tests only where they served the namespaces Application. Keep them where a test needs an orphan addon by that name.

- [ ] **Step 2: Run, expect FAIL**

Run: `go test -count=1 ./internal/reconcile/ ./internal/instances/ ./internal/onboard/ ./internal/adopt/`
Expected: FAIL (catalog lookup error, missing `ProjectRepos`).

- [ ] **Step 3: Implement**

`NamespacesApp` no longer calls `GetDefaultVersion` or `Desired`. It builds `store.AddonVersion{Addon: NamespacesAddon, Version: chart.TargetRevision, Artifact: {chart.RepoURL, chart.Chart, chart.TargetRevision}}`, calls `s.Drivers["argocd-helm"].Application(DriverInput(cl, NamespacesInstance, namespacesTargetNamespace, appNS, "", ver, map[string]any{}, 1))`, sets the managed-by label as `Desired` does, then sets `namespaces` and turns off prune as today. `ProjectRepos` = `CatalogRepoURLs` plus the chart repo, deduplicated and sorted. The 3 callers use `ProjectRepos`.

- [ ] **Step 4: Run, expect PASS** (same command), then `go test -count=1 ./...`.

- [ ] **Step 5: Commit** `feat(namespaces): build the namespaces Application from the built-in chart`.

---

### Task 3: API rules, reserved addon name, startup warning, e2e and docs

**Files:**
- Modify: `internal/api/namespaces.go` (drop the catalog check at line 111; add protected names), `internal/catalog/validate.go` (`CheckAddon`), `pkg/server/server.go` (warning), `api/openapi.yaml` (namespace text), `web/src/api/schema.d.ts` (regenerate)
- Create: `internal/catalog/namespaces_addon.go` with `func WarnUnusedNamespacesAddon(ctx context.Context, st *store.Store, log *slog.Logger)`
- Modify: `test/e2e/e2e_test.go` (config near line 782 and `flowOnboard` near line 1268)
- Modify docs: `docs/concepts/namespaces.md`, `docs/setup/install.md`, `docs/upgrading.md`
- Test: `internal/api/namespaces_test.go`, `internal/api/catalog_test.go`, `internal/catalog/snapshot_test.go`, `internal/catalog/namespaces_addon_test.go`

**Interfaces:**
- Consumes: `nschart.AddonName` (Task 1); `Store.GetCluster`, `Store.GetArgoCDInstance`.

- [ ] **Step 1: Write the failing tests**

- `TestNamespacePutNoCatalogAddon`: no `nsAddon()` call, `PUT team-a` answers `201`. Drop `nsAddon()` from the other namespace tests and delete the helper.
- `TestNamespacePutProtectedNames`: table over `kube-system`, `kube-public`, `kube-node-lease`, `default`, and the harness ArgoCD instance namespace. Each answers `422`, and the detail contains the name. A `PUT` on a cluster that does not exist answers `404`.
- `TestNamespacePutProtectedExistingRowEditable`: seed a desired row `default` with `storetest.Exec`, then `PUT` with its `If-Match` and new labels answers `200`.
- `TestCreateAddonReservedName` (`catalog_test.go`): `POST /v1/addons {"name":"system-namespaces","target_namespace":"default"}` answers `422`, and the detail contains `system-namespaces is built in; set namespaces.chart in the config to change its chart`.
- `snapshot_test.go`: a source entry named `system-namespaces` is skipped and the source `errors` holds the same text.
- `TestWarnUnusedNamespacesAddon`: with an addon of that name in the store, the logger gets one `WARN` record naming `system-namespaces`. With none, it gets no record.

- [ ] **Step 2: Run, expect FAIL**

Run: `go test -count=1 ./internal/api/ ./internal/catalog/ -run 'Namespace|Reserved|Snapshot|WarnUnused'`
Expected: FAIL.

- [ ] **Step 3: Implement**

The protected check runs only when the row does not exist, after the cluster is found. The ArgoCD namespace comes from the cluster's `ArgoCDInstance`. `CheckAddon` refuses `nschart.AddonName` through `invalid(...)`, so the API and the snapshot both use it. `server.go` calls `catalog.WarnUnusedNamespacesAddon` once after the store opens. The warning text says the addon is not used, to delete it, and to set `namespaces.chart` for a private mirror. In the e2e config, add `namespaces: {chart: {repo_url: <E2E_CHARTS_URL>}}`, and remove the 2 `system-namespaces` catalog POSTs in `flowOnboard` and its comment. Change the openapi text that says the addon must be in the catalog, then run `make generate`.

Docs: `namespaces.md` drops "Before the first namespace", and gains the `namespaces.chart` block, the protected names and the takeover note. `install.md` says an install with no internet sets `config.namespaces.chart`. `upgrading.md` gets `## Unreleased` with the reserved name, the config block, the old catalog addon (delete it, move a private repo into `namespaces.chart` before the upgrade), and "no migration; `helm rollback` to 0.3.0 works".

- [ ] **Step 4: Run, expect PASS**, then `go test -count=1 ./...`, `go vet ./...`, and `python3 ~/Documents/personal/github/workflow/skills/prose-slop-check/check.py docs/concepts/namespaces.md docs/setup/install.md docs/upgrading.md` (0 fail).

- [ ] **Step 5: Commit** `feat(api): namespaces need no catalog addon; protect system names`.

---

### Task 4: Namespaces tab actions in the UI

**Files:**
- Create: `web/src/components/key-value-rows.tsx` (moved out of `cluster-fields.tsx`, which then uses it), `web/src/pages/namespace-dialogs.tsx`, `web/src/pages/namespaces.test.tsx`
- Modify: `web/src/pages/cluster-tabs.tsx` (`NamespacesTab` line 124), `web/src/pages/cluster.tsx:222` (pass `canWrite`), `docs/concepts/ui.md`

**Interfaces:**
- Produces: `KeyValueRows({ label, rows, onChange, addLabel })` with `rows: { key: string; value: string }[]`; `NamespaceDialog({ cluster, existing?, onClose })`; `StopManagingDialog({ cluster, name, onClose })`; `NamespacesTab({ cluster, canWrite })`.

- [ ] **Step 1: Write the failing tests** (`namespaces.test.tsx`, msw, the existing test helpers)

- A viewer (`canWrite` false) sees the rows and no Create, Edit, Stop managing or Manage again.
- The tab shows one line that says runtime-manager never deletes a namespace.
- Create: fill name `team-a`, label `team=a`, annotation `owner=platform`. A `PUT /v1/clusters/c1/namespaces/team-a` is sent with no `If-Match` and body `{labels:{team:"a"},annotations:{owner:"platform"}}`, and the list reloads. The dialog shows the refused prefixes `argocd.argoproj.io/` and `helm.sh/`, and the takeover warning.
- Edit: the dialog GETs the row, then the `PUT` carries `If-Match` with that `ETag`. A `412` answer shows text that someone else changed it, plus a Reload button that refetches.
- Stop managing: the confirm text says the namespace and its workloads stay on the cluster. `DELETE` with `If-Match`. A `204` closes the dialog. A `202` with `{operation:{id:"op1"}}` shows a link to `/operations/op1`.
- A row with `desired: false` is shown after the desired rows, greyed out, with "Not managed" and **Manage again**, which sends a `PUT` with its `If-Match`.
- A `422` from the server shows its detail in the dialog.
- The existing `cluster-fields` tests still pass after the move.

- [ ] **Step 2: Run, expect FAIL**

Run: `npm --prefix web test -- --run src/pages/namespaces.test.tsx`
Expected: FAIL.

- [ ] **Step 3: Implement.** Follow the ETag pattern of `pages/install.tsx` and the dialog style of `pages/cluster-actions.tsx`. Sort the loaded rows with desired first, then by name. `ui.md` drops "read only" for the tab and lists the 4 actions.

- [ ] **Step 4: Run, expect PASS**, then `npm --prefix web test -- --run`, `npm --prefix web run lint`, `npm --prefix web run build`.

- [ ] **Step 5: Commit** `feat(ui): create, edit and stop managing namespaces`.
