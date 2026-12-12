# Namespaces

runtime-manager can manage the namespaces of a cluster, with their labels and annotations, through the same API as addons.

```
GET    /v1/clusters/<c>/namespaces
PUT    /v1/clusters/<c>/namespaces/<ns>      {"labels": {...}, "annotations": {...}}
DELETE /v1/clusters/<c>/namespaces/<ns>
```

`PUT` and `DELETE` need the operator role.

## How it works

All the namespaces of a cluster go into one ArgoCD Application, `<cluster>-namespaces`, made from the `system-namespaces` addon. Its chart ships with each release ([charts/system-namespaces](../../charts/system-namespaces)).

## Safe by default

- Each Namespace carries `Prune=false`. Removing a namespace from runtime-manager stops managing it. It never deletes a namespace that still has workloads.
- Uninstalling an addon or offboarding a cluster never deletes namespaces.
- A namespace delete is an Operation, so an [approval rule](approval.md) can hold it for review (`namespace-delete`).
