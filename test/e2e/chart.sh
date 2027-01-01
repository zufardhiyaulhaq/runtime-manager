#!/usr/bin/env bash
# Installs the runtime-manager chart in the rm-argocd kind cluster the way the
# chart README does: an empty namespace, PostgreSQL, the env Secret and
# chart/values-e2e.yaml. Run setup.sh first (make e2e-chart does both).
#
# Usage: test/e2e/chart.sh [command [args...]]
#
# With a command, it then port-forwards the API, the ops port and PostgreSQL,
# runs the command in the repo root with the env below, and stops the
# port-forwards when the command ends. Its exit code is the command's.
# make e2e-chart runs: test/e2e/chart.sh go test -tags e2e -run TestE2EChart ./test/e2e/...
#
# Input (env):
#   RM_E2E_CHART          The chart. Default charts/runtime-manager (a path;
#                         relative paths start at the repo root).
#   RM_E2E_CHART_VERSION  Empty (default): RM_E2E_CHART is a local chart path.
#                         Set: install this published version. RM_E2E_CHART
#                         is then either a Helm repo URL (http:// or https://;
#                         the script adds it under a private Helm config and
#                         tries again until the version is in its index.yaml,
#                         by default 60 tries 10 s apart; a repo that is not
#                         served yet counts as a failed try), or
#                         <repo>/<chart> of a repo that `helm repo add`
#                         already added.
#   RM_E2E_CHART_WAIT_TRIES, RM_E2E_CHART_WAIT_SLEEP  The tries (60) and the
#                         seconds between them (10) of that wait.
#   RM_E2E_CHART_ONLY=1   Only find the chart (and wait for the published
#                         version), print it and exit. It needs no cluster.
#   RM_E2E_IMAGE          The image, <repository>:<tag>. Default
#                         runtime-manager:e2e. A name with no "/" is a local
#                         image: it is built from this tree. Any other name is
#                         pulled. Either way it is loaded into rm-argocd.
#   RM_E2E_{API,OPS,PG}_PORT  Local ports of the port-forwards (15571-15573).
#                         Below 32768: Linux gives out the ports from there
#                         up to any program, so one of them can be taken.
#
# Env of the command:
#   RM_E2E_SERVER=chart, RM_E2E_URL (API and UI), RM_E2E_OPS_URL (/healthz,
#   /readyz), RM_E2E_TOKEN (the static admin token), RM_E2E_DATABASE_URL,
#   RM_E2E_NAMESPACE, RM_E2E_RELEASE.
set -euo pipefail
cd "$(dirname "$0")"
source ./versions.env
ROOT=$(cd ../.. && pwd)
WORK="$PWD/.work"
umask 077
export KUBECONFIG="$WORK/kubeconfig"
KIND=(go run "sigs.k8s.io/kind@$KIND_VERSION")
CLUSTER=rm-argocd
CHART=${RM_E2E_CHART:-charts/runtime-manager}
CHART_VERSION=${RM_E2E_CHART_VERSION:-}
IMAGE=${RM_E2E_IMAGE:-runtime-manager:e2e}
API_PORT=${RM_E2E_API_PORT:-15571}
OPS_PORT=${RM_E2E_OPS_PORT:-15572}
PG_PORT=${RM_E2E_PG_PORT:-15573}
# The release name holds the chart name, so the chart's full name (the
# Deployment and the Service) is the release name.
NS=runtime-manager
RELEASE=runtime-manager
# TestE2EChart uses the same name (chartTarget1Admin).
T1_ADMIN=target1-admin-internal
SECRET_NS=rm-e2e

k() { kubectl --context "kind-$CLUSTER" "$@"; }

diagnose() {
  echo "--- pods in $NS" >&2
  k -n "$NS" get pods -o wide >&2 || true
  k -n "$NS" describe pods -l "app.kubernetes.io/instance=$RELEASE" >&2 || true
  echo "--- logs of $RELEASE" >&2
  k -n "$NS" logs -l "app.kubernetes.io/instance=$RELEASE" --all-containers --prefix --tail=50 >&2 || true
  echo "--- logs of $RELEASE before a restart" >&2
  k -n "$NS" logs -l "app.kubernetes.io/instance=$RELEASE" --all-containers --prefix --tail=50 --previous >&2 || true
}

# On every exit: the pods and logs when the install or the command failed,
# then stop the port-forwards and remove the files that hold secrets.
DIAGNOSE=""
PIDS=()
cleanup() {
  local rc=$?
  if [ $rc -ne 0 ] && [ -n "$DIAGNOSE" ]; then diagnose; fi
  for p in ${PIDS[@]+"${PIDS[@]}"}; do kill "$p" 2>/dev/null || true; done
  rm -f "$WORK/chart-secret.env" "$WORK/target1-internal-kubeconfig" "$WORK/chart-image.tar"
  exit $rc
}
trap cleanup EXIT

