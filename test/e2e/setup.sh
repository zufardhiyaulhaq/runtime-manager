#!/usr/bin/env bash
# Creates 2 kind clusters (rm-argocd runs ArgoCD, rm-target receives addons),
# an ArgoCD account scoped like spec section 11, and a Postgres container.
# Writes test/e2e/.work/env for e2e_test.go. Uses its own kubeconfig file.
set -euo pipefail
cd "$(dirname "$0")"
source ./versions.env
WORK="$PWD/.work"
mkdir -p "$WORK"
export KUBECONFIG="$WORK/kubeconfig"
KIND=(go run "sigs.k8s.io/kind@$KIND_VERSION")
ARGO_PORT=${ARGO_PORT:-18080}
PG_PORT=${PG_PORT:-55433}

for c in rm-argocd rm-target; do
  if ! "${KIND[@]}" get clusters 2>/dev/null | grep -qx "$c"; then
    "${KIND[@]}" create cluster --name "$c" --wait 120s
  fi
done
"${KIND[@]}" get kubeconfig --name rm-target > "$WORK/target-kubeconfig"

k() { kubectl --context kind-rm-argocd "$@"; }
k create namespace argocd --dry-run=client -o yaml | k apply -f -
k apply -n argocd --server-side --force-conflicts -f "https://raw.githubusercontent.com/argoproj/argo-cd/$ARGOCD_VERSION/manifests/install.yaml" >/dev/null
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
k -n argocd rollout status deployment argocd-server --timeout=300s
k -n argocd rollout status statefulset argocd-application-controller --timeout=300s
k -n argocd rollout status deployment argocd-repo-server --timeout=300s

if [ -f "$WORK/port-forward.pid" ]; then kill "$(cat "$WORK/port-forward.pid")" 2>/dev/null || true; fi
k -n argocd port-forward svc/argocd-server "$ARGO_PORT:80" >"$WORK/port-forward.log" 2>&1 &
echo $! > "$WORK/port-forward.pid"
for _ in $(seq 60); do curl -fs "http://localhost:$ARGO_PORT/api/version" >/dev/null && break; sleep 1; done

PASS=$(k -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d)
ADMIN=$(curl -fs -H 'Content-Type: application/json' "http://localhost:$ARGO_PORT/api/v1/session" -d "$(jq -n --arg p "$PASS" '{username:"admin",password:$p}')" | jq -r .token)
TOKEN=$(curl -fs -H 'Content-Type: application/json' -H "Authorization: Bearer $ADMIN" -X POST "http://localhost:$ARGO_PORT/api/v1/account/runtime-manager/token" -d '{}' | jq -r .token)

if ! docker ps --format '{{.Names}}' | grep -qx rm-e2e-pg; then
  docker rm -f rm-e2e-pg >/dev/null 2>&1 || true
  docker run -d --name rm-e2e-pg -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=rm_e2e -p "$PG_PORT:5432" "$POSTGRES_IMAGE" >/dev/null
fi
for _ in $(seq 30); do docker exec rm-e2e-pg pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done

cat > "$WORK/env" <<ENV
E2E_ARGOCD_URL=http://localhost:$ARGO_PORT
E2E_ARGOCD_TOKEN=$TOKEN
E2E_ARGOCD_ADMIN_TOKEN=$ADMIN
E2E_TARGET_KUBECONFIG=$WORK/target-kubeconfig
E2E_TARGET_ENDPOINT=https://rm-target-control-plane:6443
E2E_DATABASE_URL=postgres://postgres:postgres@localhost:$PG_PORT/rm_e2e?sslmode=disable
E2E_CHART_REPO=$CHART_REPO
E2E_CHART_NAME=$CHART_NAME
E2E_CHART_OLD=$CHART_OLD
E2E_CHART_NEW=$CHART_NEW
ENV
echo "e2e environment ready: $WORK/env"
