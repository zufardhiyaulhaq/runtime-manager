# Namespace management in the UI, with a built-in namespace chart

Status: approved 2026-12-19. Target release: 0.4.0.

## 1. Problem

The API can create, change and stop managing the namespaces of a cluster. The UI cannot: the Namespaces tab is read only. Before the first namespace, an admin must also add the addon `system-namespaces` to the catalog, with a default version, by curl. Until then every namespace call answers `422`.

That catalog step makes no sense to a user. `system-namespaces` is a fixed, generic chart that ships with runtime-manager. It holds one template: one Namespace for each item in its values. The user should never need to know that it exists.

## 2. Goal and non-goals

**Goal:** a user creates, changes and stops managing namespaces from the cluster page, with no setup step.

**Non-goals:**
- Deleting a namespace on a cluster. runtime-manager never does that, and this design keeps it so.
- Namespaces outside runtime-manager, for example ones that ArgoCD `CreateNamespace=true` made for an addon. They are not listed.
- Writing namespaces anywhere but ArgoCD (no Kubernetes API call, no git).
- Objects inside a namespace (ResourceQuota, LimitRange, RoleBinding, NetworkPolicy). Only the Namespace object, with its labels and annotations. A "team namespace" with those objects is a later design.

## 3. Approaches

| | What | Trade-off |
|---|---|---|
| A. Setup button | The tab offers "Set up namespace management". It adds the addon and version to the catalog. | UI only. The user still sees and owns a chart that is an internal detail. |
| B. Built into the server (chosen) | The server knows the chart itself. No catalog step. | A server and config change. The chart stays out of the catalog. |

The owner picked B.

## 4. Design

### 4.1 The built-in chart

The server has a built-in chart reference:

| Field | Default |
|---|---|
| `repo_url` | the public Helm repo of runtime-manager, `https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases` |
| `chart` | `system-namespaces` |
| `target_revision` | the chart version that this release ships, today `0.1.0`. A constant in the code, bumped with the chart. |

A new optional config block changes it, for an install that cannot reach the public repo:

```yaml
namespaces:
  chart:
    repo_url: https://charts.example.com   # required in this block
    chart: system-namespaces               # default
    target_revision: 0.1.0                 # default: the built-in version
```

A wrong value stops the server at start, like other config errors (empty `repo_url`, a URL that is not `http` or `https`).

The block lives in the config only, so Helm users set it as `config.namespaces.chart`. There is no UI field: only an install with no internet needs it, and a wrong repo breaks the namespaces of every cluster, so it is a deploy-time choice.

`NamespacesApp` uses this reference in place of the catalog's default version. Everything else stays: the values, `Prune=false,Delete=false` on each Namespace, and an Application that never prunes.

**Project sources.** The AppProject `addons-<cluster>` lists the catalog repos as its only sources. The built-in `repo_url` is added to that list, so ArgoCD accepts the namespaces Application. The 3 places that build the list today (onboard, adopt, the reconcile worker) use one helper for this.

### 4.2 The catalog addon `system-namespaces`

The name becomes reserved:
- An API write of an addon with this name answers `422`: `system-namespaces is built in; set namespaces.chart in the config to change its chart`.
- A git or HTTP catalog entry with this name is skipped, and the reason is in `errors` of the catalog source, like any entry that fails the checks.
- An existing catalog addon of this name is not used any more and is not deleted. The server logs one warning at start while it exists. The upgrade note says to delete it, and to move a private `repo_url` into `namespaces.chart`. The server does not copy its `repo_url` by itself.

When the reference moves (another repo or version), the reconciler writes the namespaces Application of each cluster again, as for any change. The namespaces themselves stay.

### 4.3 API

No new endpoint. The namespace calls lose the `422` for a missing catalog addon. The `422` for a bad name, label or annotation stays.

**Protected names.** A `PUT` that creates a namespace answers `422` for `kube-system`, `kube-public`, `kube-node-lease`, `default`, and the namespace of the cluster's ArgoCD instance. ArgoCD tracking on those namespaces can harm the cluster or ArgoCD itself. The list is fixed in the code (my call). A namespace with such a name that is already managed stays as it is; only a new one is refused (my call).

**Existing namespaces.** A namespace that already exists on the cluster can be created here. The namespaces Application takes it over. runtime-manager cannot check this first, because it reaches clusters only through ArgoCD.

### 4.4 UI (Namespaces tab of a cluster)

- One line under the tab title: what a managed namespace is, and that runtime-manager never deletes one.
- **Create namespace** (operator, admin): a dialog with the name (a DNS label), label rows and annotation rows. The dialog says that annotation keys starting with `argocd.argoproj.io/` or `helm.sh/` are refused. It also warns: if the namespace already exists and another ArgoCD Application has it in its manifests, the two Applications claim it and can change each other's labels.
- **Edit** on a row: the same dialog, filled in. It sends the row's `ETag` in `If-Match`. A `412` says that someone else changed it, and offers to reload.
- **Stop managing** on a row: a confirm dialog says that the namespace and its workloads stay on the cluster. `204` closes it. `202` shows that an approval holds it, with a link to the Operation.
- A row that is not managed any more is greyed out, sorted after the managed rows, and shows "Not managed" and a **Manage again** action (the same `PUT`, with its `ETag`). There is no action that removes a row.
- Viewers see the list and no actions.
- A cluster `last_error` that starts with `namespaces:` already shows on the cluster page. No change there.

### 4.5 Docs

`namespaces.md` loses its "Before the first namespace" section and gains the `namespaces.chart` block and the UI steps. `ui.md` drops "read only" for the tab. `upgrading.md` gets the reserved name, the config block, and the note about the old catalog addon.

## 5. Calls the builder makes (marked as my calls)

- The exact wording of the errors and of the takeover warning, as long as each names the fix.
- How the dialog lays out label and annotation rows. Reuse the label rows of the adopt form if they fit.
- Test layout. Each item of section 4 needs at least one test that fails before the change. The project-sources change needs a test that an adopted and an onboarded cluster both list the built-in repo.

## 6. Risks

- **The default repo is the project's public Helm repo.** An ArgoCD with no internet access needs `namespaces.chart`. The install guide says so.
- **An install that used a private mirror through the catalog** moves to the public repo on upgrade until it sets `namespaces.chart`. The upgrade note says to set it first.
