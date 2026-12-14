# Your first addon

This tutorial puts one addon in the catalog and installs it on a cluster. You need a running runtime-manager with an ArgoCD instance (see [Install](../setup/install.md)) and an admin token.

```console
export RM=http://localhost:8080
export TOKEN=...   # the admin token
```

## Before you start

The `serviceaccount-token` login needs an admin kubeconfig of the target cluster. runtime-manager uses it once to make the ServiceAccount and its token, and never stores it. The kubeconfig must hold its token or certificates inline, and must run no command: see [what a kubeconfig may hold](../concepts/access-providers.md#what-a-kubeconfig-may-hold). This example reads it from a Kubernetes Secret, so turn on the `k8s_secret` store.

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

Then upgrade the release and create the Secret in the `runtime-manager-kubeconfigs` namespace. The ref `k8s-secret://<namespace>/<name>/<key>` of the next step points to it:

```console
helm upgrade runtime-manager runtime-manager/runtime-manager \
  --version X.Y.Z -n runtime-manager -f values.yaml

kubectl -n runtime-manager-kubeconfigs create secret generic c1-kubeconfig \
  --from-file=kubeconfig=/path/to/c1-admin.kubeconfig
```

## 1. Onboard a cluster

Give the cluster a name, the ArgoCD instance, and how ArgoCD logs in to it.

```console
curl -X POST $RM/v1/clusters -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "name": "c1",
  "argocd_instance": "main",
  "env": "dev",
  "provider": "onprem",
  "argocd_endpoint": {"server": "https://10.0.0.10:6443"},
  "auth": {"strategy": "serviceaccount-token"},
  "access": {"kubeconfig_ref": "k8s-secret://runtime-manager-kubeconfigs/c1-kubeconfig/kubeconfig"}
}'
```

The call returns an Operation. Follow it with `GET /v1/operations/<id>` until it is `SUCCEEDED`. More in [Clusters](../concepts/clusters.md).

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

Use the address of your own Helm repository in `repo_url`. See the [addon catalog](../concepts/addon-catalog.md) for overlays, schemas and statuses. You can also keep the catalog in [git](../concepts/git-catalog.md).

## 3. Preview, then install

Preview shows the final values and the ArgoCD Application. It writes nothing.

```console
curl -X POST "$RM/v1/clusters/c1/instances/podinfo:preview" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"addon": "podinfo"}'

curl -X PUT $RM/v1/clusters/c1/instances/podinfo \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"addon": "podinfo"}'
```

The version is the default one, because the request names none. The call returns an Operation. When it is `SUCCEEDED`, ArgoCD has synced the chart.

## 4. Upgrade

Add a new version, then `PUT` the instance with it. Send the `ETag` you saw as `If-Match`. Upgrade and rollback are the same call.

```console
curl -X PUT $RM/v1/clusters/c1/instances/podinfo \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -H 'If-Match: "ETAG_FROM_GET"' \
  -d '{"addon": "podinfo", "version": "6.17.0"}'
```

## 5. Remove

```console
curl -X DELETE $RM/v1/clusters/c1/instances/podinfo \
  -H "Authorization: Bearer $TOKEN" -H 'If-Match: "ETAG_FROM_GET"'
```

The same steps work in the web UI. See [UI](../concepts/ui.md).