# The image: <repository>:<tag>, the tag after the last ":" of the last part.
case "${IMAGE##*/}" in
  *:*) IMAGE_REPO=${IMAGE%:*} IMAGE_TAG=${IMAGE##*:} ;;
  *) echo "RM_E2E_IMAGE must be <repository>:<tag>, got $IMAGE" >&2; exit 1 ;;
esac

# The chart: a local path, a repo URL or <repo>/<chart>.
if [ -z "$CHART_VERSION" ]; then
  case "$CHART" in /*) ;; *) CHART="$ROOT/$CHART" ;; esac
  [ -f "$CHART/Chart.yaml" ] || { echo "no chart at $CHART" >&2; exit 1; }
  CHART_ARGS=("$CHART")
else
  case "$CHART" in
    http://*|https://*)
      # A private Helm config: the user's repo list is not changed.
      export HELM_REPOSITORY_CONFIG="$WORK/helm/repositories.yaml" HELM_REPOSITORY_CACHE="$WORK/helm/cache"
      mkdir -p "$WORK/helm"
      tries=${RM_E2E_CHART_WAIT_TRIES:-60}
      pause=${RM_E2E_CHART_WAIT_SLEEP:-10}
      found=""
      # The stderr of the helm command that failed last. It is printed if
      # every try fails, so the log shows a 404, a network error or a
      # missing version.
      err="$WORK/helm/poll.err"
      # repo add --force-update reads index.yaml again on every try. It
      # fails while the repo is not served yet (404, host not reachable),
      # which is what a new release looks like at first.
      for i in $(seq "$tries"); do
        if helm repo add rm-e2e "$CHART" --force-update >/dev/null 2>"$err" \
          && helm show chart rm-e2e/runtime-manager --version "$CHART_VERSION" >/dev/null 2>"$err"; then
          found=1
          break
        fi
        echo "waiting for runtime-manager $CHART_VERSION in $CHART/index.yaml (try $i of $tries)"
        if [ "$i" -lt "$tries" ]; then sleep "$pause"; fi
      done
      if [ -z "$found" ]; then
        echo "runtime-manager $CHART_VERSION is not in $CHART/index.yaml after $tries tries, $pause s apart. The last helm error:" >&2
        sed 's/^/  /' "$err" >&2
        exit 1
      fi
      CHART=rm-e2e/runtime-manager
      ;;
    */*) helm repo update "${CHART%%/*}" >/dev/null ;;
    *) echo "with RM_E2E_CHART_VERSION, RM_E2E_CHART must be a Helm repo URL or <repo>/<chart>, got $CHART" >&2; exit 1 ;;
  esac
  CHART_ARGS=("$CHART" --version "$CHART_VERSION")
fi
if [ "${RM_E2E_CHART_ONLY:-}" = 1 ]; then
  echo "chart: ${CHART_ARGS[*]}"
  exit 0
fi
[ -f "$WORK/env" ] || { echo "run test/e2e/setup.sh first" >&2; exit 1; }

