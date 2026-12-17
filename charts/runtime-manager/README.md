# runtime-manager

runtime-manager onboards Kubernetes clusters to ArgoCD and manages their addons

![Version: 0.2.0](https://img.shields.io/badge/Version-0.2.0-informational?style=flat-square) ![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square) ![AppVersion: v0.2.0](https://img.shields.io/badge/AppVersion-v0.2.0-informational?style=flat-square)

The chart runs the runtime-manager API, UI and reconciler. PostgreSQL is not part of it: bring your own and give its URL in a Secret. The image is built for `linux/amd64` and `linux/arm64` and runs as user 65532.

## Installing

1. Create the namespace and the Secret. The pod reads every key of it as an env var. `RUNTIME_MANAGER_DB_KEY` is 32 random bytes in standard base64. The commands need `openssl` and [`jq`](https://jqlang.org).

   ```console
   kubectl create namespace runtime-manager
   printf 'Database password: '; IFS= read -rs DB_PASSWORD; echo
   ```

   Type the password at the prompt. Then run the next block. It percent-encodes the password for the URL and creates the Secret from the file `runtime-manager.env`. It also makes a new DB key. For a database that runtime-manager used before, such as a restored backup, first replace `$(openssl rand -base64 32)` in the block with the key that you saved.

   ```console
   DB_PASSWORD_URL=$(DB_PASSWORD="$DB_PASSWORD" jq -rn 'env.DB_PASSWORD|@uri')
   if [ -n "$DB_PASSWORD_URL" ]; then
   touch runtime-manager.env && chmod 600 runtime-manager.env
   cat > runtime-manager.env <<EOF
   DATABASE_URL=postgres://runtime-manager:${DB_PASSWORD_URL}@postgres.example.com:5432/runtime-manager?sslmode=require
   RUNTIME_MANAGER_DB_KEY=$(openssl rand -base64 32)
   RM_ADMIN_TOKEN=$(openssl rand -hex 32)
   EOF
   kubectl -n runtime-manager create secret generic runtime-manager-env \
     --from-env-file=runtime-manager.env
   else
   echo 'No Secret was created: the password is empty, or jq is not installed.'
   fi
   unset DB_PASSWORD DB_PASSWORD_URL
   ```

   Now copy the DB key to a safe place, such as a password manager. Read it from the Secret, because that is the key that the pods use:

   ```console
   kubectl -n runtime-manager get secret runtime-manager-env -o jsonpath='{.data.RUNTIME_MANAGER_DB_KEY}' | base64 -d; echo
   ```

   If `kubectl` said `already exists` before, the Secret did not change, and the new key in the file is not in use.

   Without the right key, runtime-manager cannot read the ArgoCD tokens in the database, also after you restore a backup. It starts and is Ready, but API calls that need ArgoCD answer `422` with `wrong key?`, and nothing runs on the clusters of that ArgoCD. Put the right key back in the Secret and restart the pods, or [set each ArgoCD token again](https://github.com/zufardhiyaulhaq/runtime-manager/blob/main/docs/setup/argocd.md#set-or-change-the-token).

   Then delete the file. It holds the database password, the DB key and the admin token, and no later step needs it. Until then, keep it out of git.

   ```console
   rm runtime-manager.env
   ```

   Add a key to the Secret for every other env var your config names (`*_env`).

2. Write `values.yaml`:

   ```yaml
   existingSecret: runtime-manager-env
   config:
     auth:
       static_tokens:
         - name: admin
           token_env: RM_ADMIN_TOKEN
           groups: [admins]
       roles:
         admin: [admins]
   ```

3. Install the chart. Before the first [release](https://github.com/zufardhiyaulhaq/runtime-manager/releases) there is no chart repository and no image: [install from a clone](https://github.com/zufardhiyaulhaq/runtime-manager/blob/main/docs/setup/install.md#install-from-a-clone).

   ```console
   helm repo add runtime-manager https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases
   helm repo update
   helm install runtime-manager runtime-manager/runtime-manager -n runtime-manager -f values.yaml
   ```

The chart fails with a clear message when `existingSecret` is empty, when `config.auth.oidc` is set without `config.external_url`, when the Ingress is on with no host, when `config.listen` or `config.ops_listen` uses a port other than 8080 or 9090, or when `serviceAccount.create` is false with no `serviceAccount.name` while the k8s-secret store reads this cluster.

## What the chart creates

| Object | When |
|---|---|
| Deployment `<fullname>`, ConfigMap `<fullname>-config`, Service `<fullname>` (port 8080) | always |
| ServiceAccount | `serviceAccount.create` |
| PodDisruptionBudget | `podDisruptionBudget.enabled` and `replicaCount` more than 1 |
| Service `<fullname>-metrics` (port 9090, `/metrics`) | `metrics.enabled` |
| ServiceMonitor | `metrics.enabled` and `metrics.serviceMonitor.enabled` |
| Role and RoleBinding (`get` on `secrets`) in each namespace of `config.credential_stores.k8s_secret.namespaces` | that section is set and has no `kubeconfig_path` (the store reads this cluster) |
| Ingress | `ingress.enabled` |
| NetworkPolicy | `networkPolicy.enabled` |

Port 9090 also serves `/healthz` and `/readyz`, which the probes use.

## OpenTelemetry

Traces are off until the standard `OTEL_*` env vars are set. Set them with `extraEnv`:

```yaml
extraEnv:
  - name: OTEL_EXPORTER_OTLP_ENDPOINT
    value: http://otel-collector.example.com:4318
  - name: OTEL_TRACES_SAMPLER
    value: parentbased_traceidratio
  - name: OTEL_TRACES_SAMPLER_ARG
    value: "0.1"
```

## Verify the image

Every release image is signed by the release workflow with cosign (keyless). Check the signature before you install:

```console
cosign verify ghcr.io/zufardhiyaulhaq/runtime-manager:v0.2.0 \
  --certificate-identity https://github.com/zufardhiyaulhaq/runtime-manager/.github/workflows/release.yml@refs/tags/v0.2.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| affinity | object | `{}` | Affinity of the pod. |
| config | object | `{}` (listen and ops_listen are added) | The config file, written as it is to /etc/runtime-manager/config.yaml. The chart sets listen to ":8080" and ops_listen to ":9090" when they are absent; the container ports, Services and probes use these ports, so a listen or ops_listen with another port fails the install ("0.0.0.0:8080" is fine). Secrets never go here: name an env var of existingSecret instead. With credential_stores.k8s_secret and no kubeconfig_path, the chart lets the pod read Secrets in each listed namespace. auth.oidc needs external_url. |
| existingSecret | string | `""` | Name of an existing Secret in the release namespace (required). The pod reads all of its keys as env vars (envFrom). It holds: DATABASE_URL (the PostgreSQL connection URL); RUNTIME_MANAGER_DB_KEY (32 random bytes, standard base64; it encrypts the credentials kept in the database); and every env var the config names: auth.static_tokens[*].token_env, auth.oidc.client_secret_env, approval.gates[*].secret_env and token_env, events.sinks[*].secret_env, inventories[*].token_env, access_providers[*].token_env and catalog_sources[*].token_env. |
| extraEnv | list | `[]` | Extra env vars of the container, e.g. the OpenTelemetry `OTEL_*` vars. |
| extraEnvFrom | list | `[]` | Extra envFrom sources of the container, read after existingSecret. |
| extraVolumeMounts | list | `[]` | Extra volume mounts of the container. |
| extraVolumes | list | `[]` | Extra volumes of the pod, e.g. a kubeconfig for credential_stores.k8s_secret.kubeconfig_path. |
| fullnameOverride | string | `""` | Overrides the full resource name. |
| image.pullPolicy | string | `"IfNotPresent"` | Image pull policy. |
| image.repository | string | `"ghcr.io/zufardhiyaulhaq/runtime-manager"` | Image repository. |
| image.tag | string | `"v0.2.0"` | Image tag. A released chart pins its own release. Empty means the chart appVersion. |
| imagePullSecrets | list | `[]` | Secrets for pulling the image from a private registry. |
| ingress.annotations | object | `{}` | Annotations of the Ingress. |
| ingress.className | string | `""` | Ingress class name. |
| ingress.enabled | bool | `false` | Create an Ingress for the API and UI. |
| ingress.hosts | list | `[]` | Hosts and paths. At least one host is required when the Ingress is on. A host with no paths gets `/` (Prefix). |
| ingress.tls | list | `[]` | TLS of the Ingress. |
| metrics.enabled | bool | `false` | Create the `<fullname>-metrics` Service (ClusterIP, port 9090). |
| metrics.serviceMonitor.enabled | bool | `false` | Create a ServiceMonitor (needs the Prometheus Operator CRDs and metrics.enabled). |
| metrics.serviceMonitor.interval | string | `"30s"` | Scrape interval. |
| metrics.serviceMonitor.labels | object | `{}` | Extra labels, for a Prometheus that selects ServiceMonitors by label. |
| nameOverride | string | `""` | Overrides the chart name in resource names. |
| networkPolicy.enabled | bool | `false` | Create a NetworkPolicy for the pods. It allows port 8080 from anywhere and port 9090 only from metricsFrom. The kubelet can always reach the probes. Egress stays open. |
| networkPolicy.metricsFrom | list | `[]` | NetworkPolicy peers that may reach port 9090 (metrics), e.g. `[{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: monitoring}}}]`. |
| nodeSelector | object | `{}` | Node selector of the pod. |
| podAnnotations | object | `{}` | Annotations of the pod. |
| podDisruptionBudget.enabled | bool | `true` | Create a PodDisruptionBudget. It is made only when replicaCount is more than 1. |
| podDisruptionBudget.minAvailable | int | `1` | Pods that must stay up during a voluntary disruption. |
| podLabels | object | `{}` | Extra labels of the pod. |
| podSecurityContext | object | `{"fsGroup":65532,"runAsGroup":65532,"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}}` | Security context of the pod. The image runs as user 65532. The defaults meet the "restricted" Pod Security level. |
| replicaCount | int | `2` | Number of pods. Every pod serves the API and the UI; one leader runs the reconciler. |
| resources | object | `{"limits":{"memory":"512Mi"},"requests":{"cpu":"100m","memory":"128Mi"}}` | Resources of the container. |
| securityContext | object | `{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true}` | Security context of the container. |
| service.port | int | `8080` | Port of the API and UI Service. |
| service.type | string | `"ClusterIP"` | Service type of the API and UI Service. |
| serviceAccount.annotations | object | `{}` | Annotations of the ServiceAccount. |
| serviceAccount.create | bool | `true` | Create the ServiceAccount. |
| serviceAccount.name | string | `""` | ServiceAccount name. Defaults to the full name. Required when create is false and config.credential_stores.k8s_secret reads this cluster, so the Role is never bound to "default". |
| tolerations | list | `[]` | Tolerations of the pod. |

----------------------------------------------
Autogenerated from chart metadata using [helm-docs v1.14.2](https://github.com/norwoodj/helm-docs/releases/v1.14.2)
