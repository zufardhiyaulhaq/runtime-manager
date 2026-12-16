<div align="center">
  <h1>
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="docs/assets/brand/runtime-manager-horizontal-white.svg">
      <img src="docs/assets/brand/runtime-manager-horizontal-black.svg" alt="runtime-manager" width="420">
    </picture>
  </h1>

  <p><strong>A managed add-on catalog for your own Kubernetes fleet: onboard clusters to ArgoCD, then install, upgrade and remove approved addons with one API call or a click.</strong></p>

  <p>
    <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/license-Apache--2.0-blue.svg"></a>
    <a href="go.mod"><img alt="Go" src="https://img.shields.io/github/go-mod/go-version/zufardhiyaulhaq/runtime-manager"></a>
    <a href="https://github.com/zufardhiyaulhaq/runtime-manager/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/zufardhiyaulhaq/runtime-manager/actions/workflows/ci.yml/badge.svg"></a>
  </p>

  <p>
    <a href="docs/concepts/addon-catalog.md">Addon catalog</a> ·
    <a href="docs/concepts/clusters.md">Clusters</a> ·
    <a href="docs/concepts/namespaces.md">Namespaces</a> ·
    <a href="docs/concepts/ui.md">UI</a> ·
    <a href="api/openapi.yaml">API</a> ·
    <a href="docs/README.md">All docs</a>
  </p>
</div>

---

Managed Kubernetes services give you an add-on list: pick an addon, pick a version, and the provider keeps it running. runtime-manager gives you the same thing for clusters you run yourself, on any cloud or on-premises. You choose the addons and the versions that are allowed. Teams install them on their clusters through an HTTP API or a web UI. ArgoCD does the deploys.

## Features

**Addons**

