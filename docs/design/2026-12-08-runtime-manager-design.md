# runtime-manager: design

**Summary:** one service, with an API and a small UI, that onboards Kubernetes clusters to ArgoCD and manages the full lifecycle (day 0, day 1, day 2) of cluster addons on many clusters across many ArgoCD instances, with every outside system behind a public adapter interface.

| | |
|-|-|
| **State** | Draft, decisions settled |
| **Date** | 2026-12-08 |
| **Repo** | `github.com/zufardhiyaulhaq/runtime-manager` (working name) |
| **License** | Apache-2.0, DCO sign-off |

## 1. Problem

Platform teams with hundreds of clusters install the same addons on each one (access agents, cert-manager, policy, backup, metrics, logs), usually from a GitOps repo with one folder per cluster:

1. Onboarding is manual: ServiceAccount, token, ArgoCD registration, a copied folder.
2. Each folder is a full copy, so one upgrade is hundreds of MRs, and the cluster name is copied into thousands of values files.
3. Nothing answers "which version of addon X runs where, and is it healthy?", or "does this cluster have a certificate controller?"
4. With many ArgoCD instances, nothing records which instance manages which cluster.

## 2. Goals and non-goals

**Goals:** onboard a cluster with one idempotent call; install, upgrade, reconfigure and uninstall addons from a catalog of approved versions through the API or the UI; track version and health of every instance and answer capability queries; support many ArgoCD instances; keep every outside system behind a public interface, so any platform can plug in without a fork.

**Non-goals (v1)**
- Creating clusters, ArgoCD-to-cluster networking, installing ArgoCD, workloads, mesh lifecycle.
- Rollout waves. A bulk upgrade is a script.
- Secret values: a chart refers to a Secret by name and the user creates it. `SecretResolver` is the extension point.
- Chart registry credentials (set on each ArgoCD instance); per-cluster ownership.

## 3. Concepts

| Term | Meaning |
|---|---|
| Addon / version | A catalog component with a `category` and a driver `type`; each approved version carries its artifact, defaults, schema and status |
| Overlay | Admin values for one addon, applied to clusters that match a label selector |
| Instance | One installed copy of an addon on one cluster, and one ArgoCD Application. A cluster can run the same addon more than once; the instance name defaults to the addon name. |
| Operation | A long-running task: install, update, uninstall, adopt, offboard, update-endpoint |
| Management mode | `MANAGED` (the service owns it) or `IMPORTED` (recorded only; another tool still owns it) |

## 4. Architecture

```
 browser (UI)   scripts    platform inbound adapter (separate service)
        \          |          /
         REST /v1 (OpenAPI 3.1)
 +---------------------------------+
 | runtime-manager (one Go binary)   |  api + embedded UI (go:embed)
 | reconciler: 1 worker per ArgoCD |  leader = Postgres advisory lock
 | outbound adapters (compiled in) |
 +----------------+----------------+
          |                \
     PostgreSQL         ArgoCD API (one scoped token per instance)
                               |
                         target clusters
```

- 2 or more replicas serve API and UI; the advisory lock holder runs the reconciler. It is level-triggered: DB changes (`LISTEN/NOTIFY`) plus a timer.
- Each ArgoCD instance has its own worker and status stream, so one instance down only makes its clusters `UNKNOWN`. A worker does several clusters at the same time (`reconcile.cluster_concurrency`), and the steps of one cluster one after another. It reads the Applications of a cluster with one list. An Application that is missing in the list is read by name before anything is decided, and one is read again before it is changed or deleted.
- Outside onboarding and offboarding, the service reaches clusters only through ArgoCD.

## 5. Where state lives

Postgres is the **source of truth** for desired state and the audit log. ArgoCD holds the Applications, which are derived and written again if they change or disappear. Charts live in an HTTP Helm repo or OCI registry; ArgoCD renders them at sync time and `selfHeal` keeps live objects equal. There is no Git server in the delivery path, so Postgres needs backups with a tested restore. Every addon must be a chart.

## 6. Data model

