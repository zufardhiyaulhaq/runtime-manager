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
docker rm -f rm-e2e-pg rm-e2e-dex >/dev/null 2>&1 || true
rm -rf "$WORK"