- 🧩 **[Addon catalog](docs/concepts/addon-catalog.md):** the addons teams may install, and the versions of each one you approve, with `default`, `deprecated` and `blocked` status.
- ⬆️ **[Upgrade and rollback](docs/concepts/addon-catalog.md#versions):** one call moves an instance to another version. Versions that do not support the cluster's Kubernetes version are refused.
- 🎛️ **[Values and overlays](docs/concepts/addon-catalog.md#values):** default values per version, overlays by cluster label (`env=prod`, `provider=aws`), and a JSON Schema that checks the result. Preview shows the result before anything changes.
- 🔗 **[Dependencies](docs/concepts/addon-catalog.md#addons):** an addon waits for the addons it needs, and cannot be removed while another needs it.
- 🎯 **[Install by label](docs/concepts/addon-catalog.md#addons):** a new cluster gets the addons whose selector matches its labels.
- 📚 **[Git catalog](docs/concepts/git-catalog.md):** keep the catalog as YAML files in git, and review changes as pull requests. Or fill it from [your own service](docs/concepts/http-catalog.md).
- 📥 **[Import and adopt](docs/concepts/import-and-adopt.md):** take over addons that already run, with nothing created again.

**Clusters**

- 🚀 **[Onboard in one call](docs/concepts/clusters.md#onboard):** registers the cluster in ArgoCD, creates its project and installs its default addons. Safe to repeat.
- 🔑 **[Login strategies](docs/concepts/clusters.md#how-argocd-logs-in):** ServiceAccount token, provided token, client certificate or exec plugin. Secrets are refs, never stored in plain text.
- 🗂️ **[Inventories](docs/concepts/inventories.md) and [access providers](docs/concepts/access-providers.md):** take cluster data from your inventory or CMDB, and one-time access from your cloud.
- 🔗 **[Adopt clusters ArgoCD already has](docs/concepts/clusters.md#adopt-a-cluster-argocd-already-has):** manage addons on a cluster that is in ArgoCD already, without a change to its record or login. Release it later: the record and its login stay.
- 🔄 **[Day 2](docs/concepts/clusters.md#day-2):** rotate tokens, move the API server address, and renew certificates without a call.
- 🧹 **[Offboard](docs/concepts/clusters.md#offboard):** leave every workload running, or uninstall the addons first.
- 🏢 **[Many ArgoCD instances](docs/concepts/clusters.md#argocd-instances):** one service for many ArgoCD instances, with draining to retire one.

**Namespaces**

- 📁 **[Namespace management](docs/concepts/namespaces.md):** namespaces with labels and annotations, through the same API. A namespace with workloads is never deleted.

**Safety and control**

- 👥 **Roles:** viewer, operator and admin, mapped from your groups.
- ✅ **[Approval](docs/concepts/approval.md):** hold an install, upgrade, uninstall or offboard until your change process approves it.
- 🛑 **[Delete breaker](docs/concepts/clusters.md#argocd-instances):** stops cascade deletes when too many happen at once.
- 🔍 **Orphans and drift:** finds Applications that no instance owns, and puts back any Application that was changed by hand.
- 🧾 **Audit log:** every change, who made it and when.
- 🔒 **Safe writes:** every change needs the version you saw (`If-Match`), so two people cannot overwrite each other.

**Operations and integration**

- 🖥️ **[Web UI](docs/concepts/ui.md):** clusters, addons, operations and the catalog, with [OIDC login](docs/setup/login.md).
- 🔌 **[HTTP API](api/openapi.yaml):** every action, described in OpenAPI.
- 📣 **[Events](docs/concepts/events.md):** signed webhooks for installs, health changes, onboarding and more.
- 📊 **Metrics:** Prometheus metrics on `/metrics`, with `/healthz` and `/readyz`.
- 🧱 **[Adapters](docs/concepts/adapters.md):** plug in your own inventory, secret store, approval system or login, without a fork.

## How it works

1. An admin registers ArgoCD instances and fills the addon catalog, through the API, from git or from your own service.
2. Onboarding a cluster registers it in ArgoCD and gives it its own AppProject.
3. An install or change writes the desired state to PostgreSQL and returns an Operation.
4. The reconciler writes one ArgoCD Application per addon, waits for the addons it depends on, and tracks health until the Operation ends.
5. ArgoCD syncs the Helm chart to the cluster and keeps it there.

PostgreSQL is the source of truth. If an Application is changed or deleted by hand, runtime-manager writes it back. More in the [design](docs/design/2026-12-08-runtime-manager-design.md).

## Requirements

- One or more ArgoCD instances, with a token that has [these permissions](docs/setup/argocd.md)
- PostgreSQL
- Addons packaged as Helm charts, in an HTTP Helm repository or an OCI registry
- To build from source: Go 1.26 and Node 24

Tested with ArgoCD v3.6.6, PostgreSQL 17 and kind v0.33.0.

## Install

Install the Helm chart. See [docs/setup/install.md](docs/setup/install.md) for the full guide. The last block needs a [release](https://github.com/zufardhiyaulhaq/runtime-manager/releases): before the first one there is no chart repository and no image, so [install from a clone](docs/setup/install.md#install-from-a-clone). The commands need `kubectl`, `helm`, `openssl` and [`jq`](https://jqlang.org).

```bash
kubectl create namespace runtime-manager
printf 'Database password: '; IFS= read -rs DB_PASSWORD; echo
```

Type the password at the prompt. Then run the next block. It percent-encodes the password for the URL and creates the Secret from the file `runtime-manager.env`. It also makes a new DB key. For a database that runtime-manager used before, such as a restored backup, first replace `$(openssl rand -base64 32)` in the block with the key that you saved.

```bash
DB_PASSWORD_URL=$(DB_PASSWORD="$DB_PASSWORD" jq -rn 'env.DB_PASSWORD|@uri')
if [ -n "$DB_PASSWORD_URL" ]; then
touch runtime-manager.env && chmod 600 runtime-manager.env
cat > runtime-manager.env <<EOF
DATABASE_URL=postgres://runtime-manager:${DB_PASSWORD_URL}@postgres.example.com:5432/runtime-manager?sslmode=require
RUNTIME_MANAGER_DB_KEY=$(openssl rand -base64 32)
RM_ADMIN_TOKEN=$(openssl rand -hex 32)
EOF
kubectl -n runtime-manager create secret generic runtime-manager-env \
  --from-env-file=runtime-manager.env
else
echo 'No Secret was created: the password is empty, or jq is not installed.'
fi
unset DB_PASSWORD DB_PASSWORD_URL
```

Now copy the DB key to a safe place, such as a password manager. Read it from the Secret, because that is the key that the pods use:

```bash
kubectl -n runtime-manager get secret runtime-manager-env -o jsonpath='{.data.RUNTIME_MANAGER_DB_KEY}' | base64 -d; echo
```

If `kubectl` said `already exists` before, the Secret did not change, and the new key in the file is not in use.

Without the right key, runtime-manager cannot read the ArgoCD tokens in the database, also after you restore a backup. It starts and is Ready, but API calls that need ArgoCD answer `422` with `wrong key?`, and nothing runs on the clusters of that ArgoCD. Put the right key back in the Secret and restart the pods, or [set each ArgoCD token again](docs/setup/argocd.md#set-or-change-the-token).

Then delete the file. It holds the database password, the DB key and the admin token, and no later step needs it. Until then, keep it out of git.

```bash
rm runtime-manager.env
```

Write the values and install the chart:

```bash
cat > values.yaml <<'EOF'
existingSecret: runtime-manager-env
config:
  auth:
    static_tokens:
      - name: admin
        token_env: RM_ADMIN_TOKEN
        groups: [admins]
    roles:
      admin: [admins]
EOF

helm repo add runtime-manager https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases
helm install runtime-manager runtime-manager/runtime-manager -n runtime-manager -f values.yaml
```

The image of a release is `ghcr.io/zufardhiyaulhaq/runtime-manager`, for `linux/amd64` and `linux/arm64`. It is signed with cosign: see [how to verify it](docs/setup/install.md#verify-the-image). To build from source, run `make build` and start `./bin/runtime-manager -config config.yaml`.

## Docs

- [Install](docs/setup/install.md), [ArgoCD permissions](docs/setup/argocd.md), [Login](docs/setup/login.md)
- [Configuration reference](docs/reference/configuration.md), [Your first addon](docs/tutorials/first-addon.md), [Upgrading](docs/upgrading.md)
- [Addon catalog](docs/concepts/addon-catalog.md), [Clusters](docs/concepts/clusters.md), [Namespaces](docs/concepts/namespaces.md), [UI](docs/concepts/ui.md)
- [Approval](docs/concepts/approval.md), [Events](docs/concepts/events.md), [Adapters](docs/concepts/adapters.md)
- [All docs](docs/README.md), [Develop the UI](docs/development.md), [CONTRIBUTING.md](CONTRIBUTING.md)

## License

Apache 2.0. See [LICENSE](LICENSE).
