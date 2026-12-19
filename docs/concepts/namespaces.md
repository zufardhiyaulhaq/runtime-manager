# Namespaces

runtime-manager can manage the namespaces of a cluster, with their labels and annotations. Use the API or the Namespaces tab of a cluster in the [UI](ui.md).

```
GET    /v1/clusters/<c>/namespaces
GET    /v1/clusters/<c>/namespaces/<ns>
PUT    /v1/clusters/<c>/namespaces/<ns>      {"labels": {...}, "annotations": {...}}
DELETE /v1/clusters/<c>/namespaces/<ns>
```

`PUT` and `DELETE` need the operator role. The cluster must be `READY`.

## The chart

runtime-manager has the chart `system-namespaces` built in. You add nothing to the catalog. By default ArgoCD reads the chart from the public Helm repository of runtime-manager, `https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases`. That URL redirects to `zufardhiyaulhaq.com`, so a firewall must allow both hosts.

If your ArgoCD cannot reach that URL, put the chart in a Helm repository that it can reach, and set `namespaces.chart` in the config. The chart is in this repository, in [charts/system-namespaces](../../charts/system-namespaces). These commands make the files of a Helm repository from a clone:

```console
helm package charts/system-namespaces -d charts-repo
helm repo index charts-repo --url https://charts.example.com
```

Serve the folder `charts-repo` at that URL with any web server, or add the `.tgz` to a Helm repository that you have. Then set the URL in the config:

```yaml
namespaces:
  chart:
    repo_url: https://charts.example.com
```

`chart` and `target_revision` default to the built-in values. See [Configuration](../reference/configuration.md#namespaces) for every key.

The name `system-namespaces` is reserved. A catalog addon with this name is refused: the API answers `422`, and a [git catalog](git-catalog.md) or [HTTP catalog](http-catalog.md) skips the entry and lists the reason in the `errors` of the source.

## Add, change and remove a namespace

```console
curl -X PUT $RM/v1/clusters/c1/namespaces/team-a -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"labels": {"team": "a"}}'
```

The answer is the namespace (`201`), not an Operation. ArgoCD normally makes it on the cluster within some minutes. When that fails, the `last_error` of the cluster starts with `namespaces:`, or the Application `<cluster>-namespaces` in ArgoCD shows why.

To change or remove a namespace, send its `ETag` in `If-Match`. A `PUT` replaces all labels and annotations. Annotation keys that start with `argocd.argoproj.io/` or `helm.sh/` are refused with `422`, because they can make ArgoCD or Helm delete the namespace.

## In the UI

Open the cluster and pick the **Namespaces** tab. The operator and admin roles see these actions. Viewers see the list only.

- **Create namespace**: type the name (a DNS label) and add label and annotation rows. Press **Create**.
- **Edit** on a row: change the labels and annotations, and press **Save**. Save replaces all of them. When somebody else changed the namespace after you opened the dialog, the dialog says so. Press **Reload** to see the new values, then make your change again.
- **Stop managing** on a row: confirm, and runtime-manager stops managing the namespace. The namespace and its workloads stay on the cluster. When an approval rule holds the change, the dialog links to the Operation that waits.
- **Manage again** on a row that is not managed: check the labels and annotations, and press **Manage again**.

Rows that are not managed are grey and come after the managed rows. No action removes a row.

## Protected names

A `PUT` that makes a new namespace answers `422` for these names:

- `kube-system`, `kube-public`, `kube-node-lease` and `default`
- the namespace of the ArgoCD instance of the cluster, for example `argocd`

ArgoCD tracking on these namespaces can harm the cluster or ArgoCD itself. A namespace with one of these names that runtime-manager manages already stays as it is, and you can still change it.

## A namespace that exists already

You can add a namespace that exists on the cluster already. The Application `<cluster>-namespaces` then manages it and sets its labels and annotations. runtime-manager reaches a cluster only through ArgoCD, so it cannot check this first. If another ArgoCD Application has the same namespace in its manifests, the 2 Applications both claim it and can change each other's labels.

## How it works

All the namespaces of a cluster go into one ArgoCD Application, `<cluster>-namespaces`, made from the built-in `system-namespaces` chart, or from `namespaces.chart` when it is set. When the chart reference changes, the Application of each cluster is written again. The namespaces stay.

## Safe by default

- runtime-manager never deletes a namespace on a cluster. Each Namespace carries `Prune=false,Delete=false`, and the Application never prunes. A `DELETE` only stops the management: the namespace stays, with its labels and its workloads.
- Uninstalling an addon or offboarding a cluster never deletes namespaces.
- A `DELETE` takes effect at once (`204`). An [approval rule](approval.md) with the kind `namespace-delete` can hold it. The answer is then `202` with an Operation that waits.
