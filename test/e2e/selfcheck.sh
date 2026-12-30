#!/usr/bin/env bash
# runs the agent's permission self-check against a real API server on a one-node kind cluster, for free
# it applies the chart's RBAC from deploy/agent/rbac.yaml, then the Go test TestSelfCheckKind binds more to the agent and checks each is refused
#
#   selfcheck.sh        create, check, delete
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
name=sd-selfcheck-$(date -u +%m%d%H%M%S)
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig

# cleanup deletes the cluster and the run's folder however the run ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  kind delete cluster --name "$name" >/dev/null 2>&1 || true
  rm -rf "$work"
  e2e_raw_tidy "$rc"
  exit "$rc"
}
trap cleanup EXIT

kind create cluster --name "$name" --wait 120s
kubectl create namespace setdrift
kubectl create namespace shop
kubectl -n setdrift create serviceaccount setdrift-agent
kubectl apply -f "$root/deploy/agent/rbac.yaml"
cd "$root"
SELFCHECK_KUBECONFIG=$KUBECONFIG go test -count=1 -run TestSelfCheckKind -v ./internal/agent/
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