| Table | Main fields |
|---|---|
| `addons` | `name`, `category`, `type`, `target_namespace`, `depends_on[]`, `allow_freeform_values`, `install_selector`, `uninstall_policy` (`cascade` default, or `orphan`), `source` |
| `addon_versions` | `addon`, `version`, `artifact_ref`, `default_values`, `values_schema`, `k8s_min`, `k8s_max`, `argocd` (`syncOptions`, `ignoreDifferences`, `syncWave`), `requires_secrets[]`, `status` |
| `overlays` | `addon`, `name`, `selector`, `priority`, `values`, `source` |
| `argocd_instances` | `name`, `url`, `token_ref`, `status` (`active`, `draining`) |
| `clusters` | `name`, `env`, `provider`, `labels`, `argocd_instance`, `argocd_endpoint` (`server`, `caData`, `serverName`, `proxyUrl`, client cert ref), `auth_strategy`, `auth_config`, `access_provider`, `inventory_source`, `inventory_missing`, `inventory_note`, `record_servers`, `unfinished`, `records_forgotten` and `attempt` (internal, section 9), `state` (`ONBOARDING`, `READY`, `OFFBOARDING`, `OFFBOARDED`), `k8s_version` |
| `instances` | `cluster`, `instance`, `addon`, `namespace`, `version`, `values`, `freeform`, `desired`, `management_mode`, `generation`, `observed_generation`, `state`, `health`, `last_error` |
| `namespaces` | `cluster`, `name`, `labels`, `annotations`, `desired` |
| `operations` | `id`, `kind`, `cluster`, `instance`, `target_generation`, `state`, `approval_ref`, `messages`, timestamps |
| `audit_log`, `sessions` | Audit rows (kept forever); UI sessions |
| `events` | `id`, `seq`, `type`, `subject_kind`, `subject_key`, `at`, `data`, `fanned_out`: the outbox (section 11) |
| `event_deliveries` | `event_id`, `sink`, `state` (`PENDING`, `DELIVERED`, `DEAD`), `attempts`, `next_at`, `last_error` |
| `sync_status` | `kind` (`inventory`, `catalog`), `name`, `revision`, `error`, `errors` (per addon), `last_attempt_at`, `last_success_at` |

Version status: `available`, `default` (used when no version is given), `deprecated` (no new installs), `blocked` (no new installs, must upgrade), `missing` (gone from its source; like `blocked`).

Operation states: `RUNNING`, `WAITING_APPROVAL`, `SUCCEEDED`, `FAILED`, `SUPERSEDED`, `CANCELLED`. A change is done when `observed_generation == generation` and ArgoCD reports `Synced` and `Healthy`. Finished Operations are kept 90 days.

`requires_secrets` (`[{name, namespace, keys}]`) is a checklist for the UI and `:preview`; the service never creates or checks these Secrets.

The ArgoCD cluster name equals `clusters.name`. The Application is `<cluster>-<instance>` in project `addons-<cluster>`; names over 63 characters are refused (label tracking limit).

## 7. Values

Final values are built in this order, later wins:

1. version `default_values`
2. matching overlays, lowest `priority` first
3. instance `values`

- Merge follows Helm: maps merge deeply, a list replaces the whole list, `null` removes a key.
- Every layer may use Go-template variables, rendered before the write: `.Cluster.Name`, `.Cluster.Env`, `.Cluster.Provider`, `.Cluster.Labels.<key>`, `.Instance`, `.Namespace`. Unknown keys fail; no other functions.
- The **final merged values** must pass `values_schema`; user keys outside it need free-form (addon flag, or admin).
- Overlays re-apply on label changes; a label change never installs or removes addons.

## 8. API

REST, defined in `api/openapi.yaml` (OpenAPI 3.1). The spec is written by hand and checked against the server in tests (kin-openapi). Errors are RFC 9457 `application/problem+json`. Lists use cursor pagination.

