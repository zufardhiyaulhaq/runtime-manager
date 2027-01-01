# One adapter for clusters, and add it in the UI

Status: draft 2027-01-01, for approval. Target release: 0.7.0 (breaking for users of `access_providers`).

## 1. Problem

To onboard a cluster that ArgoCD does not know, runtime-manager needs 2 things: what the cluster is (address, CA, labels), and an admin kubeconfig for the first login. Today 2 adapters give them:

| Adapter | Gives |
|---|---|
| `ClusterInventory` | The address, the CA and the labels |
| `ClusterAccessProvider` | The admin kubeconfig |

This has 3 problems:

1. **Each adapter knows half of a cluster.** The system that has the list of clusters usually knows how to reach them too. Today its owner builds 2 services, with 2 contracts and 2 config entries.
2. **Both need the server config and a restart.** The UI cannot add them.
3. **The Onboard form cannot use them well.** It cannot choose an access provider. It can choose an inventory, but the user must type the cluster name, because no API call lists the clusters of an inventory.

## 2. Goal and non-goals

**Goal:** an admin adds an inventory in the UI, picks a cluster from its list, chooses an ArgoCD instance and presses **Onboard**. Nothing is pasted when the inventory has the kubeconfig.

**Non-goals:**
- Onboarding by itself. An inventory never starts an onboarding, also not for a new cluster in its list.
- Onboarding many clusters in one step.
- Approval gates and event sinks in the UI. They stay in the server config.
- Inventories of a private build (`WithClusterInventory`) in the UI. They stay in the config.
- Another way to keep a kubeconfig. It is held in memory for one action, as today.

## 3. Approaches

| | What | Trade-off |
|---|---|---|
| A. One adapter, the kubeconfig is a separate call (chosen) | The inventory gets a third call that gives the kubeconfig of one cluster. The access adapter is removed. | One thing to build and to add. It breaks users of `access_providers`. |
| B. One adapter, the kubeconfig is in the list | `GET /clusters` also holds each kubeconfig. | One call less. But the list is read every hour, so the admin login of every cluster travels every hour and is in memory all together. |
| C. Keep 2 adapters, add both to the UI | 2 tables, 2 dialogs, 2 choices in the form. | No break. The user still has to understand 2 adapters. |

The owner asked for one adapter that has the clusters and their kubeconfigs, and picked A.

## 4. The protocol

`api/adapters/inventory.yaml` becomes version 1.1.0. `api/adapters/access.yaml` is removed.

| Call | Answer |
|---|---|
| `GET /clusters` | As today, and each cluster can have `has_kubeconfig` |
| `GET /clusters/{name}` | As today, and the cluster can have `has_kubeconfig` |
| `GET /clusters/{name}/kubeconfig` (new, optional) | `{"kubeconfig": "<base64>"}` |

- **`has_kubeconfig`** is a boolean. Not there means `false`. It only tells the form what to show. The answer of the third call decides.
- **`404` on the third call** means that there is no kubeconfig for this cluster. So an inventory of today works with no change: it has no such path, and the user pastes a kubeconfig.
- The limits are the ones of the other calls: 10 seconds, 8 MiB, no redirect, a bearer token when one is set.
- The rules of what a kubeconfig may hold do not change: inline data only, no `exec`, no file names, and a `server` with `https://`.
- The service should answer the third call with `Cache-Control: no-store`, and should log who asked.

**In Go,** an inventory can implement one more interface. Without it, the inventory has no kubeconfigs:

```go
// KubeconfigSource is a ClusterInventory that also has admin kubeconfigs.
type KubeconfigSource interface {
    // Kubeconfig returns ErrNotFound when it has none for this cluster.
    Kubeconfig(ctx context.Context, name string) ([]byte, error)
}
```

`InventoryCluster` gets the field `HasKubeconfig`. `ClusterAccessProvider`, `WithAccessProvider` and the package `pkg/adapter/access` are removed.

## 5. Where a kubeconfig comes from

Every action that logs in to a cluster uses the first of these that is there:

1. The kubeconfig in the request.
2. The `kubeconfig_ref` that the cluster stores.
3. The inventory of the cluster, when it is not `builtin`.

A source that is there but fails stops the action with its error. The next one is not tried, so a broken ref never hides behind the inventory.

This helps more than the onboarding:

| Action | Today with a pasted kubeconfig | With an inventory that has it |
|---|---|---|
| Rotate token, Change address | Paste it again | Nothing to paste |
| A change that waits for an approval | Refused, a ref is needed | Works. The kubeconfig is read when the change runs |
| Offboard | The ServiceAccount and its `cluster-admin` token stay on the cluster | runtime-manager logs in and removes them, unless another cluster uses them too |

## 6. What the user sees

**Admin > Sources > Inventories** gets **Add inventory**, for admins. It is the dialog of a catalog source with fewer fields:

```
Add inventory
  Name        [ cmdb ]
  URL         [ https://cmdb.example.com/rm ]
  Token       [ ******** ]
  Read every  [ 1 hour ]
  [ Test ]    42 clusters, 40 with a kubeconfig, 1 with an error
              C2   the name must be a DNS label
                                    [ Cancel ] [ Add ]
```

- **Test** reads the list and saves nothing. It never asks for a kubeconfig.
- An inventory of the UI has **Edit** and **Delete**. One of the server config is read only.
- An `http://` URL shows a warning: the token and the kubeconfigs are sent as plain text.

**Clusters > Onboard cluster:**

```
Onboard cluster
  From         [ cmdb ]        or "Paste a kubeconfig"
  Cluster      [ staging-1 ]   a list with a search box
  Kubeconfig   from cmdb       or the box of today
  ArgoCD       [ home-lab ]
  > Advanced
```

