# Inventories

An inventory is your own list of clusters, for example a CMDB. runtime-manager reads the labels and the address of a cluster from it, and its admin kubeconfig when the inventory has one. So you pick a cluster and press **Onboard**, and you type nothing twice.

An inventory never onboards a cluster by itself, and it is not needed: without one, you paste a kubeconfig. A cluster that ArgoCD has already is [adopted](clusters.md#adopt-a-cluster-argocd-already-has), which needs no inventory either.

## Add an inventory in the UI

An admin opens **Admin > Sources** and clicks **Add inventory**. It works a few seconds later, with no restart.

- **Test** reads the list and shows how many clusters it has, how many have a kubeconfig, and the entries with an error. It saves nothing and never asks for a kubeconfig. One test runs at a time on each replica.
- The token is stored encrypted in the database, and nobody can read it back. It goes only to the URL that it was saved for: a new URL removes it.
- **Read every** is 1 minute to 1 day.
- Use an `https://` URL. With `http://`, the token and the kubeconfigs are sent as plain text.
- The name cannot change.

**Edit.** After a new URL, the clusters that are not in the new list are marked as missing. Nothing is deleted. **Test** in the dialog lists them before you save.

**Delete.** The clusters stay as they are and keep their labels, and their `inventory` becomes `builtin`. From then on, nothing updates their labels, and runtime-manager cannot get their kubeconfig. So an offboard leaves the [ServiceAccount](clusters.md#the-serviceaccount-on-the-cluster) on the cluster.

The same calls are in the API: `POST /v1/inventories`, `GET`, `PATCH` and `DELETE /v1/inventories/{i}`, and `POST /v1/inventories:test`.

## Add an inventory in the server config

```yaml
inventories:
  - {name: cmdb, type: http, url: https://cmdb.example.com/rm, token_env: RM_CMDB_TOKEN, interval: 1h}
```

An inventory name is a DNS label and is used once; `builtin`, `inline` and `api` are reserved. `interval` is how often the leader reads the inventory again (default `1h`). `token_env` is optional. A private build can add its own inventory with `server.WithClusterInventory`; a config entry uses it by putting the inventory's `Name()` in `type` (with no `url` or `token_env`).

An inventory of the server config is read only in the UI. When the config has an inventory with the same name as one of the UI, only the one of the config is used. The page says so, and the server logs a warning at start.

**Move one from the config to the UI:** remove it from the config, restart, then add it in the UI with the same name. Its clusters follow it again.

## Onboard from an inventory

In the UI, choose the inventory in **From** and pick the cluster. See [Onboard a cluster](ui.md#onboard-a-cluster). With the API, send `inventory` in `POST /v1/clusters` and leave out `labels` and `argocd_endpoint`:

```json
{"name": "c1", "inventory": "cmdb", "argocd_instance": "a1", "auth": {"strategy": "serviceaccount-token"}}
```

`GET /v1/inventories/{i}/clusters` lists the clusters that the inventory has now. It is for admins only.

runtime-manager asks the inventory for the cluster before it writes anything.

- `labels` or `argocd_endpoint` sent as well: `400`. The inventory owns them.
- An inventory that does not exist, or that does not know the cluster: `422`.
- An inventory that is down, or that gives a bad answer (another name, labels that are not valid Kubernetes labels, no `endpoint.server`): `502`, and no cluster row is written.
- A `server` or `proxy_url` that is not a valid URL, or that has a user, a password, a query or a fragment: `422`, and no cluster row is written. The rules are the same as for an [endpoint in the request](clusters.md#onboard).
- `inventory` empty or `builtin`: the request gives the 2 fields. Labels must be valid Kubernetes labels here too (`422`).

The cluster shows its inventory in `inventory` (`builtin` when the request gave the fields). A later `POST` may move a `READY` cluster to another inventory, or bring newer labels from its inventory, when its endpoint and login stay the same. That `POST` answers `200` and writes an audit row (`set-inventory`). A different endpoint is `409`: change it with `PATCH /v1/clusters/{c}/argocd-endpoint`. Cluster names stay unique across all inventories.

## The kubeconfig

Some actions must log in to the cluster: an onboarding with the `serviceaccount-token` login, a token rotation, a move of the address, and the cleanup of an offboard. When the request has no kubeconfig and the cluster stores no `kubeconfig_ref`, runtime-manager asks the inventory for one. See [the order](clusters.md#onboard).

- It is read only when an action needs it, never in the re-read, in a test or in a list.
- It is held in memory for that action. It is never stored, logged, or shown in an answer of the API.
- An inventory with no kubeconfig for the cluster answers `404`. The call then says that a kubeconfig is needed, and you can send one.
- It must hold its login inline. See [what a kubeconfig may hold](clusters.md#what-a-kubeconfig-may-hold).

An inventory with kubeconfigs has the admin login of every cluster. Protect it like a secret store: use `https` and a token, and log who asks.

## The re-read

Every `interval`, and once when a replica starts to lead, the leader lists each inventory. For each `READY` or `ONBOARDING` cluster that the inventory owns:

- **Changed labels** are written. The cluster's ETag changes, the workers render its Applications again, and an audit row is written with actor `inventory:<name>` and action `inventory-update`.
- **A different endpoint** is not applied, because a move needs a new login. The cluster gets `inventory_note`: `inventory reports endpoint <server>; move it with PATCH /v1/clusters/<name>/argocd-endpoint`. The note goes away when the endpoints match again.
- **A cluster that is not in the list** gets `inventory_missing: true` and one `cluster.inventory_missing` event. Nothing else changes: it is not offboarded. The flag goes away when the cluster is back.
- **An entry that fails the checks** (for example a bad label, or a new endpoint with a password in a URL) is skipped. The cluster stays as it is, and the reason is in `errors` of the inventory status. The other clusters go on.

A re-read never onboards or offboards a cluster, and never touches clusters of other inventories or clusters that are `OFFBOARDING` or `OFFBOARDED`. A failed list changes no cluster. A list with a cluster without a name, or with one name twice, counts as a failed list.

`GET /v1/inventories` shows each inventory with its `url`, `managed_in` (`config` or `api`), `clusters` (how many clusters use it), `last_attempt_at`, `last_success_at`, `error` (empty after a good re-read) and `errors` (per cluster). `revision` is always empty for an inventory.

## The http inventory

Your system answers 2 GET calls, and a third one when it has kubeconfigs. When the inventory has a token, each call carries `Authorization: Bearer <token>`. Each call has a 10 second timeout, and a redirect is not followed.

| Call | Answer |
|---|---|
| `GET <url>/clusters` | `{"clusters": [<cluster object>, ...]}`. An answer without the `clusters` list (for example `{}` from a wrong URL) is a failure, not an empty list, so it marks no cluster missing. |
| `GET <url>/clusters/<name>` | One cluster object. `404` means the inventory does not know the cluster. |
| `GET <url>/clusters/<name>/kubeconfig` | `{"kubeconfig": "<base64>"}`. `404` means there is none for this cluster. A system with no kubeconfigs does not build this call. |

The cluster object:

```json
{"name": "c1", "labels": {"env": "prod", "team": "payments"}, "has_kubeconfig": true,
 "endpoint": {"server": "https://10.0.0.10:6443", "ca_data": "<base64 PEM>", "server_name": "api.c1.example.com", "proxy_url": "http://proxy.example.com:3128"}}
```

- `name` and `endpoint.server` are required. `ca_data`, `server_name` and `proxy_url` are optional. The 2 URLs must not hold a user or a password.
- `has_kubeconfig` tells the UI if it must ask the user for a kubeconfig. Leave it out when you have none. The answer of the third call decides.
- A cluster name must be a DNS label: `a-z`, `0-9` and `-`, at most 63 characters, with a letter or a digit at the start and at the end. runtime-manager cannot onboard a cluster with another name, but it still reads the other clusters of the list.
- There is no `insecure` flag: runtime-manager always checks TLS. Other fields are ignored.

Any answer other than `2xx` is a failure, and the error names the URL and the status code, never the body. The full contract is the OpenAPI file [`api/adapters/inventory.yaml`](../../api/adapters/inventory.yaml). To test your service, run [`adapter-check inventory`](../reference/adapter-check.md#inventory).
