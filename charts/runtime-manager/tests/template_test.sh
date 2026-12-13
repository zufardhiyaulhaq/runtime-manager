#!/usr/bin/env bash
# Renders the runtime-manager chart with `helm template` and checks the
# output. Run it with `make chart-test` (CI runs the same target).
# Every case uses ci-values.yaml; some add --set flags on top.
set -u

ROOT=$(cd "$(dirname "$0")/../../.." && pwd)
CHART="$ROOT/charts/runtime-manager"
CI_VALUES="$CHART/ci-values.yaml"

pass=0
failed=0

ok() { pass=$((pass + 1)); echo "ok   $1"; }
bad() { failed=$((failed + 1)); echo "FAIL $1"; }

# render [--set ...]: prints the rendered chart (and helm's errors).
render() {
  helm template t "$CHART" -n rm -f "$CI_VALUES" "$@" 2>&1
}

# only <template> [--set ...]: renders one template file. Empty when the
# file renders nothing.
only() {
  local tpl=$1
  shift
  helm template t "$CHART" -n rm -f "$CI_VALUES" --show-only "templates/$tpl" "$@" 2>/dev/null
}

# has <name> <extended regexp> <text>
has() {
  if grep -E -q -- "$2" <<<"$3"; then ok "$1"; else bad "$1 (no match for: $2)"; fi
}

# hasnt <name> <extended regexp> <text>: the text must hold at least one
# rendered object, so a failed render never passes an absence check.
hasnt() {
  if ! grep -E -q -- '^kind: ' <<<"$3"; then
    bad "$1 (nothing was rendered)"
  elif grep -E -q -- "$2" <<<"$3"; then
    bad "$1 (unexpected match for: $2)"
  else
    ok "$1"
  fi
}

# count <name> <want> <extended regexp> <text>
count() {
  local got
  got=$(grep -E -c -- "$3" <<<"$4")
  if [ "$got" = "$2" ]; then ok "$1"; else bad "$1 (want $2 matches of $3, got $got)"; fi
}

# block <text> <key> <lines>: the key's line and the lines after it.
block() {
  grep -E -A "$3" -- "^ *$2:" <<<"$1"
}

# fails <name> <message> [--set ...]: the render must fail with the message.
fails() {
  local name=$1 msg=$2 out
  shift 2
  if out=$(render "$@"); then
    bad "$name (render did not fail)"
  elif grep -F -q -- "$msg" <<<"$out"; then
    ok "$name"
  else
    bad "$name (failed, but not with \"$msg\": $out)"
  fi
}

# renders <name> [--set ...]: the render must succeed.
renders() {
  local name=$1 out
  shift
  if out=$(render "$@"); then ok "$name"; else bad "$name ($out)"; fi
}

