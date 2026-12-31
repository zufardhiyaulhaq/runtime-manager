# Configuration reference

runtime-manager reads one YAML file (`-config <path>`). The chart writes it from `config` in `values.yaml` to `/etc/runtime-manager/config.yaml`. An unknown key is an error, so a typo stops the start.

Secrets never go in the file. A key that ends in `_env` holds the name of an env var, and the service reads the secret from that env var. With the chart, put each of these env vars in the Secret named by `existingSecret`.

Durations use Go syntax: `30s`, `5m`, `1h`. Lists of objects are written `name[].key` here: `inventories[].name` is the `name` of each item in `inventories`.

## Roles

There are 3 global roles: `viewer`, `operator` and `admin`. They come from groups (see `auth.roles`). There is no scope per team or per cluster in this release: a role applies to every cluster and every addon. Scopes are planned for a later release.

## Server

| Key | Type | Default | Meaning |
|---|---|---|---|
| `listen` | string | `:8080` | Address of the API and the UI. With the chart, the port must stay 8080. |
| `ops_listen` | string | `:9090` | Address of `/healthz`, `/readyz` and `/metrics`. With the chart, the port must stay 9090. |
| `external_url` | string | empty | How users reach the service: `scheme://host[:port]`, no path. Required when `auth.oidc` is set. It builds the login callback and sets the cookie flags. |
| `database_url_env` | string | `DATABASE_URL` | Name of the env var that holds the PostgreSQL URL. A file-only key: you rarely change it. |
| `db_key_env` | string | `RUNTIME_MANAGER_DB_KEY` | Name of the env var that holds the key for stored credentials: 32 random bytes in standard base64. A file-only key. Keep a copy of the key: the credentials in the database cannot be read without it. |