```
# admin: ArgoCD instances
GET/POST /v1/argocd-instances    GET/PATCH/DELETE /v1/argocd-instances/{i}    PUT .../{i}/credentials

# admin: catalog (DELETE is refused while any instance uses the object)
GET/POST /v1/addons                  GET/PATCH/DELETE /v1/addons/{a}
GET/POST /v1/addons/{a}/versions     GET/PATCH/DELETE /v1/addons/{a}/versions/{v}
GET/POST /v1/addons/{a}/overlays     GET/PATCH/DELETE /v1/addons/{a}/overlays/{o}

# clusters
GET   /v1/clusters                            GET /v1/clusters/{c}
POST  /v1/clusters                            onboard (sync, idempotent)
DELETE /v1/clusters/{c}?mode=orphan|uninstall offboard (Operation)
POST  /v1/clusters/{c}:rotate-token           serviceaccount-token strategy
PUT   /v1/clusters/{c}/argocd-auth            new cert or token (client-cert, provided-token)
PATCH /v1/clusters/{c}/argocd-endpoint        new server, CA, serverName, proxy, client cert (Operation)
GET   /v1/clusters/{c}/capabilities           healthy instances by category

# instances on a cluster
GET    /v1/clusters/{c}/instances
PUT    /v1/clusters/{c}/instances/{n}         {addon, version?, namespace?, values?, approval_ref?}
POST   /v1/clusters/{c}/instances/{n}:preview final values + the Application + required Secrets
DELETE /v1/clusters/{c}/instances/{n}
POST   /v1/clusters/{c}/instances/{n}:import  admin, records IMPORTED
POST   /v1/clusters/{c}/instances/{n}:adopt

# namespaces, operations, audit
GET   /v1/clusters/{c}/namespaces             PUT/DELETE /v1/clusters/{c}/namespaces/{ns}
GET   /v1/operations?cluster=&state=          GET /v1/operations/{id}
POST  /v1/operations/{id}:cancel              GET /v1/audit?object=&actor=
POST  /v1/operations/{id}:approval-callback   signed body from the approval system

# orphans and the delete breaker
GET   /v1/orphans?cluster=&argocd_instance=   Applications in addons projects that no instance owns
POST  /v1/argocd-instances/{i}:reset-delete-breaker   admin

# login (the /auth routes answer 404 when auth.oidc is not set)
GET   /v1/me                                  the caller: subject, groups, roles, csrf_token (session only)
GET   /auth/login?return_to=                  starts a browser login; no login needed
GET   /auth/callback                          the provider sends the browser back here; no login needed
POST  /auth/logout                            ends the session of the cookie (needs the CSRF header)
```

Write rules: `If-Match` (ETag) on every write; the version must be `available` or `default` and fit the cluster's Kubernetes version (unknown version: versions with a range are refused); every `depends_on` addon needs at least one enabled instance; `PUT` and `DELETE` on an `IMPORTED` instance return `409 adopt first`; each write adds an audit row in the same transaction. A rollback is a `PUT` with an older version.

## 9. Flows

**Onboard** (`POST /v1/clusters {name, argocd_instance, argocd_endpoint?, auth}`). ArgoCD needs to know where the API server is (`argocd_endpoint`) and how to log in (`auth_strategy`), from the request or the inventory. The endpoint is independent of any bootstrap kubeconfig, so ArgoCD may use a private endpoint, gateway or proxy. The instance must be `active`.

| `auth_strategy` | Login material sent to ArgoCD | Bootstrap | Rotation |
|---|---|---|---|
| `serviceaccount-token` | JWT of a ServiceAccount the service creates (default `kube-system/argocd-manager`, `cluster-admin`; configurable) | yes | `:rotate-token` |
| `client-cert` | Cert and key, inline or a `CredentialStore` ref | no | `PUT .../argocd-auth` |
| `provided-token` | Bearer token, inline or a `CredentialStore` ref | no | `PUT .../argocd-auth` |
| `exec` | `execProviderConfig` or `awsAuthConfig` (cloud identity); the cluster maps ArgoCD's identity in its RBAC | no | none |

Steps, each idempotent (a retry continues from the first step not done):

