#!/usr/bin/env bash
# Creates 3 kind clusters: rm-argocd runs ArgoCD and a Helm chart server,
# rm-target-1 and rm-target-2 receive addons. Also an ArgoCD account scoped
# like spec section 11, the Secrets the k8s-secret credential store reads,
# a Postgres container and a Dex container (the login provider). Also the
# Playwright browser for the UI e2e (not with RM_E2E_SKIP_UI=1). Writes
# test/e2e/.work/env for e2e_test.go. Uses its own kubeconfig files. .work
# is git-ignored and only its owner can read it. After a run that was stopped
# in the middle, run make e2e-down first: its Applications stay in ArgoCD.
set -euo pipefail
cd "$(dirname "$0")"
source ./versions.env
# The browser e2e (TestE2EUI) runs Playwright from web/. npm runs no package
# scripts; the Chromium download is Playwright's own command, not a script.
# In CI it also installs the system libraries that Chromium needs.
if [ "${RM_E2E_SKIP_UI:-}" != "1" ]; then
  npm --prefix ../../web ci --ignore-scripts
  if [ -n "${CI:-}" ]; then
    (cd ../../web && npx --no-install playwright install --with-deps chromium)
  else
    (cd ../../web && npx --no-install playwright install chromium)
  fi
fi
WORK="$PWD/.work"
umask 077
mkdir -p "$WORK"
export KUBECONFIG="$WORK/kubeconfig"
KIND=(go run "sigs.k8s.io/kind@$KIND_VERSION")
# Local ports, all below 32768: Linux gives out the ports from there up to
# any program, so one of them can be taken.
ARGO_PORT=${ARGO_PORT:-18080}
PG_PORT=${PG_PORT:-15433}
# Dex (login e2e) and the API of runtime-manager use fixed ports: the
# redirect URI that Dex allows names the API port.
DEX_PORT=${DEX_PORT:-15560}
RM_API_PORT=${RM_API_PORT:-15561}
DEX_ISSUER=http://127.0.0.1:$DEX_PORT/dex
DEX_CLIENT_ID=rm-e2e
# A test value, not a real secret.
DEX_CLIENT_SECRET=rm-e2e-client-secret
CLUSTERS=(rm-argocd rm-target-1 rm-target-2)
# The names of every ArgoCD cluster record the tests make (the constants at the
# top of e2e_test.go).
TEST_RECORDS=(rm-target-1 rm-target-2 rm-target-new rm-e2e-brownfield rm-e2e-brownfield-ui)
CHARTS_URL=http://charts.rm-charts.svc
SECRET_NS=rm-e2e

existing=$("${KIND[@]}" get clusters 2>/dev/null || true)
for c in "${CLUSTERS[@]}"; do
  if ! grep -qx "$c" <<<"$existing"; then
    "${KIND[@]}" create cluster --name "$c" --wait 120s
  fi
done
# Host kubeconfigs (API server on 127.0.0.1): runtime-manager runs on the
# host in this test, so it reaches the clusters through these.
for c in "${CLUSTERS[@]}"; do
  "${KIND[@]}" get kubeconfig --name "$c" > "$WORK/$c-kubeconfig"
done

