# addon-manager: design

**Summary:** one service, with an API, a small UI and a CLI, that onboards Kubernetes clusters to ArgoCD and manages the full lifecycle (day 0, day 1, day 2) of cluster addons on many clusters across many ArgoCD instances, with every outside system behind a public adapter interface.

| | |
|-|-|
| **State** | Draft, decisions settled |
| **Date** | 2026-12-08 |
| **Repo** | `github.com/zufardhiyaulhaq/addon-manager` (working name) |
| **License** | Apache-2.0, DCO sign-off |

## 1. Problem

A platform team that runs hundreds of clusters installs the same addons on each one: access agents, cert-manager, policy, backup, metrics and log agents. The usual setup is a GitOps repo with one folder per cluster. It has 4 problems:

1. Onboarding a cluster is manual: create a ServiceAccount, read its token, register the cluster in ArgoCD, copy a folder.
2. Each cluster folder is a full copy, so one addon upgrade is hundreds of small MRs, and the cluster name is copied into thousands of values files.
3. Nothing answers "which version of addon X runs on which cluster, and is it healthy?" Other services cannot ask "does this cluster have a certificate controller?"
4. With more than one ArgoCD instance, nothing records which instance manages which cluster.

## 2. Goals and non-goals

**Goals**
- Onboard a cluster to an ArgoCD instance with one idempotent call.
- Install, upgrade, reconfigure and uninstall addons per cluster from a catalog of approved versions, through API, UI or CLI.
- Track version and health of every addon instance, and answer capability queries.
- Work with many ArgoCD instances; each cluster belongs to one.
- Keep every outside system behind a public interface, so any platform can integrate through adapters without a fork.

**Non-goals (v1)**
- Creating clusters, VPCs or nodes; network access from ArgoCD to the cluster API; installing ArgoCD.
- Application (workload) deployment; service mesh control plane lifecycle.
- Rollout waves across clusters. A bulk upgrade is a script or `addonctl apply`.
- Secret values. A chart refers to a Secret by name and the user creates it. The `SecretResolver` interface exists for a later adapter.
- Chart registry credentials. ArgoCD admins configure them on each instance.
- Per-cluster ownership. v1 has global `admin` and `user` roles.

## 3. Concepts

| Term | Meaning |
|---|---|
| Addon | A component in the catalog. It has a `category` (access, certificate, metrics, logging, policy, backup, ...) and a `type` that selects its driver. |
| Addon version | One approved version: artifact ref, default values, values JSON Schema, Kubernetes range, ArgoCD options, required Secrets, status. |
| Overlay | Admin values for one addon, applied to clusters that match a label selector. |
| Instance | One installed copy of an addon on one cluster. A cluster can run the same addon more than once with different values; each instance is one ArgoCD Application. The instance name defaults to the addon name. |
| ArgoCD instance | One ArgoCD installation. It manages many clusters. |
| Operation | A long-running task: onboard, install, update, uninstall, adopt. |
| Management mode | `MANAGED` (the service owns it) or `IMPORTED` (recorded only, another tool still owns it). |

## 4. Architecture

```
 browser (UI)   addonctl   platform inbound adapter (separate service)
        \          |          /
         REST /v1 (OpenAPI 3.1)
 +---------------------------------+
 | addon-manager (one Go binary)   |  api + embedded UI (go:embed)
 | reconciler: 1 worker per ArgoCD |  leader = Postgres advisory lock
 | outbound adapters (compiled in) |
 +----------------+----------------+
          |                \
     PostgreSQL         ArgoCD API (one scoped token per instance)
                               |
                         target clusters
```

- 2 or more replicas serve the API and UI. The replica that holds the advisory lock runs the reconciler.
- The reconciler is level-triggered: it wakes on DB changes (`LISTEN/NOTIFY`) and on a timer.
- Each ArgoCD instance has its own worker, queue, status stream and error state. If one instance is down, only its clusters show `UNKNOWN`.
- After onboarding, the service talks to clusters only through ArgoCD.

## 5. Where state lives

| Layer | Store | Role |
|---|---|---|
| Chart templates | HTTP Helm repo or OCI registry | Immutable per version |
| Desired state | PostgreSQL | **Source of truth**, plus the audit log |
| Application | ArgoCD (etcd of its cluster) | Derived; the service writes it again if it changes or disappears |
| Rendered manifests | Not stored | ArgoCD renders the chart at sync time |
| Live objects | Target cluster | ArgoCD `selfHeal` keeps them equal to the Application |

There is no Git server in the delivery path. Postgres needs backups with a tested restore. Every addon must be a chart; raw manifests are packaged as small charts.

## 6. Data model