1. With `inventory: <name>`, read env, provider, labels and endpoint from that inventory. Giving any of these 4 fields as well is `400`. With `inventory` empty or `builtin`, the request carries them. A later `POST` may change a cluster's inventory (audited). Every inventory interval (default 1 h) the leader lists each inventory: changed env, provider or labels are written (audit actor `inventory:<name>`); a different endpoint is not applied but noted in `inventory_note`; a cluster missing from the list gets `inventory_missing`. A failed list changes nothing. A re-read never onboards or offboards.
2. Only for `serviceaccount-token`: get an admin kubeconfig from the access provider (memory only; inline data only, one that names a file or a command is `422`), create the ServiceAccount, ClusterRoleBinding and long-lived token Secret, and read the token.
3. `POST /api/v1/clusters?upsert=true` on the ArgoCD instance with `argocd_endpoint` and the login material. The service never stores the material; ArgoCD keeps it in its cluster secret.
4. Create AppProject `addons-<cluster>`: this cluster as the only destination, catalog repos as the only sources. A project with this name and without the label `runtime-manager.io/managed-by=runtime-manager` belongs to someone else: `409`. This is checked before the row is written, and again right before this step.
5. Set `READY`; queue installs for addons whose `install_selector` matches the cluster labels (onboarding only). The cluster row says that the installs still wait, so a repeat call or the leader finishes them after a crash. The ones that failed are in the row too.

**Offboard** (`DELETE /v1/clusters/{c}`, an Operation, approval gate applies). `mode=orphan` (default) deletes every Application without cascade, so the objects stay on the cluster. It also cuts an addon uninstall that runs when the offboard starts: what that uninstall already deleted does not come back, and a part of the addon can stay. `mode=uninstall` removes each instance with its own `uninstall_policy`, in reverse `depends_on` order. When it has more cascade deletes than the delete breaker allows, it sends them over some minutes (section 13). An `IMPORTED` instance goes without cascade in both modes, because another tool still owns its objects. Then the service deletes the AppProject and the ArgoCD cluster records it made (`record_servers`). A record of someone else with the same name stays, and the last message names it. The message also names each server in `record_servers` where ArgoCD showed no record. An AppProject without the managed-by label stays, with every Application in it that has no such label. In a project with the label, an Application without it is never deleted: the offboard waits and names it. For `serviceaccount-token` it deletes this cluster's token Secrets, and the ServiceAccount when no other token Secret uses it, if the access provider still gives a kubeconfig. Otherwise it reports that the ServiceAccount stays. The row becomes `OFFBOARDED`; the name can be onboarded again. With `mode=orphan`, an Application that ArgoCD is still deleting gets a delete without cascade: ArgoCD then removes its cascade finalizer. After ArgoCD accepted one, the Operation sends no other. After "not found" or another error, the next pass sends it again when the Application is still there. This is the way out when an uninstall hangs on a cluster that is gone. `DELETE` also works on an `ONBOARDING` cluster, without approval. When `record_servers` is empty, the call ends the Operation itself in one transaction and does not call ArgoCD. `unfinished` marks such a cluster while it is `OFFBOARDING`, because a change of the ArgoCD `url` must empty its `record_servers` too. `records_forgotten` says that such a change emptied a list. The last message then tells the user to look in the old and in the new ArgoCD. `attempt` is a new uuid each time an onboard or an adopt call writes the row. The cluster lock ends with its database connection, and the call does not see that. So the save of `record_servers`, each delete of an old record after the create, the step before the project and the change to `READY` look at the row first and refuse another `attempt`. The call then changes nothing more in ArgoCD, and answers `409` with the record and the project that it may have left. A create or a delete that is already on its way can still arrive. A rotation, a login change, a refresh and an endpoint change make the same check before each delete of an old record and before they save the row. `:rotate-token` and this cleanup need the access provider to still reach the API server (a private or gateway path once the public endpoint is closed); otherwise the step is reported as skipped.

**Retire an ArgoCD instance.** `draining` refuses new onboarding; its clusters keep working. `DELETE` is refused while a cluster that is not `OFFBOARDED` uses it. To move a cluster in v1: offboard with `mode=orphan`, onboard elsewhere, adopt.

