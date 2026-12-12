#!/usr/bin/env bash
# Deletes what setup.sh created. Safe to run more than once.
set -euo pipefail
cd "$(dirname "$0")"
source ./versions.env
WORK="$PWD/.work"
export KUBECONFIG="$WORK/kubeconfig"
if [ -f "$WORK/port-forward.pid" ]; then kill "$(cat "$WORK/port-forward.pid")" 2>/dev/null || true; fi
# rm-target is the single target of an older setup.
for c in rm-argocd rm-target-1 rm-target-2 rm-target; do go run "sigs.k8s.io/kind@$KIND_VERSION" delete cluster --name "$c" || true; done
# kind delete can leave a node container stopped but not removed. setup.sh
# would then reuse it and fail, so remove any node container that is left.
docker rm -f rm-e2e-pg rm-e2e-dex rm-argocd-control-plane rm-target-1-control-plane rm-target-2-control-plane rm-target-control-plane >/dev/null 2>&1 || true
rm -rf "$WORK"
