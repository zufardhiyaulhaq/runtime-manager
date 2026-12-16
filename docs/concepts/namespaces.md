# Namespaces

runtime-manager can manage the namespaces of a cluster, with their labels and annotations, through the same API as addons.

```
GET    /v1/clusters/<c>/namespaces
GET    /v1/clusters/<c>/namespaces/<ns>
PUT    /v1/clusters/<c>/namespaces/<ns>      {"labels": {...}, "annotations": {...}}
DELETE /v1/clusters/<c>/namespaces/<ns>
```

`PUT` and `DELETE` need the operator role. The cluster must be `READY`.

## Before the first namespace

An admin adds the addon `system-namespaces` to the catalog once, with a default version. Without it, every `PUT` of a namespace answers `422`: `add addon system-namespaces to the catalog, with a default version`.

**1. Put the chart in a Helm repository that your ArgoCD can reach.** The chart is in this repository, in [charts/system-namespaces](../../charts/system-namespaces). Its version is `0.1.0`. It is also in the public Helm repository of runtime-manager, `https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases`. If your ArgoCD can reach that URL, use it as `repo_url` in step 2, and skip the rest of this step. If not, these commands make the files of a Helm repository from a clone:

```console
helm package charts/system-namespaces -d charts-repo
helm repo index charts-repo --url https://charts.example.com
```

Serve the folder `charts-repo` at that URL with any web server. If you have a Helm repository already, add the `.tgz` to it.

**2. Add the addon and its version.** Use the URL of the Helm repository in `repo_url`. `RM` and `TOKEN` are the address of runtime-manager and the admin token, as in [Your first addon](../tutorials/first-addon.md).

```console
curl -X POST $RM/v1/addons -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "name": "system-namespaces",
  "category": "system",
  "target_namespace": "default"
}'

curl -X POST $RM/v1/addons/system-namespaces/versions -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "version": "0.1.0",
  "artifact": {"repo_url": "https://charts.example.com", "chart": "system-namespaces", "target_revision": "0.1.0"},
  "status": "default"
}'
```

You do not install this addon on a cluster. runtime-manager uses it by itself for each cluster that has a namespace here. With a [git catalog](git-catalog.md), add the same 2 objects as files. With an [HTTP catalog](http-catalog.md), send them in the answer.

## Add, change and remove a namespace

```console
curl -X PUT $RM/v1/clusters/c1/namespaces/team-a -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"labels": {"team": "a"}}'
```

The answer is the namespace (`201`), not an Operation. ArgoCD normally makes it on the cluster within some minutes. When that fails, the `last_error` of the cluster starts with `namespaces:`, or the Application `<cluster>-namespaces` in ArgoCD shows why.

To change or remove a namespace, send its `ETag` in `If-Match`. A `PUT` replaces all labels and annotations. Annotation keys that start with `argocd.argoproj.io/` or `helm.sh/` are refused with `422`, because they can make ArgoCD or Helm delete the namespace.

## How it works

All the namespaces of a cluster go into one ArgoCD Application, `<cluster>-namespaces`, made from the default version of the `system-namespaces` addon.

## Safe by default

- runtime-manager never deletes a namespace on a cluster. Each Namespace carries `Prune=false,Delete=false`, and the Application never prunes. A `DELETE` only stops the management: the namespace stays, with its labels and its workloads.
- Uninstalling an addon or offboarding a cluster never deletes namespaces.
- A `DELETE` takes effect at once (`204`). An [approval rule](approval.md) with the kind `namespace-delete` can hold it. The answer is then `202` with an Operation that waits.