| Table | Main fields |
|---|---|
| `addons` | `name`, `category`, `type`, `target_namespace`, `depends_on[]`, `allow_freeform_values`, `install_selector`, `uninstall_policy` (`cascade` default, or `orphan`), `source` |
| `addon_versions` | `addon`, `version`, `artifact_ref`, `default_values`, `values_schema`, `k8s_min`, `k8s_max`, `argocd` (`syncOptions`, `ignoreDifferences`, `syncWave`), `requires_secrets[]`, `status` |
| `overlays` | `addon`, `name`, `selector`, `priority`, `values`, `source` |
| `clusters` | `name`, `env`, `provider`, `labels`, `api_endpoint`, `ca_data`, `argocd_instance`, `access_provider`, `inventory_source`, `onboarding_state`, `k8s_version` |
| `instances` | `cluster`, `instance`, `addon`, `namespace`, `version`, `values`, `freeform`, `desired`, `management_mode`, `generation`, `observed_generation`, `state`, `health`, `last_error` |
| `namespaces` | `cluster`, `name`, `labels`, `annotations`, `desired` |
| `operations` | `id`, `kind`, `cluster`, `instance`, `target_generation`, `state`, `approval_ref`, `messages`, timestamps |
| `audit_log`, `sessions` | Audit rows (kept forever); UI sessions |

Version status: `available` (install allowed), `default` (used when no version is given), `deprecated` (no new installs, warning), `blocked` (no new installs, "must upgrade"), `missing` (removed from its catalog source; treated like `blocked`).

Operation states: `RUNNING`, `WAITING_APPROVAL`, `SUCCEEDED`, `FAILED`, `SUPERSEDED`, `CANCELLED`. A change is done when `observed_generation == generation` and ArgoCD reports `Synced` and `Healthy`. Finished Operations are kept 90 days.

`requires_secrets` is information only: `[{name, namespace, keys}]`. The UI and `:preview` show it as a checklist. The service never creates or checks these Secrets.

The ArgoCD cluster name always equals `clusters.name`. The Application is `<cluster>-<instance>` in project `addons-<cluster>`, and the service refuses a name longer than 63 characters (ArgoCD label tracking limit; annotation tracking removes it).

## 7. Values

Final values are built in this order, later wins:

1. version `default_values`
2. matching overlays, lowest `priority` first
3. instance `values`

- Merge follows Helm: maps merge deeply, a list replaces the whole list, `null` removes a key.
- All three layers may use cluster variables, rendered with Go templates before the write: `{{ .Cluster.Name }}`, `{{ .Cluster.Env }}`, `{{ .Cluster.Provider }}`, `{{ .Cluster.Labels.<key> }}`, `{{ .Instance }}`, `{{ .Namespace }}`. An unknown key is an error. No other template functions.
- The **final merged values** are checked against `values_schema`. User values that are not in the schema are refused unless free-form is allowed (addon flag, or an admin caller).
- Overlays re-apply when cluster labels change. Installed addons never change because of a label change.

## 8. API

REST, defined in `api/openapi.yaml` (OpenAPI 3.1). Server and clients are generated (oapi-codegen; TypeScript for the UI). Errors are RFC 9457 `application/problem+json`. Lists use cursor pagination.

```
# admin
POST  /v1/argocd-instances                    PUT  /v1/argocd-instances/{i}/credentials
POST  /v1/addons    POST /v1/addons/{a}/versions    PATCH /v1/addons/{a}/versions/{v}
POST  /v1/addons/{a}/overlays                 PATCH /v1/addons/{a}/overlays/{o}

# clusters
POST  /v1/clusters                            onboard (sync, idempotent)
POST  /v1/clusters/{c}:rotate-token
GET   /v1/clusters/{c}/capabilities           healthy instances by category

# instances on a cluster
GET    /v1/clusters/{c}/instances
PUT    /v1/clusters/{c}/instances/{n}         {addon, version?, namespace?, values?, approval_ref?}
POST   /v1/clusters/{c}/instances/{n}:preview final values + the Application + required Secrets
DELETE /v1/clusters/{c}/instances/{n}
POST   /v1/clusters/{c}/instances/{n}:import  admin, records IMPORTED
POST   /v1/clusters/{c}/instances/{n}:adopt

# namespaces and operations
PUT   /v1/clusters/{c}/namespaces/{ns}        DELETE /v1/clusters/{c}/namespaces/{ns}
GET   /v1/operations/{id}                     POST /v1/operations/{id}:cancel
POST  /v1/operations/{id}:approval-callback   signed body from the approval system
```

Write rules: `If-Match` (ETag) on every write; the version must be `available` or `default` and fit the cluster's Kubernetes version (unknown version: versions with a range are refused); every `depends_on` addon needs at least one enabled instance; `PUT` and `DELETE` on an `IMPORTED` instance return `409 adopt first`; each write adds an audit row in the same transaction. There is no rollback endpoint: a rollback is a `PUT` with an older version, which the UI offers from the history.

## 9. Flows