**Change the URL of an ArgoCD instance.** A changed `url` clears `token_ref` in the same transaction, and the old token is deleted after it, so a token never goes to a host that it was not checked against. `PUT .../credentials` stores each token under a new ref and saves the ref only when the row is still the one that the check used (`412` if not). When the instance has `READY` or `OFFBOARDING` clusters (an onboarding that never finished does not count), the new token must see the record of at least one of them, with its name and server, else `409`: in another ArgoCD everything looks uninstalled. Every ArgoCD can have a record at `https://kubernetes.default.svc`, so there the labelled project must exist too. `namespace` cannot change while a cluster that is not `OFFBOARDED` uses the instance: an onboarding and an adopt take a share lock on the instance row before the cluster row. An onboarding or an adopt that ran during a change of the url ends `409` and stays `ONBOARDING`. A rotation, a login change and an endpoint change check the url again right before the push, and answer `409`. An approved endpoint change stays `RUNNING` and the next pass tries again.

**Change endpoint or certificate.** `PATCH .../argocd-endpoint` runs inside the request and records an `update-endpoint` Operation whose params hold the old and new endpoint, never login material. It builds the login again, then writes the ArgoCD cluster record under the same name. ArgoCD contacts the API server before it saves a record, so a server it cannot reach fails the call and nothing changes. When `server` changes, the new record is created first, and then the old one is deleted by server URL. If that delete fails, the new endpoint is kept, the Operation fails and names the old record, and the same PATCH again finishes the cleanup. A server that another cluster already uses is refused (`409`). ArgoCD keys records by server, so someone else can have a record with the same name. Only a record at a server in `record_servers` is ours: the list of servers where the service made, or may have made, a record for this cluster. A server joins the list before the create is sent. It leaves the list when the record is deleted, or when the call that added it made no record: ArgoCD refused it, or a list shows none. ArgoCD leaves a record out of a list when the token may not read it, so an empty list alone never removes the server of a READY cluster, and nothing is deleted when the list does not show the record that was just saved. A record with the cluster's name at any other server is never replaced or deleted. At the target of a move it is `409`. At another server the change succeeds, and `last_error` names it with the prefix `cluster record: `. The hourly check looks again and clears or restores this text. When the answer to the create is lost, the service lists the records. If the new one is there, the change goes on. If the list works and does not show it, the call fails and the server leaves the list, so a record that ArgoCD saves later counts as someone else's: it is reported and never deleted. If the list fails too, or the process stops between the create and the write of the row, the server stays in `record_servers`, and no other cluster can use it. The reconciler ends an Operation that a crash left `RUNNING`. While `record_servers` has a server that is not the cluster's own, and no endpoint change runs, every pass compares the list with the records in ArgoCD. `last_error` then says that there are 2 records, or that the server is reserved without a record, and names the calls that end it: an endpoint change (an empty one too), `:rotate-token` or `PUT .../argocd-auth`. Each of them pushes the record again, deletes our records at the other servers and empties the rest of the list. Applications use `destination.name`, so none of them change. When `caData` or the client cert is a `CredentialStore` ref, the reconciler re-reads it every hour and pushes a changed value the same way, so certificate renewal needs no call. A cluster whose login was sent inline cannot be rebuilt this way; the reconciler then sets the cluster's `last_error` and asks for `PUT .../argocd-auth` with the material. A gated endpoint change (M3) needs a login built from refs only.

**Delete catalog entries.** Refused while any instance uses the addon, version or overlay. Deprecate first, move clusters off, then delete.

**Install or update.** Validate, write the row, increase `generation`, return an Operation. If an approval policy matches, the row is not written. The request and the row `rv` it saw wait in the Operation's params, and the Operation waits in `WAITING_APPROVAL`. On approval the owning service runs the same checks again on today's catalog. If they pass, it writes the row and moves the Operation to `RUNNING` in one transaction. If they fail, the Operation ends `FAILED` with the check's message. After every `depends_on` addon has a `HEALTHY` instance (an `IMPORTED` one counts as healthy: another tool runs it), the reconciler upserts the Application (chart, version, `valuesObject`, `releaseName`, `argocd` options, auto-sync with `selfHeal` and `prune`). A timeout (default 15 min) fails the Operation. It counts the time in which the reconciler works on the Operation: each pass that does adds the time since the last such pass, at most 2 intervals (`last_attempt_at` and `active_ms` on the row, not in the API). So an outage, a missing token or a time without a leader does not fail it.