echo "== defaults"
renders "ci-values render"
deploy=$(only deployment.yaml)
has "Deployment replicas: 2" '^  replicas: 2$' "$deploy"
has "container port http 8080" 'containerPort: 8080' "$deploy"
has "container port ops 9090" 'containerPort: 9090' "$deploy"
has "port 8080 is named http" '^ *- name: http$' "$deploy"
has "port 9090 is named ops" '^ *- name: ops$' "$deploy"
has "the pod has 90 s to stop" '^      terminationGracePeriodSeconds: 90$' "$deploy"
live=$(block "$deploy" livenessProbe 4)
has "liveness probe GET /healthz" 'path: /healthz' "$live"
has "liveness probe on ops" 'port: ops' "$live"
ready=$(block "$deploy" readinessProbe 4)
has "readiness probe GET /readyz" 'path: /readyz' "$ready"
has "readiness probe on ops" 'port: ops' "$ready"
envfrom=$(block "$deploy" envFrom 3)
has "envFrom secretRef names existingSecret" 'name: runtime-manager-env$' "$envfrom"
has "checksum/config annotation" 'checksum/config: [0-9a-f]{64}' "$deploy"
has "config mounted at /etc/runtime-manager/config.yaml" 'mountPath: /etc/runtime-manager/config.yaml' "$deploy"
has "emptyDir mounted at /tmp" 'mountPath: /tmp$' "$deploy"
has "emptyDir volume" 'emptyDir: \{\}' "$deploy"
# D8 security context.
has "pod runAsNonRoot" 'runAsNonRoot: true' "$deploy"
has "pod runAsUser 65532" 'runAsUser: 65532' "$deploy"
has "pod runAsGroup 65532" 'runAsGroup: 65532' "$deploy"
has "pod fsGroup 65532" 'fsGroup: 65532' "$deploy"
has "pod seccomp RuntimeDefault" 'type: RuntimeDefault' "$deploy"
has "container allowPrivilegeEscalation false" 'allowPrivilegeEscalation: false' "$deploy"
has "container readOnlyRootFilesystem" 'readOnlyRootFilesystem: true' "$deploy"
has "container drops ALL capabilities" '^ *- ALL$' "$deploy"
pdb=$(only pdb.yaml)
has "PDB kind" '^kind: PodDisruptionBudget$' "$pdb"
has "PDB minAvailable: 1" 'minAvailable: 1$' "$pdb"
cm=$(only configmap.yaml)
has "ConfigMap name <fullname>-config" '^  name: t-runtime-manager-config$' "$cm"
has "ConfigMap listen \":8080\"" '^    listen: ":8080"$' "$cm"
has "ConfigMap ops_listen \":9090\"" '^    ops_listen: ":9090"$' "$cm"
has "ConfigMap keeps the given config" 'token_env: RM_ADMIN_TOKEN' "$cm"
svc=$(only service.yaml)
has "Service <fullname>" '^  name: t-runtime-manager$' "$svc"
has "Service port 8080" 'port: 8080' "$svc"

echo "== listen keys the user sets win"
cm=$(only configmap.yaml --set config.listen=0.0.0.0:8080)
has "user listen is kept" '^    listen: "?0.0.0.0:8080"?$' "$cm"
count "listen appears once" 1 '^    listen:' "$cm"

echo "== metrics"
out=$(render --set metrics.enabled=false)
hasnt "metrics off: no -metrics Service" 'name: t-runtime-manager-metrics' "$out"
hasnt "metrics off: no ServiceMonitor" 'kind: ServiceMonitor' "$out"
out=$(render --set metrics.enabled=true --set metrics.serviceMonitor.enabled=true)
has "metrics on: -metrics Service" 'name: t-runtime-manager-metrics' "$out"
has "metrics on: ServiceMonitor" '^kind: ServiceMonitor$' "$out"
msvc=$(only metrics-service.yaml --set metrics.enabled=true)
has "-metrics Service port 9090" 'port: 9090' "$msvc"
sm=$(only servicemonitor.yaml --set metrics.enabled=true --set metrics.serviceMonitor.enabled=true)
has "ServiceMonitor path /metrics" 'path: /metrics' "$sm"
out=$(render --set metrics.enabled=true --set metrics.serviceMonitor.enabled=false)
has "metrics on, monitor off: -metrics Service" 'name: t-runtime-manager-metrics' "$out"
hasnt "metrics on, monitor off: no ServiceMonitor" 'kind: ServiceMonitor' "$out"

echo "== RBAC follows credential_stores.k8s_secret"
out=$(render)
hasnt "no k8s_secret: no Role" '^kind: Role$' "$out"
hasnt "no k8s_secret: no RoleBinding" '^kind: RoleBinding$' "$out"
rbac=$(only rbac.yaml --set 'config.credential_stores.k8s_secret.namespaces={a,b}')
count "k8s_secret a,b: 2 Roles" 2 '^kind: Role$' "$rbac"
count "k8s_secret a,b: 2 RoleBindings" 2 '^kind: RoleBinding$' "$rbac"
count "k8s_secret a,b: 2 objects in a" 2 '^  namespace: a$' "$rbac"
count "k8s_secret a,b: 2 objects in b" 2 '^  namespace: b$' "$rbac"
has "Role is on secrets" 'resources: \["secrets"\]' "$rbac"
count "Role verbs are only get" 2 'verbs: \["get"\]$' "$rbac"
hasnt "Role has no write verb" 'create|update|patch|delete|list|watch|"\*"' "$rbac"
has "RoleBinding names the ServiceAccount" 'name: t-runtime-manager$' "$rbac"
out=$(render --set 'config.credential_stores.k8s_secret.namespaces={a,b}' --set config.credential_stores.k8s_secret.kubeconfig_path=/etc/kube/config)
hasnt "kubeconfig_path set: no Role" '^kind: Role$' "$out"
hasnt "kubeconfig_path set: no RoleBinding" '^kind: RoleBinding$' "$out"

