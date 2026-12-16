# Inventories

An inventory is an outside list of clusters, such as a CMDB. runtime-manager reads env, provider, labels and the ArgoCD endpoint of a cluster from it, so you do not type them twice.

```yaml
inventories:
  - {name: cmdb, type: http, url: https://cmdb.example.com/rm, token_env: RM_CMDB_TOKEN, interval: 1h}
```

An inventory name is a DNS label and is used once; `builtin`, `inline` and `api` are reserved. `interval` is how often the leader reads the inventory again (default `1h`). `token_env` is optional. A private build can add its own inventory with `server.WithClusterInventory`; a config entry uses it by putting the inventory's `Name()` in `type` (with no `url` or `token_env`).

## Onboard from an inventory

Send `inventory` in `POST /v1/clusters` and leave out `env`, `provider`, `labels` and `argocd_endpoint`:

```json
{"name": "c1", "inventory": "cmdb", "argocd_instance": "a1", "auth": {"strategy": "serviceaccount-token"}, "access": {"kubeconfig": "..."}}
```

runtime-manager asks the inventory for the cluster before it writes anything.

- Any of the 4 fields sent as well: `400`. The inventory owns them.
- An inventory that is not in the config, or that does not know the cluster: `422`.
- An inventory that is down, or that gives a bad answer (another name, labels that are not valid Kubernetes labels, no `endpoint.server`): `502`, and no cluster row is written.
- A `server` or `proxy_url` that is not a valid URL, or that has a user, a password, a query or a fragment: `422`, and no cluster row is written. The rules are the same as for an [endpoint in the request](clusters.md#onboard).
- `inventory` empty or `builtin`: the request gives the 4 fields, as before. Labels must be valid Kubernetes labels on this path too (`422`).

The cluster shows its inventory in `inventory` (`builtin` when the request gave the fields). A later `POST` may move a `READY` cluster to another inventory, or bring newer env, provider and labels from its inventory, when its endpoint and login stay the same. That `POST` answers `200` and writes an audit row (`set-inventory`). A different endpoint is `409`: change it with `PATCH /v1/clusters/{c}/argocd-endpoint`. Cluster names stay unique across all inventories.

## The re-read

Every `interval`, and once when a replica starts to lead, the leader lists each inventory. For each `READY` or `ONBOARDING` cluster that the inventory owns:

- **Changed env, provider or labels** are written. The cluster's ETag changes, the workers render its Applications again, and an audit row is written with actor `inventory:<name>` and action `inventory-update`.
- **A different endpoint** is not applied, because a move needs a new login. The cluster gets `inventory_note`: `inventory reports endpoint <server>; move it with PATCH /v1/clusters/<name>/argocd-endpoint`. The note goes away when the endpoints match again.
- **A cluster that is not in the list** gets `inventory_missing: true` and one `cluster.inventory_missing` event. Nothing else changes: it is not offboarded. The flag goes away when the cluster is back.
- **An entry that fails the checks** (for example a bad label, or a new endpoint with a password in a URL) is skipped. The cluster stays as it is, and the reason is in `errors` of the inventory status. The other clusters go on.

A re-read never onboards or offboards a cluster, and never touches clusters of other inventories or clusters that are `OFFBOARDING` or `OFFBOARDED`. A failed list changes no cluster. A list with a cluster without a name, or with one name twice, counts as a failed list.

`GET /v1/inventories` shows each inventory with `type`, `last_attempt_at`, `last_success_at`, `error` (empty after a good re-read) and `errors` (per cluster). `revision` is always empty for an inventory.

## The http inventory

Your system answers 2 GET calls. When `token_env` is set, each call carries `Authorization: Bearer <token>`. Each call has a 10 second timeout, and a redirect is not followed.

- `GET <url>/clusters/<name>` answers one cluster object. `404` means the inventory does not know the cluster.
- `GET <url>/clusters` answers `{"clusters": [<cluster object>, ...]}`. An answer without the `clusters` list (for example `{}` from a wrong URL) is a failed `List`, not an empty list, so it marks no cluster missing.

```json
{"name": "c1", "env": "prod", "provider": "cloud-a", "labels": {"team": "payments"},
 "endpoint": {"server": "https://10.0.0.10:6443", "ca_data": "<base64 PEM>", "server_name": "api.c1.example.com", "proxy_url": "http://proxy.example.com:3128"}}
```

`name` and `endpoint.server` are required; `ca_data`, `server_name` and `proxy_url` are optional. A cluster name must be a DNS label: `a-z`, `0-9` and `-`, at most 63 characters, with a letter or a digit at the start and at the end. runtime-manager cannot onboard a cluster with another name, but it still reads the other clusters of the list. The 2 URLs must not hold a user or a password. There is no `insecure` flag: runtime-manager always checks TLS. Other fields are ignored. Any answer other than `2xx` is a failure, and the error names the URL and the status code, never the body. The full contract is the OpenAPI file [`api/adapters/inventory.yaml`](../../api/adapters/inventory.yaml). To test your service, run [`adapter-check inventory`](../reference/adapter-check.md#inventory).