- With no inventory, the form is the one of today.
- The list shows the name, the labels and the server. A cluster that runtime-manager has already is shown, but it cannot be picked.
- When the cluster has `has_kubeconfig`, the box is hidden behind "Paste another one". When not, the box is there and is needed for the ServiceAccount login.
- When the list cannot be read, the form shows the reason, and the user can still paste a kubeconfig.

**Rotate token** and **Change address** say "Leave it empty to get it from cmdb" for a cluster of an inventory. The **Offboard** dialog keeps its warning about the ServiceAccount for a `builtin` cluster. For a cluster of an inventory it says that runtime-manager asks the inventory for a kubeconfig, and that the ServiceAccount stays when there is none.

## 7. API

All calls are for admins, except `GET /v1/inventories`, which every role reads.

| Call | What |
|---|---|
| `GET /v1/inventories` | Adds `managed_in`, `url`, `interval_seconds`, `has_token` and `hidden` |
| `POST /v1/inventories` | Creates one |
| `GET`, `PATCH`, `DELETE /v1/inventories/{i}` | One inventory. `PATCH` and `DELETE` need `If-Match` |
| `POST /v1/inventories:test` | Reads the list and saves nothing |
| `GET /v1/inventories/{i}/clusters` | The clusters of the inventory, read now. Each has `name`, `labels`, `env`, `provider`, `server`, `has_kubeconfig`, `state` (empty when runtime-manager does not have it) and `error` |

- No call of the API returns a kubeconfig.
- `interval_seconds` is 60 to 86400. The default is 3600.
- The rules for the name, the URL, the token and the `409` of a config entry are the ones of a catalog source. A new URL removes the stored token, unless the same call sends one.
- `POST /v1/clusters` does not change, except that `access.provider` is removed. With an inventory and no kubeconfig, the server asks the inventory.
- `access_provider` leaves the answer of a cluster.

## 8. Data and server

Migration `0013` adds one table, `inventories`: `name`, `url`, `interval_seconds`, `token_ref`, `rv` and 2 times. It has its own sequence and a trigger that tells the leader, like `catalog_sources`. Tokens go to the encrypted `credentials` table. The column `clusters.access_provider` stays for now and is not used, so that a rollback works.

The server follows the rules that the catalog sources have already:

- One lookup for every replica: the config first, then the table. The config wins for a name that is in both.
- A failed lookup is an error, never "no such inventory".
- The leader starts, restarts and stops its loops when the table changes, with no restart.
- A re-read that runs during an edit or a delete writes nothing: it checks the row and its `rv` in the same transaction.

**Delete an inventory.** Its clusters stay, keep their labels and become `builtin`. Each one gets an audit row. From then on, runtime-manager cannot get their kubeconfigs, so an offboard leaves the ServiceAccount there. The dialog says this and shows how many clusters use the inventory.

**Move an inventory from the config to the UI:** remove it from the config, restart, then add it with the same name. Its clusters follow it again.

## 9. Security

An inventory with kubeconfigs is a strong position: it holds the admin login of every cluster. This was true for the access adapter too.

- **The kubeconfig is never stored** and never in an answer, a log, an audit row, an event, a trace or an error. Tests look for a marker token in each of them.
- **It is read only when an action needs it:** never in a re-read, a test or the list of the form.
- **A new URL removes the token,** so an admin cannot send a token that they cannot read to a server of their own.
- The server calls the URL that an admin gives. This is the rule of today for ArgoCD and for a catalog source.
- Only admins can list the clusters of an inventory, because the list has the addresses of clusters that runtime-manager does not manage.

## 10. Upgrade and rollback

**Who must act:** only an install that has `access_providers` in its config, sends `access.provider`, or has Go code with `WithAccessProvider`.

- The server does not start with `access_providers` in the config. The error says what to do: serve the kubeconfig from your inventory. So nobody loses an adapter without seeing it.
- `access.provider` in a request answers `400` with the same advice.
- Clusters that were onboarded with an access provider keep working, because ArgoCD has its own token. To let runtime-manager log in to them again, put them in an inventory and send their `POST /v1/clusters` with it.

**Rollback to 0.6.0:** `helm rollback` is enough. The inventories of the UI then stop, and their clusters keep their labels. An install that used `access_providers` puts it back in the config.

## 11. Tests

- **Contract:** the new call and field, an inventory of version 1.0.0 that has no third call, a `404`, an answer that is not base64, and a kubeconfig that runs a command.
- **Order of sources:** each row of section 5, and that a failed one stops the action.
- **Store, API and leader:** the tests that the catalog sources have, for the new table.
- **Secrets:** the marker token of section 9.
- **UI:** pick a cluster with and without a kubeconfig, an inventory that is down, a cluster that is there already, and no inventory at all.
- **e2e:** add an inventory through the API, onboard the kind cluster from it with no kubeconfig in the request, then offboard it and see that the ServiceAccount is gone.

`adapter-check inventory` gets the flag `--kubeconfig-of NAME`. It asks for one kubeconfig, checks it in memory and drops it. `adapter-check access` is removed.

## 12. Calls made in this design

The owner did not decide these. Each can change:

- The adapter keeps the name "inventory".
- `has_kubeconfig` is only a hint, and `404` is the real answer.
- A server with `access_providers` in its config does not start, in place of a warning.
- Clusters of a deleted inventory become `builtin`.
- Removing `env` and `provider` from a cluster is not in this design, so the protocol still has both. A later release that removes them changes the protocol again.
- Import and adopt of a running addon moves behind this work.