echo "== PDB"
out=$(render --set replicaCount=1)
hasnt "replicaCount=1: no PDB" 'kind: PodDisruptionBudget' "$out"
has "replicaCount=1: replicas: 1" '^  replicas: 1$' "$out"
out=$(render --set podDisruptionBudget.enabled=false)
hasnt "podDisruptionBudget.enabled=false: no PDB" 'kind: PodDisruptionBudget' "$out"

echo "== guards"
fails "existingSecret empty" "existingSecret is required" --set existingSecret=
fails "oidc without external_url" "config.external_url is required when config.auth.oidc is set" \
  --set config.auth.oidc.issuer=https://idp.example.com
renders "oidc with external_url" --set config.auth.oidc.issuer=https://idp.example.com \
  --set config.external_url=https://rm.example.com
fails "ingress without hosts" "ingress.hosts" --set ingress.enabled=true
fails "listen on another port" "config.listen must use port 8080" --set config.listen=:8081
fails "ops_listen on another port" "config.ops_listen must use port 9090" --set config.ops_listen=:9091
renders "listen 0.0.0.0:8080" --set config.listen=0.0.0.0:8080 --set config.ops_listen=0.0.0.0:9090
fails "in-cluster k8s_secret with the default ServiceAccount" \
  "serviceAccount.name is required when serviceAccount.create is false and config.credential_stores.k8s_secret is used in-cluster" \
  --set serviceAccount.create=false --set 'config.credential_stores.k8s_secret.namespaces={a}'
rbac=$(only rbac.yaml --set serviceAccount.create=false --set serviceAccount.name=rm-reader \
  --set 'config.credential_stores.k8s_secret.namespaces={a}')
has "named ServiceAccount is bound" 'name: rm-reader$' "$rbac"
renders "no ServiceAccount, k8s_secret in another cluster" --set serviceAccount.create=false \
  --set 'config.credential_stores.k8s_secret.namespaces={a}' \
  --set config.credential_stores.k8s_secret.kubeconfig_path=/etc/kube/config

echo "== ingress"
out=$(render)
hasnt "ingress off by default" 'kind: Ingress' "$out"
ing=$(only ingress.yaml --set ingress.enabled=true --set 'ingress.hosts[0].host=rm.example.com' \
  --set 'ingress.hosts[0].paths[0].path=/' --set 'ingress.hosts[0].paths[0].pathType=Prefix')
has "ingress on: Ingress" '^kind: Ingress$' "$ing"
has "ingress apiVersion networking.k8s.io/v1" '^apiVersion: networking.k8s.io/v1$' "$ing"
has "ingress host" 'host: "?rm.example.com"?' "$ing"
has "ingress backend is <fullname>" 'name: t-runtime-manager$' "$ing"

echo "== network policy"
out=$(render)
hasnt "network policy off by default" 'kind: NetworkPolicy' "$out"
np=$(only networkpolicy.yaml --set networkPolicy.enabled=true \
  --set 'networkPolicy.metricsFrom[0].namespaceSelector.matchLabels.name=monitoring')
has "network policy on" '^kind: NetworkPolicy$' "$np"
has "network policy opens 8080" 'port: 8080' "$np"
has "network policy opens 9090" 'port: 9090' "$np"
has "network policy 9090 from metricsFrom" 'name: monitoring' "$np"

echo "== extra env"
deploy=$(only deployment.yaml --set 'extraEnv[0].name=OTEL_EXPORTER_OTLP_ENDPOINT' \
  --set 'extraEnv[0].value=http://otel.example.com:4318')
has "extraEnv reaches the container" 'name: OTEL_EXPORTER_OTLP_ENDPOINT' "$deploy"
deploy=$(only deployment.yaml --set 'extraEnvFrom[0].secretRef.name=more-env')
has "extraEnvFrom reaches the container" 'name: more-env' "$deploy"

echo
echo "$pass passed, $failed failed"
[ "$failed" -eq 0 ]
