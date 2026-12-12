# Your first addon

This tutorial puts one addon in the catalog and installs it on a cluster. You need a running runtime-manager with an ArgoCD instance (see [Install](../setup/install.md)) and an admin token.

```console
export RM=http://localhost:8080
export TOKEN=...   # the admin token
```

## 1. Onboard a cluster

Give the cluster a name, the ArgoCD instance, and how ArgoCD logs in to it. This example takes a kubeconfig from a Kubernetes Secret (that needs `credential_stores.k8s_secret` in the config).

```console
curl -X POST $RM/v1/clusters -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "name": "c1",
  "argocd_instance": "main",
  "env": "dev",
  "provider": "onprem",
  "argocd_endpoint": {"server": "https://10.0.0.10:6443"},
  "auth": {"strategy": "serviceaccount-token"},
  "access": {"kubeconfig_ref": "k8s-secret://runtime-manager/c1/kubeconfig"}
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
