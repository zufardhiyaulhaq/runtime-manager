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