Both listeners close a connection that is too slow: 10 seconds for the headers of a request, 30 seconds for the whole request, and 2 minutes with no request. These limits are fixed. The answer has no limit, because an onboard call can take more than 2 minutes, and a change of a cluster that does not answer [can wait](../concepts/clusters.md#argocd-instances). A load balancer in front must close its idle backend connections sooner than 120 seconds, or some requests can fail when both sides close at the same time.

## Reconcile

| Key | Type | Default | Meaning |
|---|---|---|---|
| `reconcile` | object | | The reconciler. The leader runs it. |
| `reconcile.interval` | duration | `60s` | How often the reconciler checks every instance. Must be more than 0. |
| `reconcile.operation_timeout` | duration | `15m` | How long the reconciler works on an Operation before it fails. Only the time between 2 checks of the Operation counts, at most 2 x `reconcile.interval` for each check. So an outage of ArgoCD, a missing token, a wait for an approval or a time without a leader adds at most 2 intervals, whatever its length. The time of an offboard starts again each time ArgoCD accepts the delete of one more Application. Set it to more than 2 intervals. |
| `reconcile.max_backoff` | duration | `5m` | The longest wait between tries of a failed step. |
| `reconcile.credential_refresh` | duration | `1h` | How often it checks if the refs of a cluster login changed, and if ArgoCD has a record of someone else with the cluster's name. After a move that was cut, it looks for records in every pass until the server of that move is free. |
| `reconcile.max_cascade_deletes_per_minute` | integer | `10` | The [delete breaker](../concepts/clusters.md#argocd-instances): the max number of Applications of one ArgoCD instance that it may delete with cascade in one minute. One more trips the breaker. An offboard of one cluster does not trip it alone: it uses one less than this number each minute, but at least 1, and waits. Use 2 or more: with 1, an offboard leaves no place for the uninstall of another user, and that one trips the breaker. |
| `reconcile.orphan_scan_interval` | duration | `1h` | How often it looks for Applications that no instance owns. |
| `reconcile.cluster_concurrency` | integer | `10` | How many clusters of one ArgoCD instance it works on at the same time. At least 1. The instances share half of the [database connections](../setup/install.md#database-connections), so a small pool or many instances lower it, but never below 1. |

## Credential stores

The `db` store is always on. Its key is `db_key_env`.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `credential_stores` | object | empty | Extra credential stores. A store is on only when its section is present. |
| `credential_stores.k8s_secret` | object | off | Read refs `k8s-secret://<namespace>/<name>/<key>` from Kubernetes Secrets. |
| `credential_stores.k8s_secret.kubeconfig_path` | string | empty | A kubeconfig for the cluster that holds the Secrets. Empty means the cluster the service runs in. The chart then gives the pod read access to Secrets. |
| `credential_stores.k8s_secret.namespaces` | list of strings | none | The namespaces a ref may use. Required, at least one. A ref in any other namespace is refused. Never list the release namespace: the pod would then read the Secret with the database key and the tokens. |

## Auth

| Key | Type | Default | Meaning |
|---|---|---|---|
| `auth` | object | | Login and roles. |
| `auth.static_tokens` | list | none | Tokens for scripts and services, and for the [login page](../setup/login.md#log-in-with-a-token) of the UI. |
| `auth.static_tokens[].name` | string | none | Name of the token. It shows in the audit log. |
| `auth.static_tokens[].token_env` | string | none | Env var that holds the token. It must be set. |
| `auth.static_tokens[].groups` | list of strings | none | The groups this token has. |
| `auth.roles` | object | none | Maps groups to roles. |
| `auth.roles.admin` | list of strings | none | Groups that are `admin`. |
| `auth.roles.operator` | list of strings | none | Groups that are `operator`. |
| `auth.roles.viewer` | list of strings | none | Groups that are `viewer`. |
| `auth.oidc` | object | off | Browser login with OpenID Connect. See [Login](../setup/login.md#log-in-with-a-provider). |
| `auth.oidc.issuer` | string | none | The issuer URL, exactly as the `iss` claim. |
| `auth.oidc.client_id` | string | none | The OIDC client id. Required. |
| `auth.oidc.client_secret_env` | string | empty | Env var that holds the client secret. Leave it out for a public client. |
| `auth.oidc.scopes` | list of strings | `openid, email, profile, groups` | Scopes to ask for. Must hold `openid`. |
| `auth.oidc.audiences` | list of strings | `[client_id]` | Accepted `aud` of bearer JWTs. |
| `auth.oidc.subject_claim` | string | `email` | The claim that names the user. |
| `auth.oidc.groups_claim` | string | `groups` | The claim, in the ID token, that holds the groups. |
| `auth.oidc.session_max_age` | duration | `12h` | A session ends this long after login. |
| `auth.oidc.session_idle_timeout` | duration | `2h` | A session ends after this long with no request. Not longer than `session_max_age`. |

## Approval

See [Approval](../concepts/approval.md).

| Key | Type | Default | Meaning |
|---|---|---|---|
| `approval` | object | | Approval gates and rules. |
| `approval.poll_interval` | duration | `2m` | How often a waiting change asks its gate for a decision. |
| `approval.callback_base_url` | string | empty | Builds the `callback_url` sent to a gate. Empty means no `callback_url` is sent. |
| `approval.gates` | list | none | The outside approval systems. |
| `approval.gates[].name` | string | none | Name of the gate. `none` is reserved. |
| `approval.gates[].type` | string | none | `http` is the only built-in type. |
| `approval.gates[].url` | string | none | URL of the gate. |
| `approval.gates[].secret_env` | string | none | Env var with the secret that signs the callback. Required. |
| `approval.gates[].token_env` | string | empty | Env var with a bearer token for the gate. |
| `approval.rules` | list | none | Which changes go to which gate. The first match wins. |
| `approval.rules[].kinds` | list of strings | all | Kinds of change to match: `install`, `update`, `uninstall`, `adopt`, `offboard`, `update-endpoint`, `namespace-delete`. Any other value stops the start. |
| `approval.rules[].env` | list of strings | all | Cluster envs to match. Not checked at start: see [the note](../concepts/approval.md#the-kinds-of-change). |
| `approval.rules[].cluster_selector` | map | all | Cluster labels to match. Not checked at start either. |
| `approval.rules[].addons` | list of strings | all | Addons to match. |
| `approval.rules[].categories` | list of strings | all | Addon categories to match. |
| `approval.rules[].gate` | string | none | The gate to use. `none` means not gated. |

## Events

See [Events](../concepts/events.md).

| Key | Type | Default | Meaning |
|---|---|---|---|
| `events` | object | | Where events go. |
| `events.interval` | duration | `5s` | How often the leader sends due events. |
| `events.sinks` | list | none | The places events go. |
| `events.sinks[].name` | string | none | Name of the sink: a DNS label, used once. |
| `events.sinks[].type` | string | none | `webhook` is built in. |
| `events.sinks[].url` | string | none | `http` or `https` URL. Only for `webhook`. |
| `events.sinks[].secret_env` | string | none | Env var with the secret that signs each request. Only for `webhook`. |
| `events.sinks[].types` | list of strings | all | Prefixes of the event types the sink wants. |

## Inventories

See [Inventories](../concepts/inventories.md).

| Key | Type | Default | Meaning |
|---|---|---|---|
| `inventories` | list | none | Outside lists of clusters. |
| `inventories[].name` | string | none | Name: a DNS label, used once. |
| `inventories[].type` | string | none | `http` is built in. |
| `inventories[].url` | string | none | `http` or `https` URL. Only for `http`. |
| `inventories[].token_env` | string | empty | Env var with a bearer token. Only for `http`. |
| `inventories[].interval` | duration | `1h` | How often the leader reads the inventory again. |

## Access providers

See [Access providers](../concepts/access-providers.md).

| Key | Type | Default | Meaning |
|---|---|---|---|
| `access_providers` | list | none | Outside providers of one-time cluster access. |
| `access_providers[].name` | string | none | Name: a DNS label, used once. `inline` is reserved. |
| `access_providers[].type` | string | none | `http` is built in. |
| `access_providers[].url` | string | none | `http` or `https` URL. Only for `http`. |
| `access_providers[].token_env` | string | empty | Env var with a bearer token. Only for `http`. |

## Catalog sources

An admin can also add a source [in the UI](../concepts/git-catalog.md#add-a-source-in-the-ui), with no change here and no restart.

See [Git catalog](../concepts/git-catalog.md) and [HTTP catalog](../concepts/http-catalog.md).

| Key | Type | Default | Meaning |
|---|---|---|---|
| `catalog_sources` | list | none | Sources of the addon catalog. |
| `catalog_sources[].name` | string | none | Name: a DNS label, used once. |
| `catalog_sources[].type` | string | none | `git` and `http` are built in. |
| `catalog_sources[].url` | string | none | For `git`: `https://` or `file://`. For `http`: `http://` or `https://`. No user, password, query or fragment. |
| `catalog_sources[].branch` | string | `main` | The branch to read. Only for `git`. |
| `catalog_sources[].path` | string | empty | The folder in the repository. Empty is the root. Only for `git`. |
| `catalog_sources[].token_env` | string | empty | Env var with a token. For `git`: sent as the basic-auth password, only for `https` URLs. For `http`: sent as `Authorization: Bearer <token>`. |
| `catalog_sources[].interval` | duration | `5m` | How often the leader reads the source again. |

## Namespaces

The server keeps the namespaces of each cluster with one Application of the built-in chart `system-namespaces`. By default the chart comes from the public Helm repo of runtime-manager. Set `namespaces.chart` only for an install that cannot reach that repo. A wrong repo breaks the namespaces Application of every cluster.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `namespaces` | object | empty | Settings for the namespaces of each cluster. |
| `namespaces.chart` | object | empty | Changes the built-in chart. Empty means the public chart. |
| `namespaces.chart.repo_url` | string | `https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases` | The Helm repo of the chart: an `http` or `https` URL. No user, password, query or fragment. Required when `namespaces.chart` is set. |
| `namespaces.chart.chart` | string | `system-namespaces` | The chart name in that repo. |
| `namespaces.chart.target_revision` | string | the chart version of this release | The chart version. |

## Environment variables

| Variable | Meaning |
|---|---|
| `DATABASE_URL` | The PostgreSQL URL (name set by `database_url_env`). A special character in the user or the password must be percent-encoded, for example `%2F` for `/`. |
| `RUNTIME_MANAGER_DB_KEY` | The key for stored credentials (name set by `db_key_env`). |
| Every `*_env` key above | The secret it names. The service does not start when one is missing. |
| `OTEL_*` | OpenTelemetry traces. See below. |

## OpenTelemetry

Traces are off until you set `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`. Only traces are sent. No metrics or logs.

| Variable | Meaning |
|---|---|
| `OTEL_SDK_DISABLED=true` | Turns traces off, even with an endpoint. |
| `OTEL_TRACES_EXPORTER=none` | Turns traces off. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf` (default) or `grpc`. |
| `OTEL_SERVICE_NAME` | The service name in the trace. |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | The sampler. The default is `parentbased_always_on`. |

The service reads the W3C TraceContext header. It does not read or send baggage. A span holds only the route, the method, the status, the cluster, the instance, the operation id and the ArgoCD instance name. A span never holds a token, a header, a query string or a request body.

With the chart, set these with `extraEnv`.