**Approval.** The gate is polled every 2 minutes; `:approval-callback` answers at once. `rejected`, or `:cancel` while `WAITING_APPROVAL`, only ends the Operation. The row never moved, so the previous generation is still in force. The gate covers install, update, uninstall, adopt, namespace delete, offboard and endpoint change; onboarding is never gated.

**Uninstall.** Refused while another enabled addon depends on it. `cascade` deletes the objects too; `orphan` keeps them (for CRDs that hold user data). The row stays as `disabled`.

**Namespaces.** One `<cluster>-namespaces` Application from the `system-namespaces` addon. Each Namespace carries `Prune=false`, so removing it from the service stops management and never deletes a namespace with workloads.

**Import and adopt.** Import records caller-supplied data (chart, version, release name, namespace, values, often from the old repo or `helm get values`) and applies nothing. To adopt, the old owner removes its Application without cascade; the service creates the new one with auto-sync off and the same `releaseName`, and stops on `SharedResourceWarning` or any diff beyond tracking metadata. A clean diff turns auto-sync on and sets `MANAGED`.

**Drift and rotation.** ArgoCD fixes cluster drift; the reconciler upserts any Application that differs from the DB, but only one with the label `runtime-manager.io/managed-by=runtime-manager`. The service sets this label on every AppProject and Application it makes, whatever the driver does. An Application without it is never upserted or deleted: the instance shows it in `last_error`, and the Operation times out. When the AppProject of a READY cluster has no such label, nothing on that cluster is changed, and the cluster shows it in `last_error` with the prefix `project: `. `:rotate-token` runs onboarding steps 2 and 3 with a new token, then deletes the old one. The Kubernetes version is read from ArgoCD cluster info every hour; instances outside their range get the `incompatible` warning.

## 10. Catalog sources

`api` (default): admins write addons, versions and overlays through the API.

`git`: the service syncs a repo branch (default `main`, under an optional `path`) every `interval` (default 5 minutes) and on `POST /v1/catalog-sources/{name}:sync`. That call needs no login, ignores its body and returns `202`; the content always comes from git. The leader syncs one source at most once per 10 s; calls in between merge. URLs are `https://` (optional token) or `file://`. The first sync after a replica starts to lead reads the whole source, so a changed `path` or `url`, or new file rules after an upgrade, apply at once; later syncs read only what changed since the last revision. Rows that did not change are not written.

```
addons/<name>/addon.yaml
addons/<name>/versions/<version>.yaml
addons/<name>/overlays/<overlay>.yaml
```

Each file is the API body of `POST /v1/addons`, `.../versions` or `.../overlays` in YAML. The name comes from the path; a `name` or `version` field, if present, must match. Unknown fields and unknown files in an addon folder are errors. Git may set status `available`, `default`, `deprecated` or `blocked`; only the service sets `missing`.

Apply rules, per addon, all or nothing:

- An addon with any invalid file keeps its last good state; its error shows in `GET /v1/catalog-sources`.
- Each addon belongs to one source. An addon owned by the API or by another configured source is skipped and reported. An addon owned by a source that is no longer in the config (removed or renamed) is taken over by the source that holds its folder; the sync audit row names it.
- API writes to an addon owned by a configured catalog source are `409`, except 2 deletes that clean up what git removed: a version with status `missing`, and an addon whose versions are all `missing`. Both stay `409` while an instance uses them.
- An addon owned by a source that is no longer in the config is released: the API may change it, and the first API write makes `api` its source (and its overlays' source) in the same transaction.
- Present files are upserted. A version gone from git becomes `missing` (row kept). An overlay file gone from git is deleted. An addon folder gone from git keeps its row and its overlays; its versions become `missing`.
- A sync never changes an instance row. But an overlay is part of the values of every Application it matches, so changing or removing an overlay file changes those Applications at their next render.
- Nothing is uninstalled. Changes from git are not gated. Each sync that changed rows writes one audit row (actor `catalog:<source>`).

`system-namespaces` is a normal addon whose chart ships with each release.

## 11. Adapters

The core has no platform-specific code or wording. **Outbound adapters** implement `pkg/adapter` interfaces and are compiled in with `server.Run(server.With...(...))`; a private build imports the public module and adds its own. **Inbound API adapters** are separate services owned by a platform: they expose its API and call the public REST API, the only contract.

Each interface has a local default, a generic `http` adapter where it makes sense, and a public conformance test suite.

| Interface | v1 adapters | Selection |
|---|---|---|
| `CredentialStore` | `db` (AES-GCM, key from env or KMS), `k8s-secret` (only the namespaces listed in its config) | by ref prefix (`db://`, `k8s-secret://`) |
| `ClusterAccessProvider` | `inline`, `http` | per cluster |
| `ClusterAuthStrategy` | `serviceaccount-token`, `client-cert`, `provided-token`, `exec` | per cluster |
| `ArgoCDRegistry` | `builtin` | single |
| `ClusterInventory` | `builtin`, `http` | many; each cluster owned by one source; names unique |
| `CatalogSource` | `api`, `git` | many; each addon owned by one source |
| `Authenticator` | `oidc`, `static-token`, `session` | chain, first match wins |
| `Authorizer` | role mapping from groups | single |
| `EventSink` | `webhook` (HMAC-SHA256 over timestamp + body, at least once, event id) | fan-out; a failing sink never blocks others |
| `Driver` | `argocd-helm` (HTTP and OCI repos) | by `addons.type` |
| `ApprovalGate` | `none`, `http` | policy rules, first match wins |
| `SecretResolver` | none in v1 | extension point |

Adapters fetch or send data only. An inventory returns cluster details and a catalog source returns raw files and a revision; the core parses, validates, diffs and applies.

**Events.** An event row is written in the same transaction as the change: SQL triggers on the rows write most of them, so no code path can forget one, and the catalog sync writes its own.

| Type | When |
|---|---|
| `operation.waiting_approval`, `.running`, `.succeeded`, `.failed`, `.superseded`, `.cancelled` | an Operation is created or changes state (a reject is `failed`, with "rejected by ..." in `message`) |
| `cluster.onboarded`, `cluster.offboarded` | `ONBOARDING` to `READY`; any state to `OFFBOARDED` |
| `cluster.inventory_missing` | the cluster is gone from its inventory |
| `instance.health_changed` | the ArgoCD health of an instance changed |
| `breaker.tripped`, `breaker.reset` | the delete breaker of an ArgoCD instance |
| `orphan.found` | a new orphan row |
| `catalog.synced`, `catalog.sync_failed` | a sync changed rows; a sync error text changed |

The body is `{id, type, time, subject: {kind, key}, data}`. `data` holds ids, names, states, `message`, generations and an API `path`; never values, params or login material. Each sink takes the types that start with one of its `types` (empty: all).

Delivery: the leader fans out each new event once, one delivery row per matching sink, so a transaction that commits late is never skipped. Each delivery is sent on its own: `2xx` is delivered; anything else retries after `10s * 2^attempts` (max 1 h); 24 h after the event it is `DEAD`. A sink added later gets only new events; deliveries of a removed sink are deleted. Events are deleted 7 days after they happen when no delivery is `PENDING`. A webhook carries `X-Event-Id`, `X-Event-Type`, `X-Event-Timestamp` and `X-Event-Signature: sha256=<hex HMAC-SHA256 of "<timestamp>.<body>">`, the scheme of the `http` approval gate.

The ArgoCD token per instance is scoped to the service's own objects:

```
p, role:runtime-manager, clusters,     create|get|update|delete, *,        allow
p, role:runtime-manager, projects,     create|get|update|delete, addons-*, allow
p, role:runtime-manager, applications, *,                 addons-*/*, allow
```

## 12. UI

The UI (React + Vite + TypeScript, built into the binary) has 5 pages: clusters with onboarding, cluster detail, install or upgrade (form from the JSON Schema, YAML only for free-form, required Secrets, preview), Operation detail, and admin (catalog, overlays, ArgoCD instances).

Login: server-side OIDC (code + PKCE), HttpOnly `SameSite=Lax` session cookie stored in Postgres, CSRF header on changes; bearer tokens for scripts and services.

- Session limits: a session ends 12 h after login (`session_max_age`) or after 2 h without a request (`session_idle_timeout`), whichever comes first. Groups are read once, at login. No refresh token is kept. The database holds only the SHA-256 of the session id.
- CSRF rule: a change (`POST`, `PUT`, `PATCH`, `DELETE`) made with the session cookie needs the header `X-CSRF-Token` equal to `csrf_token` from `GET /v1/me`, else `403`. When the request has an `Origin` header, it must equal `external_url`, else `403`. A request with an `Authorization` header never uses the cookie.

There is no CLI. Scripts call the REST API with a bearer token.

## 13. Errors and safety

| Failure | Behaviour |
|---|---|
| ArgoCD instance down | That worker retries with backoff (max 5 min); its clusters show `UNKNOWN`; writes are still accepted and queued, and the time of the outage does not count for the timeout of an Operation |
| ArgoCD answers with its own error for one cluster | Only the instances of that cluster show `UNKNOWN`; the other clusters go on; when every cluster fails, it counts as ArgoCD down |
| ArgoCD answers with its own error for one Application | It shows on that instance, and its Operation fails after the timeout; everything else goes on |
| ArgoCD does not answer in time about one Application (it waits for the cluster) | One read of the project tells if ArgoCD is down. If not, it is as the row above, and the cluster gets no more creates or updates in this pass |
| ArgoCD instance without a token | No worker runs and no call goes out; Operations stay `RUNNING` with a message that names the missing token; a call that needs ArgoCD is `422` and changes nothing |
| Two writers | `If-Match` refuses stale writes; a newer `PUT` supersedes the running Operation |
| Replica crash | Another replica takes the lock and continues |

Delete guards: an Application is deleted only by an explicit uninstall or offboard Operation; an unknown Application in `addons-*` is reported as `orphan` and left alone; above 10 cascade deletes per minute per instance the reconciler stops and alerts, and an admin resets the breaker. The offboard of one cluster does not trip the breaker alone. It uses at most 9 of the 10 and waits for the next minute, so one uninstall on another cluster in that minute works too. Offboards of 2 clusters with more than 10 deletes together trip it. The count of the last minute is in the memory of the leader: after a leader change a waiting offboard goes on at once.

Kubeconfigs stay in memory; stored credentials are never returned; logs mask tokens. The `server` and `proxy_url` of a cluster and the `url` of an ArgoCD instance are shown to viewers, so a new or changed one with a user, a password, a query or a fragment is `422`. An approval rule with an unknown kind stops the start.

## 14. Running, testing, release

- One YAML config file, secrets from env vars. Postgres is the only dependency; migrations are numbered SQL files in the binary. Installed with the project's Helm chart.
- `/healthz`, `/readyz` and `/metrics` on a separate port: reconcile duration, Operations by state, ArgoCD errors per instance, orphans. Optional OpenTelemetry.
- Stack: Go (stdlib `net/http`, `pgx`, `go-oidc`, `client-go`), React + Vite in `web/`, chart in `charts/`.
- Tests: unit, one conformance suite per adapter, integration (Postgres, fake ArgoCD API), Vitest, and kind e2e (one ArgoCD cluster, 2 targets) covering every flow in section 9.
- GitHub Actions on every PR. Release `vX.Y.Z`: image and charts (OCI) to `ghcr.io/zufardhiyaulhaq/`.

## 15. Decisions and rejected options

| Decision | Rejected | Reason |
|---|---|---|
| Postgres holds per-cluster state | Git or a Git server | Writes in seconds, no merge queue; the audit log keeps history |
| `destination.name` in every Application | `destination.server` | An endpoint change edits one cluster record |
| One plain Application per instance | ApplicationSet with a generator | A bad generator result can delete addons on many clusters at the same time |
| ArgoCD API only | Kubernetes API of the ArgoCD cluster | One scoped credential per instance; ArgoCD RBAC applies |
| Secret values out of scope | ESO, plugin, or values | Values leak into ArgoCD; the others add a dependency everywhere |
| REST + OpenAPI | Proto with gRPC + REST | The UI and most users want REST; gRPC fits an inbound adapter |
| No rollout waves, no rollback endpoint | Waves and a rollback call | One write path; bulk work is a script |
| No CLI | A CLI | The REST API and the OpenAPI spec are enough |

## 16. Open questions

1. Final project name, before the first public push.