# Load an image into rm-argocd. docker save with --platform keeps only the
# platform of the node, so a multi-platform image loads too.
PLATFORM="linux/$(docker version -f '{{.Server.Arch}}')"
load() {
  local archive="$WORK/chart-image.tar"
  docker save --platform "$PLATFORM" -o "$archive" "$1"
  "${KIND[@]}" load image-archive "$archive" --name "$CLUSTER" >/dev/null
  rm -f "$archive"
  echo "loaded $1 into $CLUSTER"
}
if [[ "$IMAGE" == */* ]]; then
  docker pull -q --platform "$PLATFORM" "$IMAGE" >/dev/null
else
  docker build --build-arg VERSION=e2e -t "$IMAGE" "$ROOT"
fi
load "$IMAGE"
docker image inspect "$POSTGRES_IMAGE" >/dev/null 2>&1 || docker pull -q --platform "$PLATFORM" "$POSTGRES_IMAGE" >/dev/null
load "$POSTGRES_IMAGE"

# The kubeconfig of target 1 with its address on the kind network, for the
# k8s-secret store. The one setup.sh stores points at 127.0.0.1, which only
# the host can reach.
"${KIND[@]}" get kubeconfig --internal --name rm-target-1 > "$WORK/target1-internal-kubeconfig"
k -n "$SECRET_NS" create secret generic "$T1_ADMIN" --from-file=kubeconfig="$WORK/target1-internal-kubeconfig" --dry-run=client -o yaml | k apply -f - >/dev/null
rm -f "$WORK/target1-internal-kubeconfig"

# A namespace that never had the chart: remove what an earlier run left.
helm --kube-context "kind-$CLUSTER" -n "$NS" uninstall "$RELEASE" --wait >/dev/null 2>&1 || true
k delete namespace "$NS" --ignore-not-found --wait=true --timeout=180s >/dev/null
k create namespace "$NS" >/dev/null

sed "s|POSTGRES_IMAGE|$POSTGRES_IMAGE|" chart/postgres.yaml | k -n "$NS" apply -f - >/dev/null
k -n "$NS" rollout status deployment postgres --timeout=300s
# A ready pod is not enough: its Service refuses connections until kube-proxy has
# the new rules. The server then stops at the first migration, and the test finds
# a restart. So wait until PostgreSQL answers at the address of DATABASE_URL.
pg_up=""
for _ in $(seq 60); do
  if k -n "$NS" exec deployment/postgres -- pg_isready -q -h "postgres.$NS.svc" -U postgres -d runtime_manager; then pg_up=1; break; fi
  sleep 1
done
[ -n "$pg_up" ] || { echo "PostgreSQL did not answer at postgres.$NS.svc" >&2; exit 1; }

# The Secret of the chart README: the database URL, a new DB key and a new
# admin token. Written to a file only the owner can read, not to the command
# line.
TOKEN=$(openssl rand -hex 32)
DB_KEY=$(openssl rand -base64 32)
cat > "$WORK/chart-secret.env" <<SECRET
DATABASE_URL=postgres://postgres:postgres@postgres.$NS.svc:5432/runtime_manager?sslmode=disable
RUNTIME_MANAGER_DB_KEY=$DB_KEY
RM_ADMIN_TOKEN=$TOKEN
SECRET
k -n "$NS" create secret generic runtime-manager-env --from-env-file="$WORK/chart-secret.env" >/dev/null
rm -f "$WORK/chart-secret.env"

# From here on, a failure prints the pods and their logs (cleanup).
DIAGNOSE=1
helm --kube-context "kind-$CLUSTER" -n "$NS" install "$RELEASE" "${CHART_ARGS[@]}" \
  -f chart/values-e2e.yaml --set "image.repository=$IMAGE_REPO" --set "image.tag=$IMAGE_TAG" \
  --wait --timeout 5m
echo "installed $RELEASE (${CHART_ARGS[*]}, image $IMAGE) in $NS"

[ $# -gt 0 ] || exit 0

# Port-forwards: the API Service, the ops port of one pod (the Service has
# only the API port) and PostgreSQL. cleanup stops them when this script ends.
LOG="$WORK/chart-port-forward.log"
: > "$LOG"
# kubectl itself, not the k function: $! of a function is a subshell, and
# killing it would leave kubectl running. --address: without it kubectl keeps
# running on [::1] only when the port is taken on 127.0.0.1.
for pf in "svc/$RELEASE $API_PORT:8080" "deployment/$RELEASE $OPS_PORT:9090" "svc/postgres $PG_PORT:5432"; do
  # shellcheck disable=SC2086 # the target and the ports are 2 words
  kubectl --context "kind-$CLUSTER" -n "$NS" port-forward --address 127.0.0.1 $pf >>"$LOG" 2>&1 &
  PIDS+=($!)
done
up=""
for _ in $(seq 60); do
  # One that stopped (its port is taken) does not come back.
  for p in "${PIDS[@]}"; do kill -0 "$p" 2>/dev/null || break 2; done
  if curl -fs -m 5 "http://127.0.0.1:$OPS_PORT/healthz" >/dev/null && curl -fs -m 5 -o /dev/null "http://127.0.0.1:$API_PORT/" \
    && (exec 3<>"/dev/tcp/127.0.0.1/$PG_PORT") 2>/dev/null; then up=1; break; fi
  sleep 1
done
[ -n "$up" ] || { echo "the port-forwards did not come up:" >&2; cat "$LOG" >&2; exit 1; }

cd "$ROOT"
RM_E2E_SERVER=chart \
RM_E2E_URL="http://127.0.0.1:$API_PORT" \
RM_E2E_OPS_URL="http://127.0.0.1:$OPS_PORT" \
RM_E2E_TOKEN="$TOKEN" \
RM_E2E_DATABASE_URL="postgres://postgres:postgres@127.0.0.1:$PG_PORT/runtime_manager?sslmode=disable" \
RM_E2E_NAMESPACE="$NS" \
RM_E2E_RELEASE="$RELEASE" \
  "$@"
