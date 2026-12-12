# Clusters

runtime-manager registers a Kubernetes cluster in ArgoCD, keeps that registration working, and removes it again. One service can use many ArgoCD instances.

## Onboard

`POST /v1/clusters` onboards a cluster in one call. The call is safe to repeat.

```json
{
  "name": "prod-eu-1",
  "argocd_instance": "main",
  "inventory": "cmdb",
  "auth": {"strategy": "serviceaccount-token"},
  "access": {"kubeconfig_ref": "k8s-secret://runtime-manager/prod-eu-1/kubeconfig"}
}
```

- **From an [inventory](inventories.md):** the inventory gives the env, provider, labels and ArgoCD endpoint.
- **By hand:** the request gives `env`, `provider`, `labels` and `argocd_endpoint` (`server`, CA, server name, proxy URL, client certificate).

runtime-manager then sets up how ArgoCD logs in to the cluster, writes the ArgoCD cluster record, creates the AppProject `addons-<cluster>`, and installs the addons whose `install_selector` matches the cluster's labels.

## How ArgoCD logs in

| Strategy | What ArgoCD uses |
|---|---|
| `serviceaccount-token` | A ServiceAccount and token that runtime-manager creates on the cluster. It needs cluster access once, from an [access provider](access-providers.md). |
| `provided-token` | A token you give, as a credential ref. |
| `client-cert` | A client certificate and key. |
| `exec` | An exec plugin, for example a cloud login command. |

Secrets are sent as refs (`k8s-secret://...`) or as `material`, which is used in memory and never stored.

### Auth config is stored

The `auth.config` of a cluster (onboarding and `PUT argocd-auth`) is stored in the database. Never put a secret in it. Send a token or key as `material` (used in memory only, never stored), or put it in a credential store and send its ref (`token_ref`, `client_cert_ref`, `ca_ref`). Each strategy accepts only its own fields: an unknown field, or a config that is not a JSON object, is refused with 422 before anything is stored.

The `exec` strategy stores `exec_provider_config` as it is, `env` included. So `env` must not hold secrets either: let the command read them from where it runs.

## Day 2

| Action | Call |
|---|---|
| Rotate the ServiceAccount token | `POST /v1/clusters/<c>:rotate-token` |
| Move the API server address, or change its certificate | `PATCH /v1/clusters/<c>/argocd-endpoint`. ArgoCD tests the new address before anything changes. |
| Renew a CA or client certificate | Nothing: when they are credential refs, runtime-manager reads them again every hour and pushes a new value. |
| Change the login | `PUT /v1/clusters/<c>/argocd-auth` |
| See what runs | `GET /v1/clusters/<c>/instances`, `.../capabilities`, `.../namespaces` |

The Kubernetes version of each cluster is read from ArgoCD, and addon versions that do not support it are refused.

## Offboard

`DELETE /v1/clusters/<c>` offboards a cluster as an Operation:

- `mode=orphan` (the default) deletes the Applications without cascade, so everything keeps running on the cluster.
- `mode=uninstall` uninstalls each addon with its own `uninstall_policy`, dependents first.

Then runtime-manager deletes the AppProject and the ArgoCD cluster record, and the ServiceAccount when it can still reach the cluster. Namespaces always stay. The name can be onboarded again later.

## ArgoCD instances

Register each ArgoCD instance once, with a token that has the [permissions it needs](../setup/argocd.md). A `draining` instance takes no new clusters and keeps the ones it has.

Each instance has a **delete breaker**. When too many cascade deletes happen in a short time (`reconcile.max_cascade_deletes_per_minute`, default 10), runtime-manager stops sending them until an admin resets the breaker. This keeps one bad change from removing addons from many clusters at once.
