# One adapter for clusters, and add it in the UI

Status: approved 2027-01-01. Target release: 0.7.0 (breaking). The owner does not want compatibility code: nobody uses these parts yet.

## 1. Problem

To onboard a cluster that ArgoCD does not know, runtime-manager needs 2 things: what the cluster is (address, CA, labels), and an admin kubeconfig for the first login. Today 2 adapters give them:

| Adapter | Gives |
|---|---|
| `ClusterInventory` | The address, the CA and the labels |
| `ClusterAccessProvider` | The admin kubeconfig |

This has 4 problems:

1. **Each adapter knows half of a cluster.** The system that has the list of clusters usually knows how to reach them too. Today its owner builds 2 services, with 2 contracts and 2 config entries.
2. **Both need the server config and a restart.** The UI cannot add them.
3. **A cluster has 2 fields that labels do already.** `env` and `provider` are typed next to the labels, but a selector reads only the labels. So a cluster with the environment `prod` and no label `env` does not match `env=prod`, and nothing says so. Both fields are also in the protocol.
4. **The Onboard form cannot use the adapters well.** It cannot choose an access provider. It can choose an inventory, but the user must type the cluster name, because no API call lists the clusters of an inventory.

## 2. Goal and non-goals

**Goal:** an admin adds an inventory in the UI, picks a cluster from its list, chooses an ArgoCD instance and presses **Onboard**. Nothing is pasted when the inventory has the kubeconfig. A cluster has labels, and no other field for such facts.

**Non-goals:**
- Onboarding by itself. An inventory never starts an onboarding, also not for a new cluster in its list.
- Onboarding many clusters in one step.
- Approval gates and event sinks in the UI. They stay in the server config.
- Inventories of a private build (`WithClusterInventory`) in the UI. They stay in the config.
- A required label, or a fixed list of label keys.
- Another way to keep a kubeconfig. It is held in memory for one action, as today.

## 3. Approaches

| | What | Trade-off |
|---|---|---|
| A. One adapter, the kubeconfig is a separate call (chosen) | The inventory gets a third call that gives the kubeconfig of one cluster. The access adapter is removed. | One thing to build and to add. It breaks users of `access_providers`. |
| B. One adapter, the kubeconfig is in the list | `GET /clusters` also holds each kubeconfig. | One call less. But the list is read every hour, so the admin login of every cluster travels every hour and is in memory all together. |
| C. Keep 2 adapters, add both to the UI | 2 tables, 2 dialogs, 2 choices in the form. | No break. The user still has to understand 2 adapters. |

The owner asked for one adapter that has the clusters and their kubeconfigs, and picked A.

## 4. The protocol

`api/adapters/inventory.yaml` becomes version 2.0.0: it loses `env` and `provider` and gets the third call. `api/adapters/access.yaml` is removed.

| Call | Answer |
|---|---|
| `GET /clusters` | Each cluster has `name`, `labels`, `endpoint` and `has_kubeconfig` |
| `GET /clusters/{name}` | The same for one cluster |
| `GET /clusters/{name}/kubeconfig` (new, optional) | `{"kubeconfig": "<base64>"}` |

- **`has_kubeconfig`** is a boolean. Not there means `false`. It only tells the form what to show. The answer of the third call decides.
- **`404` on the third call** means that there is no kubeconfig for this cluster. So a service that has no kubeconfigs does not build this path, and the user pastes one.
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
| `GET /v1/inventories` | Adds `managed_in`, `url`, `interval_seconds`, `has_token`, `hidden` and `clusters` (how many clusters use it) |
| `POST /v1/inventories` | Creates one |
| `GET`, `PATCH`, `DELETE /v1/inventories/{i}` | One inventory. `PATCH` and `DELETE` need `If-Match` |
| `POST /v1/inventories:test` | Reads the list and saves nothing |
| `GET /v1/inventories/{i}/clusters` | The clusters of the inventory, read now. Each has `name`, `labels`, `server`, `has_kubeconfig`, `state` (empty when runtime-manager does not have it) and `error` |

- No call of the API returns a kubeconfig.
- `interval_seconds` is 60 to 86400. The default is 3600.
- The rules for the name, the URL, the token and the `409` of a config entry are the ones of a catalog source. A new URL removes the stored token, unless the same call sends one.
- `POST /v1/clusters` loses `env`, `provider` and `access.provider`. With an inventory and no kubeconfig, the server asks the inventory.
- `env`, `provider` and `access_provider` leave the answer of a cluster, and `env` and `provider` leave the adopt call. An adopt takes the labels of the ArgoCD record, with the labels of the request on top.
- The API and the config are strict already, so a request or a config with a removed field is refused as an unknown field.

## 8. Data and server

Migration `0013` adds one table, `inventories`: `name`, `url`, `interval_seconds`, `token_ref`, `rv` and 2 times. It has its own sequence and a trigger that tells the leader, like `catalog_sources`. Tokens go to the encrypted `credentials` table.

The same migration removes the columns `env`, `provider` and `access_provider` of `clusters`. Before that, it copies `env` and `provider` into the labels of each cluster, when they are set and the label is not there yet. Cluster events carry `labels` in place of `env`.

The server follows the rules that the catalog sources have already:

- One lookup for every replica: the config first, then the table. The config wins for a name that is in both.
- A failed lookup is an error, never "no such inventory".
- The leader starts, restarts and stops its loops when the table changes, with no restart.
- A re-read that runs during an edit or a delete writes nothing: it checks the row and its `rv` in the same transaction.

**Delete an inventory.** Its clusters stay, keep their labels and become `builtin`. Each one gets an audit row. From then on, runtime-manager cannot get their kubeconfigs, so an offboard leaves the ServiceAccount there. The dialog says this and shows how many clusters use the inventory.

**Move an inventory from the config to the UI:** remove it from the config, restart, then add it with the same name. Its clusters follow it again.

### 8.1 Labels in the other places

- An approval rule loses `env:`. Use `cluster_selector: {env: prod}`.
- `.Cluster.Env` and `.Cluster.Provider` leave the value templates. Use `.Cluster.Labels.env`.
- The cluster list loses its columns for them, and the onboard and adopt forms lose the 2 inputs. The filter searches labels already.

## 9. Security

An inventory with kubeconfigs is a strong position: it holds the admin login of every cluster. This was true for the access adapter too.

- **The kubeconfig is never stored** and never in an answer, a log, an audit row, an event, a trace or an error. Tests look for a marker token in each of them.
- **It is read only when an action needs it:** never in a re-read, a test or the list of the form.
- **A new URL removes the token,** so an admin cannot send a token that they cannot read to a server of their own.
- The server calls the URL that an admin gives. This is the rule of today for ArgoCD and for a catalog source.
- Only admins can list the clusters of an inventory, because the list has the addresses of clusters that runtime-manager does not manage.

## 10. Upgrade and rollback

Back up the database first. The migration removes 3 columns, so 0.6.0 does not run on the new schema. The way back is the backup.

Remove `access_providers` from the config, and replace `env:` in approval rules, before the upgrade. Replace `.Cluster.Env` and `.Cluster.Provider` in stored values. A value that still has them fails to render: the addon keeps its old values, and `last_error` says why.

## 11. Tests

- **Contract:** the new call and field, a service with no third call, a `404`, an answer that is not base64, and a kubeconfig that runs a command.
- **Labels:** the migration copies both fields and keeps a label that is there, and events carry the labels.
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
- Clusters of a deleted inventory become `builtin`.
- The migration keeps the values of `env` and `provider` as labels.
- Import and adopt of a running addon moves behind this work.
