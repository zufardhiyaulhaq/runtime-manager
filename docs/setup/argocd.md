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

The account also needs an API key: `accounts.runtime-manager: apiKey` in `argocd-cm`.

Why each part is needed:

- `clusters` on `*`: runtime-manager finds cluster records with a list (`GET /api/v1/clusters`, or `?server=`; it filters names itself, because ArgoCD's `?name=` filter returns only the first match), creates and updates them at onboarding and on every login change, and deletes them by server URL when an endpoint changes or a cluster is offboarded.
- `projects` on `addons-*`: each cluster gets its own AppProject, `addons-<cluster>`.
- `applications` in `addons-*`: each addon is an Application in its cluster's project.

[Adopting a cluster](../concepts/clusters.md#adopt-a-cluster-argocd-already-has) needs no more than this policy. It reads the cluster records (`clusters, get`), reads and writes the project `addons-<cluster>`, and writes the Applications in it. It never writes a cluster record. So for a token that is used only to adopt, `clusters, get` is enough: `create`, `update` and `delete` on `clusters` are for onboarding.

A token without `clusters, get` does not get an error from the list call. ArgoCD returns an empty list, so runtime-manager sees every cluster as missing.

## Permissions on the target cluster

The `serviceaccount-token` login uses an admin kubeconfig of the target cluster, from an [access provider](../concepts/access-providers.md). The other logins need none. An onboarding, a move of the address, a token rotation and an offboard use it, and so does the hourly refresh when a CA ref has a new value. A user with `cluster-admin` is enough. A user with less needs:

| Resource | Verbs | Where |
|---|---|---|
| `serviceaccounts` | `get`, `create`, `delete` | the namespace of the ServiceAccount (`kube-system` by default) |
| `secrets` | `get`, `list`, `create`, `delete` | the same namespace |
| `clusterrolebindings` | `get`, `create`, `delete` | the cluster |
| `clusterroles` | `bind` | the ClusterRole that ArgoCD gets (`cluster-admin` by default) |

`list` on `secrets` must be for the whole namespace. runtime-manager uses it to find its own token Secrets, and before it deletes the ServiceAccount, to see whether another login uses it. When `list` is forbidden, an onboarding fails, and a rotation cannot delete the old token. An offboard still ends, but the ServiceAccount, its ClusterRoleBinding and the token Secrets stay. The last message of the Operation says why.