# Pre-load images: pull each image once on the host and load it into the kind
# nodes, so a slow registry pull inside kind does not time out a rollout or a
# test. All these images use imagePullPolicy IfNotPresent (for ArgoCD, the
# install below sets it). A failed pull or load only prints a warning: the
# cluster then pulls the image itself.
PLATFORM="linux/$(docker version -f '{{.Server.Arch}}')"
# public.ecr.aws/docker/library is a copy of Docker Hub and often refuses CI
# machines ("Data limit exceeded"). Then pull takes the image from Docker Hub and
# gives it the name that the manifests use.
pull() {
  local img=$1 hub
  docker pull -q --platform "$PLATFORM" "$img" >/dev/null && return
  [[ "$img" == public.ecr.aws/docker/library/* ]] || return 1
  hub="docker.io/library/${img#public.ecr.aws/docker/library/}"
  echo "pulling $hub in place of $img" >&2
  docker pull -q --platform "$PLATFORM" "$hub" >/dev/null && docker tag "$hub" "$img"
}
preload() {
  local cluster=$1 img archive="$WORK/image.tar"
  shift
  for img in "$@"; do
    if ! docker image inspect "$img" >/dev/null 2>&1 && ! pull "$img"; then
      echo "warning: could not pull $img; $cluster pulls it itself" >&2
      continue
    fi
    if docker save --platform "$PLATFORM" -o "$archive" "$img" && "${KIND[@]}" load image-archive "$archive" --name "$cluster" >/dev/null; then
      echo "loaded $img into $cluster"
    else
      echo "warning: could not load $img into $cluster; it pulls the image itself" >&2
    fi
    rm -f "$archive"
  done
}
ARGOCD_IMAGES=$(curl -fsSL "https://raw.githubusercontent.com/argoproj/argo-cd/$ARGOCD_VERSION/manifests/install.yaml" | awk '$1 == "image:" {print $2}' | sort -u)
# shellcheck disable=SC2086 # one image per word
preload rm-argocd $ARGOCD_IMAGES "$CHART_SERVER_IMAGE"
for c in rm-target-1 rm-target-2; do
  preload "$c" "$CHART_IMAGE:$CHART_OLD" "$CHART_IMAGE:$CHART_NEW"
done

k() { kubectl --context kind-rm-argocd "$@"; }
k1() { kubectl --context kind-rm-target-1 "$@"; }
apply_secret() { k -n "$SECRET_NS" create secret generic "$@" --dry-run=client -o yaml | k apply -f - >/dev/null; }

# ArgoCD.
k create namespace argocd --dry-run=client -o yaml | k apply -f -
# The manifest says Always: the cluster would ask the registry again for an
# image that is already loaded, and fail when the registry refuses.
curl -fsSL "https://raw.githubusercontent.com/argoproj/argo-cd/$ARGOCD_VERSION/manifests/install.yaml" \
  | sed 's/imagePullPolicy: Always/imagePullPolicy: IfNotPresent/' \
  | k apply -n argocd --server-side --force-conflicts -f - >/dev/null
k -n argocd patch configmap argocd-cmd-params-cm --type merge -p '{"data":{"server.insecure":"true"}}'
k -n argocd patch configmap argocd-cm --type merge -p '{"data":{"accounts.runtime-manager":"apiKey"}}'
POLICY='p, role:runtime-manager, clusters, create, *, allow
p, role:runtime-manager, clusters, get, *, allow
p, role:runtime-manager, clusters, update, *, allow
p, role:runtime-manager, clusters, delete, *, allow
p, role:runtime-manager, projects, create, addons-*, allow
p, role:runtime-manager, projects, get, addons-*, allow
p, role:runtime-manager, projects, update, addons-*, allow
p, role:runtime-manager, projects, delete, addons-*, allow
p, role:runtime-manager, applications, *, addons-*/*, allow
g, runtime-manager, role:runtime-manager'
k -n argocd patch configmap argocd-rbac-cm --type merge -p "$(jq -n --arg p "$POLICY" '{data:{"policy.csv":$p}}')"
k -n argocd rollout restart deployment argocd-server >/dev/null

# Chart server: charts/system-namespaces as a Helm repository. The Namespace
# objects of the chart come from this repo, so the e2e runs the chart in the
# tree, not a published one.
CHART_DIR="$WORK/charts"
rm -rf "$CHART_DIR"
mkdir -p "$CHART_DIR"
NS_CHART_VERSION=$(awk '/^version:/ {print $2}' ../../charts/system-namespaces/Chart.yaml)
COPYFILE_DISABLE=1 tar --no-xattrs -czf "$CHART_DIR/system-namespaces-$NS_CHART_VERSION.tgz" -C ../../charts system-namespaces
NOW=$(date -u +%Y-%m-%dT%H:%M:%SZ)
cat > "$CHART_DIR/index.yaml" <<INDEX
apiVersion: v1
entries:
  system-namespaces:
  - apiVersion: v2
    name: system-namespaces
    version: $NS_CHART_VERSION
    appVersion: "$NS_CHART_VERSION"
    created: "$NOW"
    urls:
    - $CHARTS_URL/system-namespaces-$NS_CHART_VERSION.tgz
generated: "$NOW"
INDEX
sed "s|CHART_SERVER_IMAGE|$CHART_SERVER_IMAGE|" chartserver.yaml | k apply -f -
k -n rm-charts create configmap charts --from-file="$CHART_DIR" --dry-run=client -o yaml | k apply -f -
k -n rm-charts rollout restart deployment charts >/dev/null
k -n rm-charts rollout status deployment charts --timeout=300s

# Secrets for the k8s-secret credential store (namespace rm-e2e).
k create namespace "$SECRET_NS" --dry-run=client -o yaml | k apply -f -
# target1-admin: the admin kubeconfig of target 1 for serviceaccount-token.
apply_secret target1-admin --from-file=kubeconfig="$WORK/rm-target-1-kubeconfig"
# target2-login: kind's CA and admin client cert + key of target 2 for client-cert.
t2cfg() { kubectl --kubeconfig "$WORK/rm-target-2-kubeconfig" config view --raw -o jsonpath="$1" | base64 -d; }
t2cfg '{.clusters[0].cluster.certificate-authority-data}' > "$WORK/target2-ca.crt"
{ t2cfg '{.users[0].user.client-certificate-data}'; t2cfg '{.users[0].user.client-key-data}'; } > "$WORK/target2-client.pem"
apply_secret target2-login --from-file=ca.crt="$WORK/target2-ca.crt" --from-file=client.pem="$WORK/target2-client.pem"
# target1-token: a ServiceAccount token on target 1 (and its CA) for provided-token.
k1 -n kube-system create serviceaccount rm-e2e-token --dry-run=client -o yaml | k1 apply -f - >/dev/null
k1 create clusterrolebinding rm-e2e-token --clusterrole=cluster-admin --serviceaccount=kube-system:rm-e2e-token --dry-run=client -o yaml | k1 apply -f - >/dev/null
k1 apply -f - >/dev/null <<TOKEN
apiVersion: v1
kind: Secret
metadata:
  name: rm-e2e-token
  namespace: kube-system
  annotations:
    kubernetes.io/service-account.name: rm-e2e-token
type: kubernetes.io/service-account-token
TOKEN
SA_TOKEN=""
for _ in $(seq 30); do
  SA_TOKEN=$(k1 -n kube-system get secret rm-e2e-token -o jsonpath='{.data.token}')
  [ -n "$SA_TOKEN" ] && break
  sleep 1
done
[ -n "$SA_TOKEN" ] || { echo "no token in kube-system/rm-e2e-token on rm-target-1" >&2; exit 1; }
printf %s "$SA_TOKEN" | base64 -d > "$WORK/target1-token"
kubectl --kubeconfig "$WORK/rm-target-1-kubeconfig" config view --raw -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -d > "$WORK/target1-ca.crt"
apply_secret target1-token --from-file=token="$WORK/target1-token" --from-file=ca.crt="$WORK/target1-ca.crt"
rm -f "$WORK/target2-ca.crt" "$WORK/target2-client.pem" "$WORK/target1-token" "$WORK/target1-ca.crt"
# The container IP of target 1 on the kind network. kind's API server
# certificate includes it, so ArgoCD can use it as a second server URL.
TARGET1_IP=$(docker inspect -f '{{with index .NetworkSettings.Networks "kind"}}{{.IPAddress}}{{end}}' rm-target-1-control-plane)
[ -n "$TARGET1_IP" ] || { echo "rm-target-1-control-plane has no IP on the kind network" >&2; exit 1; }

k -n argocd rollout status deployment argocd-redis --timeout=300s
k -n argocd rollout status deployment argocd-server --timeout=300s
k -n argocd rollout status statefulset argocd-application-controller --timeout=300s
k -n argocd rollout status deployment argocd-repo-server --timeout=300s
# A port-forward to a Service picks one pod. Wait until the old argocd-server
# pod is gone, or it may pick the pod that is shutting down.
for _ in $(seq 120); do
  [ "$(k -n argocd get pods -l app.kubernetes.io/name=argocd-server --no-headers 2>/dev/null | wc -l)" -eq 1 ] && break
  sleep 1
done

if [ -f "$WORK/port-forward.pid" ]; then
  old=$(cat "$WORK/port-forward.pid")
  kill "$old" 2>/dev/null || true
  for _ in $(seq 30); do kill -0 "$old" 2>/dev/null || break; sleep 1; done
fi
k -n argocd port-forward svc/argocd-server "$ARGO_PORT:80" >"$WORK/port-forward.log" 2>&1 &
echo $! > "$WORK/port-forward.pid"
for _ in $(seq 60); do curl -fs "http://localhost:$ARGO_PORT/api/version" >/dev/null && break; sleep 1; done
curl -fs "http://localhost:$ARGO_PORT/api/version" >/dev/null || { echo "ArgoCD is not reachable on port $ARGO_PORT; see $WORK/port-forward.log" >&2; exit 1; }

PASS=$(k -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d)
ADMIN=$(curl -fs -H 'Content-Type: application/json' "http://localhost:$ARGO_PORT/api/v1/session" -d "$(jq -n --arg p "$PASS" '{username:"admin",password:$p}')" | jq -r .token)
TOKEN=$(curl -fs -H 'Content-Type: application/json' -H "Authorization: Bearer $ADMIN" -X POST "http://localhost:$ARGO_PORT/api/v1/account/runtime-manager/token" -d '{}' | jq -r .token)

# What an earlier run left on kept kind clusters. The runtime-manager that
# chart.sh installed still runs and manages rm-target-1, so it would work
# against the one in the next test: stop it (chart.sh installs it again).
if k -n runtime-manager get deployment runtime-manager >/dev/null 2>&1; then
  k -n runtime-manager scale deployment runtime-manager --replicas=0
  k -n runtime-manager wait --for=delete pod -l app.kubernetes.io/name=runtime-manager --timeout=120s
fi
# Records: of a failed run, or of the chart e2e, which does not offboard.
# Onboarding refuses a record it did not make, and each run starts with an empty
# database. So delete the records with the names the tests use, and no others.
# The id in the URL is the server, escaped.
for name in "${TEST_RECORDS[@]}"; do
  ids=$(curl -fsS -H "Authorization: Bearer $ADMIN" "http://localhost:$ARGO_PORT/api/v1/clusters" | jq -r --arg n "$name" '.items[] | select(.name == $n) | .server | @uri')
  for id in $ids; do
    curl -fsS -o /dev/null -X DELETE -H 'Content-Type: application/json' -H "Authorization: Bearer $ADMIN" "http://localhost:$ARGO_PORT/api/v1/clusters/$id"
    echo "deleted the ArgoCD cluster record $name that an earlier run left"
  done
done

if ! docker ps --format '{{.Names}}' | grep -qx rm-e2e-pg; then
  docker rm -f rm-e2e-pg >/dev/null 2>&1 || true
  docker run -d --name rm-e2e-pg -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=rm_e2e -p "$PG_PORT:5432" "$POSTGRES_IMAGE" >/dev/null
fi
# -h: the temporary server of the first start listens only on the socket.
for _ in $(seq 30); do docker exec rm-e2e-pg pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1 && break; sleep 1; done

# Dex: started again on every run, so it always has the current config. Its
# storage is in memory. The config file must be readable by the Dex user.
sed -e "s|DEX_PORT|$DEX_PORT|" -e "s|RM_API_PORT|$RM_API_PORT|" -e "s|RM_CLIENT_SECRET|$DEX_CLIENT_SECRET|" dex.yaml > "$WORK/dex.yaml"
chmod 644 "$WORK/dex.yaml"
docker rm -f rm-e2e-dex >/dev/null 2>&1 || true
docker run -d --name rm-e2e-dex -p "127.0.0.1:$DEX_PORT:5556" -v "$WORK/dex.yaml:/etc/dex/rm-e2e.yaml:ro" "$DEX_IMAGE" dex serve /etc/dex/rm-e2e.yaml >/dev/null
for _ in $(seq 60); do curl -fs "$DEX_ISSUER/.well-known/openid-configuration" >/dev/null && break; sleep 1; done
curl -fs "$DEX_ISSUER/.well-known/openid-configuration" >/dev/null || { echo "Dex is not reachable at $DEX_ISSUER; see: docker logs rm-e2e-dex" >&2; exit 1; }

# E2E_DEX_EMAIL is the user of the mockCallback connector in dex.yaml. It has
# no password, so E2E_DEX_PASSWORD is empty.
cat > "$WORK/env" <<ENV
E2E_ARGOCD_URL=http://localhost:$ARGO_PORT
E2E_ARGOCD_TOKEN=$TOKEN
E2E_ARGOCD_ADMIN_TOKEN=$ADMIN
E2E_ARGOCD_KUBECONFIG=$WORK/rm-argocd-kubeconfig
E2E_TARGET1_KUBECONFIG=$WORK/rm-target-1-kubeconfig
E2E_TARGET2_KUBECONFIG=$WORK/rm-target-2-kubeconfig
E2E_TARGET1_ENDPOINT=https://rm-target-1-control-plane:6443
E2E_TARGET2_ENDPOINT=https://rm-target-2-control-plane:6443
E2E_TARGET1_IP=$TARGET1_IP
E2E_CHARTS_URL=$CHARTS_URL
E2E_DATABASE_URL=postgres://postgres:postgres@localhost:$PG_PORT/rm_e2e?sslmode=disable
E2E_CHART_REPO=$CHART_REPO
E2E_CHART_NAME=$CHART_NAME
E2E_CHART_OLD=$CHART_OLD
E2E_CHART_NEW=$CHART_NEW
E2E_API_PORT=$RM_API_PORT
E2E_DEX_ISSUER=$DEX_ISSUER
E2E_DEX_CLIENT_ID=$DEX_CLIENT_ID
E2E_DEX_CLIENT_SECRET=$DEX_CLIENT_SECRET
E2E_DEX_EMAIL=kilgore@kilgore.trout
E2E_DEX_PASSWORD=
ENV
echo "e2e environment ready: $WORK/env"