**Onboard** (`POST /v1/clusters {name, argocd_instance}`). Each step is idempotent; a retry continues from the first step not done.

| Step | Action |
|---|---|
| 1 | Read cluster details from the inventory adapter |
| 2 | Get an admin kubeconfig from the access provider (memory only, never stored) |
| 3 | Create `argocd-manager` ServiceAccount, ClusterRoleBinding to `cluster-admin`, and a long-lived token Secret |
| 4 | Read the token and CA |
| 5 | `POST /api/v1/clusters?upsert=true` on the chosen ArgoCD instance |
| 6 | Create AppProject `addons-<cluster>`: this cluster as the only destination, catalog repos as the only sources |
| 7 | Set `READY`; queue installs for addons whose `install_selector` matches the cluster labels (onboarding only) |

**Install or update.** Validate, write the row, increase `generation`, return an Operation. If an approval policy matches, the Operation waits in `WAITING_APPROVAL`. The reconciler waits until every `depends_on` addon has a `HEALTHY` instance, then upserts the Application (chart, version, `valuesObject`, `releaseName`, the version's `argocd` options, automated sync with `selfHeal` and `prune`). The Operation fails after a timeout per addon (default 15 min) with the ArgoCD message.

**Approval.** The gate is asked every 2 minutes (configurable), and `:approval-callback` answers at once. `rejected` ends the Operation as `FAILED` and puts the row back to its previous generation. `:cancel` is allowed only in `WAITING_APPROVAL` and does the same. The gate covers install, update, uninstall, adopt and namespace delete; onboarding is never gated.

**Uninstall.** Refused while another enabled addon depends on it. `cascade` deletes the Application with the resources finalizer; `orphan` deletes only the Application and leaves the objects (for addons whose CRDs hold user data). The row stays as `disabled`.

**Namespaces.** One `<cluster>-namespaces` Application from the `system-namespaces` addon. Each Namespace carries `Prune=false`, so removing it from the service stops management and never deletes a namespace with workloads.

**Import and adopt.** The caller supplies the data (chart, version, release name, namespace, values), usually from a script that reads the old GitOps repo or `helm get values`; import applies nothing. To adopt, the old owner removes its Application without cascade. The service creates the new Application with auto-sync off and the same `releaseName`, then reads the ArgoCD diff. It stops on `SharedResourceWarning` or on any diff beyond tracking metadata. On a clean diff it turns auto-sync on and sets `MANAGED`.

**Drift and rotation.** ArgoCD fixes drift in the cluster. The reconciler compares each Application with the DB every few minutes and upserts it again. `:rotate-token` runs onboarding steps 2 to 5 with a new token, then deletes the old one. The Kubernetes version is read from ArgoCD cluster info every hour; instances outside their range get the `incompatible` warning.

## 10. Catalog sources

`api` (default): admins write addons, versions and overlays through the API.

`git`: the service syncs a repo every 5 minutes and on an optional webhook.

```
addons/<name>/addon.yaml
addons/<name>/versions/<version>.yaml
addons/<name>/overlays/<overlay>.yaml
```

- Each addon belongs to one source. API writes to a git-owned addon are refused, and a duplicate name across sources is refused.
- If one addon's files fail validation, only that addon is skipped; it keeps its last good state and the error is reported.
- If a version disappears from git, it becomes `missing`. Nothing on any cluster is uninstalled.

`system-namespaces` is a normal addon: its chart ships with each release, and admins register its versions and upgrade it per cluster.

## 11. Adapters

Two kinds, with no platform-specific code or wording in the core:

- **Outbound adapters** implement interfaces in `pkg/adapter` and are compiled into a build: `server.Run(server.With...(...))`. A private build imports the public module and adds its own.
- **Inbound API adapters** are separate services owned by a platform. They expose that platform's own API and call the public REST API, which stays the only contract.

Each interface has a local default, a generic `http` adapter where it makes sense, and a public conformance test suite.

| Interface | v1 adapters | Selection |
|---|---|---|
| `CredentialStore` | `db` (AES-GCM, key from env or KMS), `k8s-secret` | by ref prefix (`db://`, `k8s-secret://`) |
| `ClusterAccessProvider` | `inline`, `http` | per cluster |
| `ArgoCDRegistry` | `builtin` | single |
| `ClusterInventory` | `builtin`, `http` | many; each cluster owned by one source; names unique |
| `CatalogSource` | `api`, `git` | many; each addon owned by one source |
| `Authenticator` | `oidc`, `static-token`, `session` | chain, first match wins |
| `Authorizer` | role mapping from groups | single |
| `EventSink` | `webhook` (HMAC-SHA256 over timestamp + body, at least once, event id) | fan-out; a failing sink never blocks others |
| `Driver` | `argocd-helm` (HTTP and OCI repos) | by `addons.type` |
| `ApprovalGate` | `none`, `http` | policy rules, first match wins |
| `SecretResolver` | none in v1 | extension point |

The ArgoCD token per instance is scoped to the service's own objects:

```
p, role:addon-manager, clusters,     create|get|update, *,          allow
p, role:addon-manager, projects,     create|get|update, addons-*,   allow
p, role:addon-manager, applications, *,                 addons-*/*, allow
```

## 12. UI and CLI

The UI is React + Vite + TypeScript (Tailwind, Radix, TanStack Query), built into the binary. Pages:

| Page | Content |
|---|---|
| Clusters | List with health counts; onboarding form (pick from an inventory, or upload a kubeconfig that stays in memory) |
| Cluster detail | Instances with version and state, namespaces, recent Operations |
| Install or upgrade | Pick a version; form generated from the JSON Schema; YAML editor only when free-form is allowed; required Secrets checklist; preview |
| Operation detail | State, messages, approval state, cancel |
| Admin | Addons, versions, overlays, ArgoCD instances |

Login: the server runs OIDC (authorization code + PKCE) and sets an HttpOnly session cookie (`SameSite=Lax`, sessions in Postgres). Every change request needs a CSRF header. The API also accepts bearer tokens for `addonctl` and services.

`addonctl` is a thin client generated from the same spec: `clusters`, `addons`, `operations`, and `apply -f` for bulk changes.

## 13. Errors and safety

| Failure | Behaviour |
|---|---|
| ArgoCD instance down | That worker retries with backoff (max 5 min); its clusters show `UNKNOWN`; writes are still accepted and queued |
| Sync fails or registry down | Operation `FAILED` after the timeout, with the ArgoCD message |
| Onboarding stops halfway | Retry continues from `onboarding_state` |
| Two writers | `If-Match` refuses the stale write; a newer `PUT` marks the running Operation `SUPERSEDED` |
| Replica crash | Another replica takes the advisory lock and continues from Postgres |

Delete guards: the reconciler deletes an Application only for a `disabled` row with an explicit uninstall Operation. An unknown Application in an `addons-*` project is reported as `orphan` and left alone. Deletes per ArgoCD instance have a max rate (default 10 per minute); above it the reconciler stops and alerts.

Bootstrap kubeconfigs stay in memory, the API never returns stored credentials, logs mask tokens.

## 14. Running the service

- One YAML config file; secrets from env vars.
- `/healthz`, `/readyz` (Postgres reachable) and `/metrics` on a separate port. Metrics: reconcile duration, Operations by state, ArgoCD errors per instance, orphans. Optional OpenTelemetry traces.
- Postgres is the only dependency. Migrations are numbered SQL files built into the binary.
- Install with the project's Helm chart.

## 15. Testing

| Level | Scope |
|---|---|
| Unit | Validation, value layering and templating, Operation state machine, golden files for the Application JSON |
| Conformance | One public suite per adapter interface |
| Integration | Real Postgres (testcontainers), fake ArgoCD API for timeouts, 5xx, broken stream, missing cluster |
| UI | Component tests (Vitest), type check against the generated client |
| E2E | kind: one ArgoCD cluster and 2 target clusters. Onboard, install a small public chart twice as 2 instances, upgrade, change values, approval wait and cancel, uninstall, import and adopt, stop ArgoCD and check only its clusters go `UNKNOWN` |

## 16. Build and release

- Go (stdlib `net/http`, `pgx`, `go-oidc`, `client-go`), oapi-codegen, React + Vite UI in `web/`, chart in `charts/`.
- GitHub Actions on every PR: lint, unit, integration, UI tests, kind e2e.
- Release `vX.Y.Z`: image and Helm chart (OCI) to `ghcr.io/zufardhiyaulhaq/`, plus the `system-namespaces` chart.

## 17. Decisions and rejected options

| Decision | Rejected | Reason |
|---|---|---|
| Postgres holds per-cluster state | Git as the source of truth | Writes in seconds, no merge queue, status and audit in one place |
| Catalog may come from git | Per-cluster state in git | Catalog changes are rare and risky, so review fits there |
| One plain Application per instance | ApplicationSet with a generator | A bad generator result can delete addons on many clusters at the same time |
| ArgoCD API only | Kubernetes API of the ArgoCD cluster | One scoped credential per instance; ArgoCD RBAC applies |
| No Git server | Git server as delivery source | One less stateful system; the audit log keeps history |
| Secret values out of scope | ESO, plugin, or values | Values leak into ArgoCD; the other options add a dependency on every cluster or every ArgoCD |
| REST + OpenAPI | Proto with gRPC + REST | The UI and most users want REST; a platform gets gRPC from its inbound adapter |
| No rollout waves, no rollback endpoint | Waves and a rollback call | One write path; bulk work is a script |

## 18. Open questions

1. Final project name, decided before the first public push.
