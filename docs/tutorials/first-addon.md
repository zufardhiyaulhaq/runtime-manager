# Your first addon

This tutorial puts one addon in the catalog and installs it on a cluster. You need a running runtime-manager with an ArgoCD instance (see [Install](../setup/install.md)) and an admin token. The install guide shows how to reach the service at `http://localhost:8080` and how to read the token.

```console
export RM=http://localhost:8080
export TOKEN=...   # the admin token
```

## Before you start

The `serviceaccount-token` login needs an admin kubeconfig of the target cluster. runtime-manager uses it once to make the ServiceAccount and its token, and never stores it. The pods of runtime-manager must reach the `server` in it. It must hold its token or certificates inline, and must run no command: see [what a kubeconfig may hold](../concepts/clusters.md#what-a-kubeconfig-may-hold).

## 1. Onboard a cluster

In the UI:

1. Go to **Clusters** and press **Onboard cluster**.
2. Paste the kubeconfig, or choose the file. The form shows the server and the user that it found.
3. Put `c1` in **Name** and pick the ArgoCD instance.
4. Press **Onboard**.

When ArgoCD reaches the cluster at another address than the one in the kubeconfig, open **Advanced** and change **Server for ArgoCD**. More in [the UI](../concepts/ui.md#onboard-a-cluster).

Onboarding does all the work before it answers, so it can take some time. Then the page of the cluster opens, and its state is `READY`. Go on with [step 2](#2-add-an-addon-to-the-catalog).

### The same with the API

With the API, this example reads the kubeconfig from a Kubernetes Secret, so turn on the `k8s_secret` store.

Keep these Secrets in a namespace of their own, `runtime-manager-kubeconfigs`. Do not use the release namespace `runtime-manager`. The pod would then get read access to `runtime-manager-env`, which holds the database key and the admin token, and an operator who writes a `kubeconfig_ref` could point it at that Secret.

Create the namespace before the upgrade, because the chart puts a Role in each listed namespace:

```console
kubectl create namespace runtime-manager-kubeconfigs
```

Add this to `values.yaml`, next to the `config.auth` part of the install guide:

```yaml
config:
  credential_stores:
    k8s_secret:
      namespaces: [runtime-manager-kubeconfigs]
```

Then upgrade the release and create the Secret in the `runtime-manager-kubeconfigs` namespace. If you [installed from a clone](../setup/install.md#install-from-a-clone), use the chart path and the `--set` options of your last install or upgrade, with the same tag. The ref `k8s-secret://<namespace>/<name>/<key>` of the next step points to it:

```console
helm upgrade runtime-manager runtime-manager/runtime-manager \
  --version 0.9.0 -n runtime-manager -f values.yaml

kubectl -n runtime-manager-kubeconfigs create secret generic c1-kubeconfig \
  --from-file=kubeconfig=/path/to/c1-admin.kubeconfig

kubectl -n runtime-manager rollout status deploy/runtime-manager
```

The upgrade replaces the pods, and this ends a `kubectl port-forward` to them. Start it again.

Give the cluster a name, the ArgoCD instance, and how ArgoCD logs in to it. `server` is the address at which ArgoCD reaches the API server of the cluster.

```console
curl -X POST $RM/v1/clusters -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "name": "c1",
  "argocd_instance": "main",
  "labels": {"env": "dev", "provider": "onprem"},
  "argocd_endpoint": {"server": "https://10.0.0.10:6443"},
  "auth": {"strategy": "serviceaccount-token"},
  "access": {"kubeconfig_ref": "k8s-secret://runtime-manager-kubeconfigs/c1-kubeconfig/kubeconfig"}
}'
```

The call does all the work before it answers, so it can take some time. The answer is `201` with the cluster, and its `state` is `READY`. There is no Operation to follow.

`auto_installs` in the answer is empty here, because the catalog has no addon yet. When an addon has an `install_selector` that matches the labels of a new cluster, its install is in this list, with an `operation_id`.

If the call fails, the answer says why. Correct it and send the call again: it is safe to repeat. More in [Clusters](../concepts/clusters.md).

## 2. Add an addon to the catalog

An addon is a name and a default namespace. A version points to a Helm chart.

```console
curl -X POST $RM/v1/addons -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "name": "podinfo",
  "category": "demo",
  "target_namespace": "podinfo"
}'

curl -X POST $RM/v1/addons/podinfo/versions -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "version": "6.16.0",
  "artifact": {"repo_url": "https://charts.example.com", "chart": "podinfo", "target_revision": "6.16.0"},
  "default_values": {"replicaCount": 1},
  "status": "default"
}'
```

Use the address of your own Helm repository in `repo_url`. ArgoCD must reach it. The public repository of podinfo is `https://stefanprodan.github.io/podinfo`. See the [addon catalog](../concepts/addon-catalog.md) for overlays, schemas and statuses. You can also keep the catalog in [git](../concepts/git-catalog.md).

## 3. Preview, then install

Preview shows the final values and the ArgoCD Application. It writes nothing.

```console
curl -X POST "$RM/v1/clusters/c1/instances/podinfo:preview" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"addon": "podinfo"}'

curl -X PUT $RM/v1/clusters/c1/instances/podinfo \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"addon": "podinfo"}'
```

The version is the default one, because the request names none. The answer of the `PUT` has the `instance` and the `operation`. Follow the Operation with its `id`:

```console
curl -H "Authorization: Bearer $TOKEN" $RM/v1/operations/OPERATION_ID
```

When its `state` is `SUCCEEDED`, ArgoCD has synced the chart and the addon is healthy. Until then, `message` says what it waits for.

## 4. Upgrade

Add the new version to the catalog. It has no `status`, so it is `available`, and 6.16.0 stays the default:

```console
curl -X POST $RM/v1/addons/podinfo/versions -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "version": "6.17.0",
  "artifact": {"repo_url": "https://charts.example.com", "chart": "podinfo", "target_revision": "6.17.0"},
  "default_values": {"replicaCount": 1}
}'
```

A change of an instance needs the `ETag` that you saw, in `If-Match`. So read the instance first. `-i` shows the headers:

```console
curl -i -H "Authorization: Bearer $TOKEN" $RM/v1/clusters/c1/instances/podinfo
```

Then `PUT` the instance with the new version, and follow the Operation as before:

```console
curl -X PUT $RM/v1/clusters/c1/instances/podinfo \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -H 'If-Match: "ETAG_FROM_GET"' \
  -d '{"addon": "podinfo", "version": "6.17.0"}'
```

A `PUT` replaces the whole instance. If the instance has `values` of its own, send them again, or they are gone. A rollback is the same call with the older version.

## 5. Remove

The upgrade changed the `ETag`, so read the instance again. Then send:

```console
curl -X DELETE $RM/v1/clusters/c1/instances/podinfo \
  -H "Authorization: Bearer $TOKEN" -H 'If-Match: "ETAG_FROM_GET"'
```

The answer is `202` with the Operation of the uninstall. When it is `SUCCEEDED`, the objects of the addon are gone from the cluster. The instance stays in the list with the state `DISABLED`.

The same steps work in the web UI after you [log in](../setup/login.md). See [UI](../concepts/ui.md).
