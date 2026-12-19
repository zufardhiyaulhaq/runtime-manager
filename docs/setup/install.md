# Install

This guide installs runtime-manager in a Kubernetes cluster with the Helm chart. The commands use release `0.3.0`. For another one, see the [releases page](https://github.com/zufardhiyaulhaq/runtime-manager/releases) and change the version. The image tag is `vX.Y.Z`, and the chart version is `X.Y.Z`.

To run a build of your own, follow the same steps, but [install from a clone](#install-from-a-clone) in step 4.

## Before you start

| You need | Notes |
|---|---|
| A Kubernetes cluster, `kubectl` and `helm` 3 | Any cluster. It runs runtime-manager only. It need not be a cluster that you manage addons on. |
| PostgreSQL 17 | Tested with 17. It is not part of the chart. |
| One or more ArgoCD instances | Tested with ArgoCD v3.6.6. |
| An ArgoCD token | With [these permissions](argocd.md). |

The e2e test also runs on kind v0.33.0 with its default node image.

## 1. Create the database

Create an empty database and a user for it. For example:

```console
CREATE USER "runtime-manager" PASSWORD 'CHANGE_ME';
CREATE DATABASE "runtime-manager" OWNER "runtime-manager";
```

runtime-manager runs its own migrations at start. With 2 replicas, the migrations run once.

### Database connections

One replica opens at most 20 connections for its work (or one for each CPU, when it has more than 20), 8 more for locks, and 1 to be the leader. So 2 replicas need up to 58. The default `max_connections` of PostgreSQL is 100.

To change the 20, add `pool_max_conns` to `DATABASE_URL`, for example `?sslmode=require&pool_max_conns=40`. The ArgoCD instances share half of them, and the API has the rest. With 2 instances and the default, each one works on 5 clusters at the same time, not on 10. Each instance works on at least 1 cluster. So with more than 10 instances and the default, the reconciler takes more than half, and with 20 it can take all of them. Set a larger pool when you have more instances or a higher [`reconcile.cluster_concurrency`](../reference/configuration.md).

## 2. Create the Secret

The pod reads every key of this Secret as an env var. The commands below write the Secret to an env file and read the database password from a prompt, so the password is not in your shell history. They need `openssl` and [`jq`](https://jqlang.org). When the password is empty or `jq` is missing, they print a message and create no Secret.

If you write `DATABASE_URL` in another way, percent-encode every special character of the user and the password, for example `%2F` for `/`. The pod does not start with a URL that it cannot use. The error names the setting and does not show the URL.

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

Without the right key, runtime-manager cannot read the ArgoCD tokens in the database, also after you restore a backup. It starts and is Ready, but API calls that need ArgoCD answer `422` with `wrong key?`, and nothing runs on the clusters of that ArgoCD. Put the right key back in the Secret and restart the pods, or [set each ArgoCD token again](argocd.md#set-or-change-the-token).

Then delete the file. It holds the database password, the DB key and the admin token, and no later step needs it. Until then, keep it out of git.

```console
rm runtime-manager.env
```

Add a key to the Secret for every other env var that your config names with a `*_env` key. See the [configuration reference](../reference/configuration.md).

## 3. Write the values

Save this as `values.yaml`:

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

`config` is the config file. The chart adds `listen: ":8080"` and `ops_listen: ":9090"`. The install fails, with a clear message, in these cases:

- `existingSecret` is empty.
- `config.auth.oidc` is set and `config.external_url` is not.
- The Ingress is on and has no host.
- `config.listen` does not end in `:8080`, or `config.ops_listen` does not end in `:9090`.
- `serviceAccount.create` is false, `serviceAccount.name` is empty, and `config.credential_stores.k8s_secret` reads this cluster.

Your ArgoCD must reach `https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases` to make the namespaces that runtime-manager manages. That URL redirects to `zufardhiyaulhaq.com`, so a firewall must allow both hosts. If it has no internet access, put the `system-namespaces` chart in a Helm repository that it can reach, and set `config.namespaces.chart`. See [Namespaces](../concepts/namespaces.md#the-chart).

If you turn on `config.credential_stores.k8s_secret`, list only namespaces that hold kubeconfig Secrets, such as `runtime-manager-kubeconfigs`. Never list the release namespace `runtime-manager`: the pod would then read `runtime-manager-env`, with the database key and the admin token.

This is enough to log in to the UI with the admin token. For login with a provider (SSO), add `config.external_url` and `config.auth.oidc`. See [Login](login.md). To get traces, set the `OTEL_*` env vars with `extraEnv`. See the [OpenTelemetry section](../reference/configuration.md#opentelemetry).

Roles are global in this release: `viewer`, `operator` and `admin`, from groups. There is no scope per team or per cluster. It is planned for a later release.

## 4. Install the chart

```console
helm repo add runtime-manager https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases
helm repo update
helm install runtime-manager runtime-manager/runtime-manager \
  --version 0.3.0 -n runtime-manager -f values.yaml
```

Wait for the pods:

```console
kubectl -n runtime-manager rollout status deploy/runtime-manager
```

To reach the service from your computer, run this in a second terminal. It must run during the next steps:

```console
kubectl -n runtime-manager port-forward svc/runtime-manager 8080:8080
```

For real use, turn on the Ingress in the values (`ingress.enabled`, `ingress.hosts`) and set `config.external_url` to its address.

## 5. Log in

- **With static tokens only,** open `http://localhost:8080` and paste the admin token. This command prints it:

  ```console
  kubectl -n runtime-manager get secret runtime-manager-env -o jsonpath='{.data.RM_ADMIN_TOKEN}' | base64 -d; echo
  ```

- **With `config.auth.oidc`,** open the address in `config.external_url`. The browser goes to your provider at once: there is no login button. Another address does not work, because the provider sends the browser back to `external_url`.

Check that the service is ready. Run the first command in a terminal of its own:

```console
kubectl -n runtime-manager port-forward deploy/runtime-manager 9090:9090
curl http://localhost:9090/readyz
```

## 6. Add your ArgoCD instance

First make an API token for ArgoCD: [ArgoCD permissions](argocd.md) says how. Then, in the UI, go to **Admin > ArgoCD** and click **Create instance**:

| Field | What to put in it |
|---|---|
| Name | Your own name for this ArgoCD, for example `main`. |
| URL | The ArgoCD API server. Inside the same cluster it is the Service, for example `http://argocd-server.argocd.svc`. |
| Namespace | Where ArgoCD keeps its Applications: mostly the namespace that ArgoCD runs in. Empty means `argocd`. |
| ArgoCD token | The token. You can leave it empty and click **Set token** on the instance later. |

The service tests the token with a call to ArgoCD before it stores it. The token is never returned. When ArgoCD refuses it, the instance is still created, and the dialog asks for another token. A later change of the `url` removes the token: see [Move an ArgoCD to a new URL](argocd.md#move-an-argocd-to-a-new-url).

The same with the API:

```console
TOKEN="$(kubectl -n runtime-manager get secret runtime-manager-env -o jsonpath='{.data.RM_ADMIN_TOKEN}' | base64 -d)"

curl -X POST http://localhost:8080/v1/argocd-instances \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "main", "url": "https://argocd.example.com"}'

curl -X PUT http://localhost:8080/v1/argocd-instances/main/credentials \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"token": "ARGOCD_API_TOKEN"}'
```

When this ArgoCD does not run in the namespace `argocd`, add `"namespace"` to the first call.

Next, try the [first addon tutorial](../tutorials/first-addon.md).

## Verify the image

Every release image is signed by the release workflow with cosign (keyless). Check the signature before you install. The command works with a tag and with the digest of the index:

```console
cosign verify ghcr.io/zufardhiyaulhaq/runtime-manager:v0.3.0 \
  --certificate-identity https://github.com/zufardhiyaulhaq/runtime-manager/.github/workflows/release.yml@refs/tags/v0.3.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The release also signs each platform image (`linux/amd64` and `linux/arm64`) with `--recursive`. So a digest of a single platform image verifies too.

The repo has a script that checks the signature, the SBOM and the provenance of both platforms. Run it from a clone:

```console
make tools-cosign
scripts/verify-image.sh ghcr.io/zufardhiyaulhaq/runtime-manager:v0.3.0
```

The image runs as user 65532 (distroless, non-root). It serves the API and the UI on port 8080, and `/healthz`, `/readyz` and `/metrics` on port 9090.

## Install from a clone

This builds the image on your computer. It needs Docker and a registry that your cluster can pull from. `make docker` builds for the platform of your computer, so the nodes must have the same one.

```console
git clone https://github.com/zufardhiyaulhaq/runtime-manager
cd runtime-manager
TAG=$(git rev-parse --short HEAD)
make docker VERSION=$TAG
docker tag runtime-manager:$TAG registry.example.com/runtime-manager:$TAG
docker push registry.example.com/runtime-manager:$TAG
helm install runtime-manager charts/runtime-manager -n runtime-manager -f values.yaml \
  --set image.repository=registry.example.com/runtime-manager --set image.tag=$TAG
```

Do steps 1 to 3 first, and give the path of your `values.yaml`. The tag is the commit, so each build has its own. Never use a tag for a second build: Helm then sees no change, and the nodes keep the image that they have.

### Upgrade from a clone

Read [Upgrading](../upgrading.md#changes-on-main-before-010) and back up the database first. Then run this in the clone:

```console
git pull
TAG=$(git rev-parse --short HEAD)
make docker VERSION=$TAG
docker tag runtime-manager:$TAG registry.example.com/runtime-manager:$TAG
docker push registry.example.com/runtime-manager:$TAG
helm upgrade runtime-manager charts/runtime-manager -n runtime-manager -f values.yaml \
  --set image.repository=registry.example.com/runtime-manager --set image.tag=$TAG
```

Check that the new build runs. Every pod must have the new tag and be ready:

```console
kubectl -n runtime-manager rollout status deploy/runtime-manager
kubectl -n runtime-manager get pods \
  -o 'custom-columns=POD:.metadata.name,IMAGE:.spec.containers[0].image,READY:.status.containerStatuses[0].ready'
```

An old pod that stops can stay in this list for up to 90 seconds, with the old tag. `kubectl get pods` shows it as `Terminating`. Wait, and run the second command again.

When you change only your `values.yaml`, build nothing. Run the `helm upgrade` from the same commit, with the tag that runs now. `helm get values runtime-manager -n runtime-manager` shows it.

## Run the binary

The chart is the supported way. You can also build the binary with `make build`, which needs Go 1.26 and Node 24, and run `./bin/runtime-manager -config config.yaml`. Set `DATABASE_URL`, `RUNTIME_MANAGER_DB_KEY` and every env var that the config names in its environment.
