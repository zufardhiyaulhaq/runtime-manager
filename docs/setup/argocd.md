# ArgoCD permissions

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

The account also needs an API key: `accounts.runtime-manager: apiKey` in `argocd-cm`. Then an ArgoCD admin makes the token:

```console
argocd account generate-token --account runtime-manager
```

Why each part is needed:

- `clusters` on `*`: runtime-manager finds cluster records with a list (`GET /api/v1/clusters`, or `?server=`; it filters names itself, because ArgoCD's `?name=` filter returns only the first match), creates and updates them at onboarding and on every login change, and deletes them by server URL when an endpoint changes or a cluster is offboarded.
- `projects` on `addons-*`: each cluster gets its own AppProject, `addons-<cluster>`.
- `applications` in `addons-*`: each addon is an Application in its cluster's project.

[Adopting a cluster](../concepts/clusters.md#adopt-a-cluster-argocd-already-has) needs no more than this policy. It reads the cluster records (`clusters, get`), reads and writes the project `addons-<cluster>`, and writes the Applications in it. It never writes a cluster record. So for a token that is used only to adopt, `clusters, get` is enough: `create`, `update` and `delete` on `clusters` are for onboarding.

A token without `clusters, get` does not get an error from the list call. ArgoCD returns an empty list, so runtime-manager sees every cluster as missing.

## A proxy in front of ArgoCD

A proxy or an ingress between runtime-manager and ArgoCD must pass `%2F` in paths unchanged: the delete of a cluster record has the server in its path, as `/api/v1/clusters/https%3A%2F%2F10.0.0.10%3A6443`. Some proxies refuse such a path or change it. Then a move keeps the old record, and an offboard shows the error and ends `FAILED` after `reconcile.operation_timeout`. Correct the proxy, or delete the record in ArgoCD by hand. Then send the call again.

### Redirects

The `url` of an ArgoCD instance must be the address that answers. runtime-manager follows a redirect only when it is a `307` or a `308` to the same host name, at most 3 in a row, never from `https` to `http`, and only when the query stays the same. argocd-server itself sends such a `307` from `http` to `https`. Its address has the path without the encoding (`/` in place of `%2F`), and with `--rootpath` also the root path in front. runtime-manager sends the path with its encoding again, so a delete of a cluster record works there too.

Every other redirect is an error, for example a `301` from a load balancer or a `302` to a login page: `ArgoCD answered with a redirect to https://argocd.example.com/api/version: set the url of the ArgoCD instance to the address that answers`. After a `301` or a `302`, a create would arrive as a read, and ArgoCD would save nothing. Another host must not get the token.

To correct it, send `PATCH /v1/argocd-instances/<i>` with the new `url`, and set the token again.

## Set or change the token

In the UI, click **Set token** (or **Change token**) on the instance in **Admin > ArgoCD**. With the API, `PUT /v1/argocd-instances/<i>/credentials` does the same. Both store the token of an instance. runtime-manager first tests it with a call to ArgoCD. When the instance has clusters that are `READY` or `OFFBOARDING`, it also looks for their records in ArgoCD. An onboarding that is not finished does not count, also not while it is removed. The token must see at least one of them, with the same name and server. This proves that the url is the one of the right ArgoCD. In another ArgoCD every addon looks uninstalled.

When no record matches, the call answers `409` and nothing is stored. A token that was stored before stays. The answer says which clusters it looked for. Check these points in this order:

1. **The url.** Is it the ArgoCD that has these clusters? If not, correct it with `PATCH /v1/argocd-instances/<i>`.
2. **The permissions.** Does the token have `clusters, get`? ArgoCD leaves out the records that a token may not read, and gives no error.
3. **The records.** If somebody deleted them in ArgoCD, register one of the clusters there again, with the same name and server. Then send the call again.

Every ArgoCD can have a record at `https://kubernetes.default.svc`, for the cluster that it runs in. So that record proves nothing, whatever its name is. For such a cluster, the project `addons-<cluster>` with the label `runtime-manager.io/managed-by=runtime-manager` must be there too. If it was deleted, create it again with the label.

**While an instance has no token**, runtime-manager sends nothing to its ArgoCD:

- A call that needs ArgoCD, such as an onboarding, an adopt, a token rotation or an endpoint change, answers `422` and changes nothing.
- An install, an uninstall and an offboard are accepted, and wait. The message of the Operation says that the token is missing. Nothing is reported as installed, uninstalled or offboarded.
- The hourly refresh of credentials waits too. The state and health of the addons are the last known ones.

When the token is there again, all of it goes on.

## Move an ArgoCD to a new URL

A change of the `url` removes the stored token. So the token never goes to an address that it was not tested with. Every move needs the token again. A `/` at the end of the url is no change.

### The same ArgoCD with a new address

Use this for a new DNS name, a new ingress, or a change from `http` to `https`.

1. Make sure that ArgoCD answers at the new address.
2. Read the instance and keep its `ETag`. Then change the url:

   ```console
   curl -i http://localhost:8080/v1/argocd-instances/main -H "Authorization: Bearer $TOKEN"

   curl -X PATCH http://localhost:8080/v1/argocd-instances/main \
     -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -H 'If-Match: "ETAG"' \
     -d '{"url": "https://argocd-new.example.com"}'
   ```

3. Set the token again. It can be the same token:

   ```console
   curl -X PUT http://localhost:8080/v1/argocd-instances/main/credentials \
     -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
     -d '{"token": "ARGOCD_API_TOKEN"}'
   ```

If the url was a mistake, send the `PATCH` again with the old url, and then the token.

**An onboarding that is not finished.** A new url can be another ArgoCD, so runtime-manager forgets which records it made for a cluster that is `ONBOARDING`, also while it [removes such a cluster](../concepts/clusters.md#remove-an-onboarding-that-is-not-finished). After a plain rename, the record is still there. The next onboard call then answers `409` and names `:adopt`. You have 2 ways to go on:

- [Adopt the cluster](../concepts/clusters.md#adopt-a-cluster-argocd-already-has). Its record and login then stay as they are, and runtime-manager does not rotate the token.
- Delete the record in ArgoCD, and send the onboard call again.

You can also [remove the onboarding](../concepts/clusters.md#remove-an-onboarding-that-is-not-finished). runtime-manager then deletes no record that it forgot, and the message of the Operation says where to look.

When the old url was the wrong ArgoCD, the record of such an onboarding stays there, and maybe its project `addons-<cluster>`. Delete them there by hand.

### A new ArgoCD installation

Use this when a new ArgoCD replaces the old one and takes over its clusters. The new one must have the same cluster records, projects and Applications **before** you set the token. runtime-manager finds only the cluster records by itself. If an Application is missing, it creates the Application of an installed addon again, but an uninstall or an offboard that is waiting takes it as removed.

The new ArgoCD must run in the same namespace: the `namespace` of an instance cannot change while a cluster uses it (`409`). The server `https://kubernetes.default.svc` is the cluster that ArgoCD runs in. If the new ArgoCD runs in another cluster, release or offboard the cluster with this server first.

1. Set the instance to `draining` with `PATCH /v1/argocd-instances/<i>`, so it takes no new clusters.
2. Wait until no Operation of its clusters is `RUNNING`. Start no change until the move is done.
3. Change the `url` to the new ArgoCD. From now on runtime-manager does nothing for this instance.
4. Stop the application controller of the old ArgoCD, so that 2 ArgoCDs never sync the same cluster.
5. Copy the data with `argocd admin export` and `argocd admin import`. Check in the new ArgoCD that all clusters, all projects `addons-*` and all their Applications are there.
6. Give the runtime-manager account in the new ArgoCD the policy above, and make a token.
7. Set the token with `PUT /v1/argocd-instances/<i>/credentials`.
8. Set the instance to `active` again.

Do not delete the Applications in the old ArgoCD while its application controller runs: that can delete the addons on the clusters.

When you do not want to copy the data, register the new ArgoCD as a second instance. Then offboard each cluster with `mode=orphan`, onboard it on the new instance, and [import and adopt](../concepts/import-and-adopt.md) its addons.

## Permissions on the target cluster

The `serviceaccount-token` login uses an admin kubeconfig of the target cluster, which you paste or which comes from an [inventory](../concepts/inventories.md#the-kubeconfig). The other logins need none. An onboarding, a move of the address, a token rotation and an offboard use it, and so does the hourly refresh when a CA ref has a new value. A user with `cluster-admin` is enough. A user with less needs:

| Resource | Verbs | Where |
|---|---|---|
| `serviceaccounts` | `get`, `create`, `delete` | the namespace of the ServiceAccount (`kube-system` by default) |
| `secrets` | `get`, `list`, `create`, `delete` | the same namespace |
| `clusterrolebindings` | `get`, `create`, `delete` | the cluster |
| `clusterroles` | `bind` | the ClusterRole that ArgoCD gets (`cluster-admin` by default) |

`list` on `secrets` must be for the whole namespace. runtime-manager uses it to find its own token Secrets, and before it deletes the ServiceAccount, to see whether another login uses it. When `list` is forbidden, an onboarding fails, and a rotation cannot delete the old token. An offboard still ends, but the ServiceAccount, its ClusterRoleBinding and the token Secrets stay. The last message of the Operation says why.

