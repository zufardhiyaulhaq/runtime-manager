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
