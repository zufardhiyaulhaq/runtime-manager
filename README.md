# runtime-manager

runtime-manager is one service, with an HTTP API, that onboards Kubernetes clusters to ArgoCD and manages the addons on them. You register your ArgoCD instances and a catalog of approved addon versions. Then one call onboards a cluster, and the API installs, upgrades, reconfigures and uninstalls addons on many clusters across many ArgoCD instances. It tracks the version and health of every addon. Every outside system (login, credential storage, cluster access, chart driver) is behind a public adapter interface, so you can plug in your own without a fork.

Design: [docs/design/2026-12-08-runtime-manager-design.md](docs/design/2026-12-08-runtime-manager-design.md). How to contribute: [CONTRIBUTING.md](CONTRIBUTING.md).

## ArgoCD permissions

runtime-manager calls the ArgoCD API with one token per ArgoCD instance. Give that token's account this policy (`argocd-rbac-cm`, `policy.csv`). It is the policy the e2e test uses (`test/e2e/setup.sh`):

```
p, role:runtime-manager, clusters, create, *, allow
p, role:runtime-manager, clusters, get, *, allow
p, role:runtime-manager, clusters, update, *, allow
p, role:runtime-manager, clusters, delete, *, allow
p, role:runtime-manager, projects, create, addons-*, allow
p, role:runtime-manager, projects, get, addons-*, allow
p, role:runtime-manager, projects, update, addons-*, allow
p, role:runtime-manager, projects, delete, addons-*, allow
p, role:runtime-manager, applications, *, addons-*/*, allow
g, runtime-manager, role:runtime-manager
```

The account also needs an API key: `accounts.runtime-manager: apiKey` in `argocd-cm`.

Why each part is needed:

- `clusters` on `*`: runtime-manager finds cluster records with a list (`GET /api/v1/clusters`, or `?server=`; it filters names itself, because ArgoCD's `?name=` filter returns only the first match), creates and updates them at onboarding and on every login change, and deletes them by server URL when an endpoint changes or a cluster is offboarded.
- `projects` on `addons-*`: each cluster gets its own AppProject, `addons-<cluster>`.
- `applications` in `addons-*`: each addon is an Application in its cluster's project.

A token without `clusters, get` does not get an error from the list call. ArgoCD returns an empty list, so runtime-manager sees every cluster as missing.

## Auth config is stored

The `auth.config` of a cluster (onboarding and `PUT argocd-auth`) is stored in the database. Never put a secret in it. Send a token or key as `material` (used in memory only, never stored), or put it in a credential store and send its ref (`token_ref`, `client_cert_ref`, `ca_ref`). Each strategy accepts only its own fields: an unknown field, or a config that is not a JSON object, is refused with 422 before anything is stored.

The `exec` strategy stores `exec_provider_config` as it is, `env` included. So `env` must not hold secrets either: let the command read them from where it runs.

## Login

People log in with a browser through an OpenID Connect provider. Scripts and services use a bearer token: a static token, or a JWT from the same provider. Login is off until you add `auth.oidc`.

```yaml
external_url: https://rm.example.com   # how browsers reach the service: scheme://host[:port], no path
auth:
  oidc:
    issuer: https://idp.example.com    # exactly as the iss claim of the tokens
    client_id: runtime-manager
    client_secret_env: RM_OIDC_SECRET  # optional; leave it out for a public client
    scopes: [openid, email, profile, groups]   # default; must hold openid
    audiences: [runtime-manager]       # accepted aud of bearer JWTs; default [client_id]
    subject_claim: email               # default; the subject is user:<value>
    groups_claim: groups               # default
    session_max_age: 12h               # default
    session_idle_timeout: 2h           # default; not longer than session_max_age
```

`external_url` must be set when `auth.oidc` is set. A default port is dropped (`:443` for `https`, `:80` for `http`), and the scheme and host are put in lower case, so the value is the same as the `Origin` header a browser sends and the redirect URI is the same every time. With `https`, the cookies are `Secure` and their names start with `__Host-`.

### Set up the provider

- Add the redirect URI `<external_url>/auth/callback`, for example `https://rm.example.com/auth/callback`.
- Allow the scopes in `scopes`.
- Put the `groups` claim (or your `groups_claim`) in the **ID token**. The login reads groups only from the ID token. The roles in `auth.roles` map these groups.
- When `subject_claim` is `email`, a token with `email_verified: false` is refused.
- For bearer JWTs from scripts: the token's `aud` must be one of `audiences`. Give the client of the script that audience at the provider.

### How a login works

1. The browser opens `GET /auth/login?return_to=/some/path`. `return_to` is optional, and it must be a path on this service; anything else goes to `/`.
2. The service sends the browser to the provider (code flow with PKCE S256). The provider sends it back to `/auth/callback`.
3. The service checks the ID token, makes a session, sets the session cookie (`rm_session`, or `__Host-rm_session` with `https`) and sends the browser to `return_to`.

A started login is kept for 10 minutes, in its own cookie (`rm_login_<8 hex characters>`, or `__Host-rm_login_<...>` with `https`). So several tabs of one browser can log in at the same time.

About 10 000 started logins are kept. When there are 10 000, a new one drops the oldest one. So a flood of started logins cannot lock users out. But a login started during a very fast flood may be dropped, and then the user must start it again. The limit is soft: starts do not wait for each other, so for a moment there can be a few more rows than 10 000 (at most one more per start that runs at the same time).

### Session rules

- A session ends 12 hours after login (`session_max_age`), or after 2 hours with no request (`session_idle_timeout`).
- Groups are read once, at login. To get new groups, log in again. A new login in the same browser ends its old session.
- No refresh token is kept. The database keeps only the SHA-256 of the session id.
- `POST /auth/logout` ends the session and clears the cookie (`204`). It needs the CSRF header, like every change.

### CSRF rule

A change (`POST`, `PUT`, `PATCH`, `DELETE`) made with the session cookie needs the header `X-CSRF-Token`. Its value is `csrf_token` from `GET /v1/me`. Without it, or with a wrong value, the answer is `403`. When the request has an `Origin` header, it must be `external_url`, else the answer is `403`.

A request with an `Authorization: Bearer ...` header (the word `Bearer` in any case) never uses the cookie. So a bad bearer token with a good cookie gets `401`. Another `Authorization` scheme, such as `Basic` from an auth proxy in front of the service, does not hide the cookie; the CSRF rule above still applies to it.

### Login order

The service tries these in order, and the first one that knows the request wins: the Authenticators added with `server.WithAuthenticator`, then provider JWTs, then static tokens, then the session cookie. A JWT from our issuer that fails a check gets `401`; it is not passed on to the static tokens.

### When the provider is down

The service starts anyway. It tries the provider again every 30 seconds, on every replica. Until it works, `/auth/login` answers `503` and JWTs from the provider get `401`. Static tokens and existing sessions still work. `/readyz` does not wait for the provider.

### When login is off

With no `auth.oidc`, `GET /auth/login` and `GET /auth/callback` answer `404`. `POST /auth/logout` answers `401` without a credential, and `404` with one. `GET /v1/me` works with a bearer token.

### End the sessions of a user

There is no API for it. Run this SQL in the service's database:

```sql
DELETE FROM sessions WHERE subject = 'user:<email>';
```

### Metrics

- `runtime_manager_logins_total{result="ok"|"failed"}`: finished browser logins. `failed` also counts failed attempts by anyone, with no login (a bad callback URL, a start while the provider is down), so do not alert on it alone.
- `runtime_manager_sessions_active`: live sessions. The leader counts them every minute. Only the leader counts it; other replicas show 0. Use max() across replicas. The leader also deletes the old sessions and started logins every hour.
- `runtime_manager_oidc_ready`: 1 once this replica reached the provider, else 0. It stays 0 when login is off.

## UI

The service has a web UI at `/` when it is built with it (`make build`; a plain `go build` gives a page that says "UI not built: run make web"). The UI uses the same API and the same roles. It runs in the browser with the session cookie only: it never asks for a token, a kubeconfig, a key or a password.

| Page | What it does |
|---|---|
| Overview (`/`) | Counts of clusters, instances and operations, the last operations and the last audit rows. |
| Clusters (`/clusters`) | The list of clusters. Admins onboard a cluster here, from an inventory or by hand with credential refs. |
| Cluster (`/clusters/<c>`) | Tabs: Instances, Namespaces (read only), Capabilities, Operations, Activity, Orphans. Operators install and uninstall here. Admins rotate the token and offboard. |
| Install (`/clusters/<c>/install`, `/clusters/<c>/instances/<n>`) | A form made from the version's values schema. Preview shows the merged values, the ArgoCD Application and the Secrets it needs. The same page upgrades an instance and changes its values. |
| Operations (`/operations`, `/operations/<id>`) | The operations, with filters. One operation shows its state, gate and message. A waiting one can be cancelled. |
| Admin: Catalog, ArgoCD, Sources (`/admin/...`) | Admins change the addons that came from the API (git addons are read only), add an ArgoCD instance, reset its delete breaker, and see the catalog sources and inventories. |

Roles come from `auth.roles`, as for the API:

- **viewer** sees every page, with no write button.
- **operator** also installs, upgrades, changes values, uninstalls and cancels operations.
- **admin** gets everything, and the Admin section.

The server checks every call; the UI only hides what would fail.

Login: the UI needs browser login, so set `auth.oidc` and `external_url` (see [Login](#login)). `external_url` must be the address people open in the browser. Without `auth.oidc`, the UI says "Browser login is not configured on this server".

These stay API only: login material pasted in the browser (the UI sends refs only), onboarding with `client-cert` or `exec` auth, ArgoCD credentials, delete and drain of an ArgoCD instance, endpoint change, `argocd-auth` changes, import and adopt, and namespace edits.

## Develop the UI

The UI is in `web/` (React, Vite, TypeScript). It needs Node 24 (`web/.node-version`). npm never runs package scripts here: use `npm ci --ignore-scripts`.

1. Run the server on `:8080` with `external_url: http://localhost:5173` and `auth.oidc`, so the login returns to Vite. Add `http://localhost:5173/auth/callback` as a redirect URI at the provider.
2. In `web/`, run `npm ci --ignore-scripts`, then `npm run dev`. Vite serves the UI on `http://localhost:5173` and sends `/v1` and `/auth` to `http://localhost:8080`.

Other commands:

| Command | What it does |
|---|---|
| `make web` | Builds the UI into `internal/ui/dist` (git ignored). |
| `make build` | `make web`, then `go build -tags ui`: one binary with the UI in it. |
| `npm test` (in `web/`) | The unit tests (Vitest). |
| `npm run lint` (in `web/`) | ESLint, the Prettier check and `tsc`. |
| `npm run gen:api` (in `web/`) | Makes `web/src/api/schema.d.ts` from `api/openapi.yaml`. `make generate` runs it, and CI fails when the file is not up to date. |
| `make e2e` | The kind e2e. It builds the UI and runs a browser test (Playwright, Chromium, with an axe check) as the subtest `TestE2EUI`. Set `RM_E2E_SKIP_UI=1` to skip only that subtest. On a failure, the traces and the report are in `web/e2e-results/`. |

## Approval

A change can wait for a person to approve it before it runs. You set this in the config file. Onboarding is never gated, and neither are the installs it queues from `install_selector`.

```yaml
approval:
  poll_interval: 2m              # how often a waiting change asks its gate (default 2m)
  callback_base_url: ""          # builds the callback_url sent to a gate; empty means none is sent
  gates:
    - {name: change-board, type: http, url: https://approvals.example.com/api, secret_env: RM_APPROVAL_SECRET, token_env: RM_APPROVAL_TOKEN}
  rules:
    - {kinds: [install, update, uninstall, adopt], env: [prod], cluster_selector: {tier: critical}, addons: [], categories: [], gate: change-board}
reconcile:
  max_cascade_deletes_per_minute: 10   # default 10
  orphan_scan_interval: 1h             # default 1h
```

The first rule that matches a change picks its gate. An empty list matches everything, and `cluster_selector` needs every label it lists. A rule with `gate: none` means "not gated", so you can exempt a case before a wider rule. A rule that names a gate that is not defined stops the server at start. So does an `http` gate whose `secret_env` variable is empty or unset. Secrets are never in the file: `secret_env` and `token_env` name environment variables.

### The http gate

runtime-manager talks to your approval service in 3 calls.

- **Request.** `POST <url>` with a JSON body `{operation_id, kind, cluster, instance, actor, approval_ref, summary, callback_url}`. The answer is `{"ref": "<ticket id>"}`. If `token_env` is set, the call carries `Authorization: Bearer <token>`.
- **Status.** `GET <url>/<ref>` answers `{"state": "pending" | "approved" | "rejected", "message": "..."}`. runtime-manager asks every `poll_interval`.
- **Callback (optional).** Your service can answer sooner by calling `POST /v1/operations/{id}:approval-callback` with `{ref, state, message}`. The call needs no bearer token. Its signature is its login. Send 2 headers: `X-Approval-Timestamp` (Unix seconds) and `X-Approval-Signature: sha256=<hex>`, where the hex is the HMAC-SHA256 of `"<timestamp>.<body>"` with the gate secret. A timestamp more than 5 minutes from the server clock is refused.

A private build can add its own gate with `server.WithApprovalGate`. A gate with the same name replaces the built-in or configured one.

### A change that waits

A gated write answers `202` with an Operation in `WAITING_APPROVAL`. Until a decision comes, nothing changes: the instance keeps its version, values and ETag, and ArgoCD gets no new or changed Application.

Some writes answer `202` whether they are gated or not: `DELETE` of an instance, offboard (`DELETE /v1/clusters/{c}`) and `:adopt`. The status code does not tell you that the change waits, so always read the Operation's `state`: `WAITING_APPROVAL` means it waits for a decision, `RUNNING` means it started. `DELETE` of an instance also has 2 body shapes: not gated, the body is the Operation itself; gated, it is `{"instance": ..., "operation": ...}` with the current row, unchanged.

- **Approved** (by poll or callback): the change runs like any other write, and the Operation ends `SUCCEEDED` or `FAILED`.
- **Rejected**: the Operation is `FAILED` with "rejected by `<gate>`: `<message>`". Nothing changed, so there is nothing to undo.
- **Cancel**: `POST /v1/operations/{id}:cancel` (the same role as the write) answers `200` with the Operation in `CANCELLED`.

The callback answers `204` when it is taken, `401` for a bad signature or a ref that is not the Operation's, `404` for an unknown Operation, `409` when the Operation no longer waits, and `503` with `Retry-After` when the server is busy (send it again).

## Inventories

An inventory is an outside list of clusters, such as a CMDB. runtime-manager reads env, provider, labels and the ArgoCD endpoint of a cluster from it, so you do not type them twice.

```yaml
inventories:
  - {name: cmdb, type: http, url: https://cmdb.example.com/rm, token_env: RM_CMDB_TOKEN, interval: 1h}
```

An inventory name is a DNS label and is used once; `builtin`, `inline` and `api` are reserved. `interval` is how often the leader reads the inventory again (default `1h`). `token_env` is optional. A private build can add its own inventory with `server.WithClusterInventory`; a config entry uses it by putting the inventory's `Name()` in `type` (with no `url` or `token_env`).

### Onboard from an inventory

Send `inventory` in `POST /v1/clusters` and leave out `env`, `provider`, `labels` and `argocd_endpoint`:

```json
{"name": "c1", "inventory": "cmdb", "argocd_instance": "a1", "auth": {"strategy": "serviceaccount-token"}, "access": {"kubeconfig": "..."}}
```

runtime-manager asks the inventory for the cluster before it writes anything.

- Any of the 4 fields sent as well: `400`. The inventory owns them.
- An inventory that is not in the config, or that does not know the cluster: `422`.
- An inventory that is down, or that gives a bad answer (another name, labels that are not valid Kubernetes labels, no `endpoint.server`): `502`, and no cluster row is written.
- `inventory` empty or `builtin`: the request gives the 4 fields, as before. Labels must be valid Kubernetes labels on this path too (`422`).

The cluster shows its inventory in `inventory` (`builtin` when the request gave the fields). A later `POST` may move a `READY` cluster to another inventory, or bring newer env, provider and labels from its inventory, when its endpoint and login stay the same. That `POST` answers `200` and writes an audit row (`set-inventory`). A different endpoint is `409`: change it with `PATCH /v1/clusters/{c}/argocd-endpoint`. Cluster names stay unique across all inventories.

### The re-read

Every `interval`, and once when a replica starts to lead, the leader lists each inventory. For each `READY` or `ONBOARDING` cluster that the inventory owns:

- **Changed env, provider or labels** are written. The cluster's ETag changes, the workers render its Applications again, and an audit row is written with actor `inventory:<name>` and action `inventory-update`.
- **A different endpoint** is not applied, because a move needs a new login. The cluster gets `inventory_note`: `inventory reports endpoint <server>; move it with PATCH /v1/clusters/<name>/argocd-endpoint`. The note goes away when the endpoints match again.
- **A cluster that is not in the list** gets `inventory_missing: true` and one `cluster.inventory_missing` event. Nothing else changes: it is not offboarded. The flag goes away when the cluster is back.
- **An entry that fails the checks** (for example a bad label) is skipped. The cluster stays as it is, and the reason is in `errors` of the inventory status.

A re-read never onboards or offboards a cluster, and never touches clusters of other inventories or clusters that are `OFFBOARDING` or `OFFBOARDED`. A failed list changes no cluster. A list with a cluster without a name, or with one name twice, counts as a failed list.

`GET /v1/inventories` shows each inventory with `type`, `last_attempt_at`, `last_success_at`, `error` (empty after a good re-read) and `errors` (per cluster). `revision` is always empty for an inventory.

### The http inventory

Your system answers 2 GET calls. When `token_env` is set, each call carries `Authorization: Bearer <token>`. Each call has a 10 second timeout, and a redirect is not followed.

- `GET <url>/clusters/<name>` answers one cluster object. `404` means the inventory does not know the cluster.
- `GET <url>/clusters` answers `{"clusters": [<cluster object>, ...]}`. An answer without the `clusters` list (for example `{}` from a wrong URL) is a failed `List`, not an empty list, so it marks no cluster missing.

```json
{"name": "c1", "env": "prod", "provider": "cloud-a", "labels": {"team": "payments"},
 "endpoint": {"server": "https://10.0.0.10:6443", "ca_data": "<base64 PEM>", "server_name": "api.c1.example.com", "proxy_url": "http://proxy.example.com:3128"}}
```

`name` and `endpoint.server` are required; `ca_data`, `server_name` and `proxy_url` are optional. There is no `insecure` flag: runtime-manager always checks TLS. Other fields are ignored. Any answer other than `2xx` is a failure, and the error names the URL and the status code, never the body. The same protocol is in `api/openapi.yaml` under `x-inventory-http-protocol`.

## Access providers

An access provider gives runtime-manager the admin kubeconfig of a cluster, for a login that needs one (for example `serviceaccount-token`). A cluster names its provider in `access.provider`. The default is `inline`: the kubeconfig comes in the request, or from `access.kubeconfig_ref`.

Add an `http` provider in the config. `name` is a DNS label, unique, and not `inline`. `token_env` names an env var that holds the bearer token.

```yaml
access_providers:
  - name: vault-kc
    type: http
    url: https://access.example.com/api
    token_env: ACCESS_TOKEN
```

A private build may add its own with `server.WithAccessProvider`. A config entry then names it in `type`. An unknown `type` stops the server at start.

### The http access provider

Your system answers 1 call. When `token_env` is set, it carries `Authorization: Bearer <token>`. The call has a 10 second timeout, and a redirect is not followed.

`POST <url>/kubeconfig`

```json
{"cluster": {"name": "c1", "env": "prod", "provider": "cloud-a", "labels": {"team": "payments"},
 "endpoint": {"server": "https://10.0.0.10:6443", "ca_data": "<base64 PEM>"},
 "access_config": {"kubeconfig_ref": "db://kubeconfigs/c1"}}}
```

The answer is `{"kubeconfig": "<base64>"}`. `404` means there is no kubeconfig for this cluster, and the onboarding fails with `422`. `access_config` is what the cluster stores for access: today only `kubeconfig_ref`, when the onboard request gave one. The request never holds the kubeconfig of the onboard request, the auth config or any login material. The answer is kept in memory, is never stored and is never logged. Any answer other than `2xx` is a failure, and the error names the URL and the status code, never the body. The same protocol is in `api/openapi.yaml` under `x-access-http-protocol`.

## Git catalog

The catalog of addons, versions and overlays can live in git instead of in API calls. runtime-manager reads it and writes it to the database. Git changes are not gated, like API catalog changes.

```yaml
catalog_sources:
  - name: platform
    type: git
    url: https://git.example.com/platform/catalog.git
    branch: main            # default main
    path: catalog           # the folder in the repository; default "" (the root)
    token_env: CATALOG_TOKEN  # optional; sent as the basic-auth password
    interval: 5m            # default 5m
```

A source name is a DNS label and is used once; `builtin`, `inline` and `api` are reserved. `url` is `https://` or `file://`. `file://` is for tests and local use: it runs the `git` binary, so git must be installed (the container image has no git). A private build can add its own source with `server.WithCatalogSource`; a config entry uses it by putting the source's `Name()` in `type`.

### Layout

```
<path>/addons/<addon>/addon.yaml
<path>/addons/<addon>/versions/<version>.yaml
<path>/addons/<addon>/overlays/<overlay>.yaml
```

Each file is the body of the matching API call in YAML: `POST /v1/addons`, `POST /v1/addons/{a}/versions` and `POST /v1/addons/{a}/overlays`. The name comes from the path. A `name` (or `version`) field may be left out; when it is there, it must match the path.

```yaml
# addons/ingress/addon.yaml
target_namespace: ingress
category: networking
---
# addons/ingress/versions/4.11.0.yaml
artifact: {repo_url: https://charts.example.com, chart: ingress, target_revision: 4.11.0}
status: default
default_values: {replicas: 2}
---
# addons/ingress/overlays/prod.yaml
selector: env=prod
priority: 10
values: {replicas: 3}
```

(The `---` lines only split the example; each file holds one document.)

A version may use status `available`, `default`, `deprecated` or `blocked`. `missing` is set only by runtime-manager. Files outside `addons/<addon>/` are ignored.

### How a sync applies the files

Each addon is applied on its own, all or nothing:

- **A broken addon folder** keeps its last good state, and its error shows in `errors` of the source status. A broken folder has any of: bad YAML, a YAML anchor or alias (`&x`, `*x`), an unknown field, an unknown file (for example `notes.txt` or `x.yml`), a name that does not match the path, status `missing`, 2 default versions, no `addon.yaml`, or a value the API would refuse with `422`. The other addons still apply.
- **An addon that the API or another configured source owns** is skipped, and its error says `owned by <owner>`.
- **An addon of a source that is no longer in the config** (you removed or renamed the source) is taken over: its source, and the source of its overlays, become this source. The audit row of the sync names it under `taken_over`, with the old owner. So renaming a source in the config moves its addons to the new name on the first sync.
- **Present files** are written when they differ from the database. A file that did not change is not written again, so its ETag stays.
- **A version that is gone from git** becomes `missing`. Its row stays, so running instances keep working and render as before. A `missing` version takes no new installs. When the file comes back, the version gets its status from the file again.
- **An overlay that is gone from git** is deleted.
- **An addon folder that is gone from git** keeps its addon row and its overlays; all its versions become `missing`.

A sync never changes an instance row and never uninstalls anything. But an overlay is part of the values of every running Application it matches: changing or removing an overlay file changes the values of those Applications at their next render. A removed addon folder keeps its overlays, so its running Applications keep their values. Each sync that changed rows writes one audit row (actor `catalog:<source>`, action `sync`, object `catalog_source/<source>`, with the revision and the changed addons) and one `catalog.synced` event.

An addon that a configured source owns can only change in git. The API answers `PATCH` or `DELETE` on the addon, and any write to its versions or overlays, with `409`: `addon <a> is owned by catalog source <s>; change it in git`. 2 deletes are allowed, to clean up what git removed:

- `DELETE` of a version whose status is `missing`.
- `DELETE` of the addon when all its versions are `missing` (for example, its folder is gone from git) or it has no versions. Its versions and overlays go with it.

Both still answer `409` while an instance uses what they would delete.

An addon of a source that is no longer in the config is released: the API may change it. The first API write to it (to the addon, a version or an overlay) makes `api` its source, and the source of its overlays, in the same transaction. From then on it is an API addon, and a source that later holds the same addon folder skips it.

### When it syncs

The leader syncs each source when it starts to lead, then every `interval`. The first sync after it starts to lead reads the whole source, so a change of the source config (a new `path`, or a `url` of a mirror with the same commits) or of the file rules after an upgrade is applied at once, not only at the next commit. Rows that did not change are not written. Later syncs ask only for what changed since the last revision. To sync sooner, point a git webhook at:

```
POST https://<runtime-manager>/v1/catalog-sources/<source>:sync
```

It needs no token and ignores the body: the content always comes from git. It answers `202`, or `404` for an unknown source. The leader runs at most one sync of a source every 10 seconds; calls in between merge into one sync at the end of the 10 seconds.

A failed fetch changes no catalog row. An empty or missing catalog folder (or branch) is a failed fetch too, and so is a folder that has files but no `addons/<addon>/` folder (error `no addons/<addon>/ folder under the source path`). So a wrong `path`, or a commit that moves the folder, cannot mark the whole catalog `missing` or delete its overlays: the last good state stays. `GET /v1/catalog-sources` shows each source with `type`, `revision` (the last one applied), `last_attempt_at`, `last_success_at`, `error` (empty after a good sync) and `errors` (per addon). A failed fetch keeps `errors` from the last good sync. A `catalog.sync_failed` event is written when the error or the addon errors change and something fails, not on every attempt.

## Events

runtime-manager can tell other systems what happens in it. Each change writes an event in the same database transaction as the change, so no event is lost and none is sent for a change that did not commit. The leader sends the events to the sinks in the config file.

```yaml
events:
  interval: 5s                   # how often the leader sends new events (default 5s)
  sinks:
    - {name: alerts, type: webhook, url: https://hooks.example.com/rm, secret_env: RM_HOOK_SECRET, types: [operation.failed, breaker.]}
    - {name: audit-bus, type: webhook, url: https://bus.example.com/in, secret_env: RM_BUS_SECRET}   # no types: every event
```

A sink name is a DNS label and is used once; `builtin`, `inline` and `api` are reserved. `types` is a list of prefixes: `operation.` matches every operation event, and an empty list matches all of them. A `webhook` sink needs an `http` or `https` `url` and a `secret_env` that is set. A private build can add its own sink with `server.WithEventSink`; a config entry uses it by putting the sink's `Name()` in `type` (with no `url` or `secret_env`). An added sink that no entry names gets nothing.

### Event types

| Type | Subject | When |
|---|---|---|
| `operation.waiting_approval`, `.running`, `.succeeded`, `.failed`, `.superseded`, `.cancelled` | `operation`, the id | an Operation is created or changes state. A rejected change is `operation.failed` with "rejected by ..." in `message`. |
| `cluster.onboarded` | `cluster`, the name | a cluster goes from `ONBOARDING` to `READY` |
| `cluster.offboarded` | `cluster`, the name | a cluster becomes `OFFBOARDED` |
| `cluster.inventory_missing` | `cluster`, the name | its inventory no longer lists the cluster |
| `instance.health_changed` | `instance`, `<cluster>/<instance>` | the health of an instance changes |
| `breaker.tripped`, `breaker.reset` | `argocd_instance`, the name | the delete breaker of an ArgoCD instance trips or is reset |
| `orphan.found` | `orphan`, `<argocd>/<project>/<app>` | a new orphan Application is found |
| `catalog.synced`, `catalog.sync_failed` | `catalog_source`, the name | a catalog sync changed rows, or its error changed |

### The webhook

Each event is one `POST <url>` with this body:

```json
{"id": "0b6f5d1c-...", "type": "operation.failed", "time": "2026-12-11T08:00:00Z",
 "subject": {"kind": "operation", "key": "0b6f5d1c-..."},
 "data": {"id": "...", "kind": "install", "cluster": "c1", "instance": "web", "state": "FAILED", "message": "...", "target_generation": 3, "actor": "alice", "path": "/v1/operations/..."}}
```

`data` holds ids, names, states, a message, generations and the API `path` of the object. It never holds values, operation params, tokens or other secrets. The `message` of an operation event may include ArgoCD's error text, and it is cut to 1000 characters; the Operation keeps the full message. Read the object at `path` when you need more.

The call has 4 headers:

- `X-Event-Id`: the event id. The same event can come more than once, so drop an id you already have.
- `X-Event-Type`: the event type.
- `X-Event-Timestamp`: Unix seconds when the call was signed.
- `X-Event-Signature`: `sha256=<hex>`, the HMAC-SHA256 of `"<timestamp>.<body>"` with the sink secret. It is the same scheme as the `http` approval gate.

To check a call, use the raw body as it came, before you parse it:

```go
mac := hmac.New(sha256.New, secret)
mac.Write([]byte(r.Header.Get("X-Event-Timestamp") + "."))
mac.Write(body)
want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
ok := hmac.Equal([]byte(want), []byte(r.Header.Get("X-Event-Signature")))
```

Also refuse a timestamp that is far from your clock (for example more than 5 minutes), so an old call cannot be sent again. A retry is signed again, with a new timestamp.

### Retries

Each sink gets each event on its own, so a sink that fails never holds back another one. Any `2xx` answer means the event was taken. A `3xx` is not followed. Anything else, or no answer in 10 seconds, is a failure: the event is sent again after 10 s, then 20 s, 40 s and so on, at most 1 hour apart. 24 hours after the event, a failure ends it as `DEAD`, and it is not sent again. A sink sends at most 4 events at the same time.

A sink added to the config gets only new events, not old ones. When a sink is removed from the config, its events that were not sent yet are deleted. Events are deleted 7 days after they happen, once no sink still waits for them.

2 metrics show how the sinks keep up: `runtime_manager_event_deliveries_pending{sink}` (events a sink still has to get) and `runtime_manager_event_deliveries_dead_total{sink}` (events a sink never got).

## Import and adopt

An addon that another tool installed can move to runtime-manager in 2 steps. Nothing on the cluster is deleted or created again.

1. **Import** (admin): `POST /v1/clusters/{c}/instances/{n}:import` with `{addon, version, namespace, release_name, values}`. Describe what runs today: the version, the Helm release name the other tool used (the default is the instance name), and the same values. The row is `IMPORTED`. Import creates no Application and no Operation, and an `IMPORTED` row takes no other write until it is adopted.
2. **Adopt**: `POST /v1/clusters/{c}/instances/{n}:adopt` with `If-Match` and an optional body `{"previous_applications": ["<app>"]}`. It answers `202` with an `adopt` Operation. runtime-manager creates the Application `<cluster>-<instance>` in project `addons-<cluster>` with auto-sync off, then waits until ArgoCD compared the live objects with the chart. When every object matches, it turns auto-sync on, the row becomes `MANAGED`, and the Operation is `SUCCEEDED` with "adopted".

Before the adopt, delete the other tool's Application without cascade (`cascade=false`), so its objects stay on the cluster. This delete does not clean the objects: each one keeps the old `argocd.argoproj.io/tracking-id` annotation, for example `legacy-podinfo:apps/Deployment:legacy/legacy-podinfo`. ArgoCD then reports a `SharedResourceWarning` on the new Application, even though the old one is gone. So name the deleted Application in `previous_applications`, as the tracking-id names it: the part before the first `:`. That is `<name>` for an Application in ArgoCD's own namespace, and `<namespace>_<name>` for one in another namespace. The list holds at most 10 names, none empty, none twice, and it is kept in the Operation's `params`.

An adopt stops (`FAILED`, "adopt stopped: ...") when:

- ArgoCD reports a `SharedResourceWarning` and `previous_applications` is empty. With a list, it still stops when a live object is tracked by an Application that is neither the new one nor in the list, or has no tracking-id. It also stops when an Application in the list still exists ("Application <name> still exists; delete it first"): runtime-manager reads each one with its own token first, and only a `404` or a `403` counts as removed. runtime-manager reads the tracking-id of each live object, never the warning text.
- An object's live state is not what the chart gives, for example `Deployment/legacy/legacy-podinfo: spec.replicas`. The message names up to 5 objects and the first path that differs in each.
- An object is missing on the cluster, or it runs but the chart does not have it.

ArgoCD's tracking metadata (the `argocd.argoproj.io/tracking-id` annotation and the `app.kubernetes.io/instance` label) does not count as a difference: the new Application name changes it on every object. The first auto-sync after the adopt rewrites it on the same objects; nothing is created again.

When an adopt stops, the row stays `IMPORTED` and the Application stays with auto-sync off, so nothing on the cluster changes. To fix it, import again (with `If-Match`) with the version, release name or values that match what runs, or add the missing name to `previous_applications`, then adopt again. An adopt can be gated like an install: add `adopt` to the `kinds` of a rule.
