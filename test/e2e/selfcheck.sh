#!/usr/bin/env bash
# runs the agent's permission self-check against a real API server on a one-node kind cluster, for free
# it applies the chart's RBAC from deploy/agent/rbac.yaml and the role syncer's from the chart, then the Go test TestSelfCheckKind binds more to the agent and checks each is refused
#
#   selfcheck.sh        create, check, delete
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
e2e_bound_clis 120
root=$(cd "$here/../.." && pwd)
name=sd-selfcheck-$(date -u +%m%d%H%M%S)

# cleanup deletes the cluster and the run's folder however the run ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  kind delete cluster --name "$name" >/dev/null 2>&1 || true
  rm -rf "$work"
  exit "$rc"
}
e2e_traps cleanup
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig

kind create cluster --name "$name" --wait 120s
kubectl create namespace setdrift
kubectl create namespace shop
kubectl -n setdrift create serviceaccount setdrift-agent
kubectl apply -f "$root/deploy/agent/rbac.yaml"
# the role syncer's ServiceAccount, ClusterRole and binding as the chart renders them, without its CronJob and Jobs, which this cluster has no image for
helm template setdrift-agent "$root/charts/setdrift-agent" --namespace setdrift --kube-version 1.30.0 --set destination.type=dir --show-only templates/rolesync.yaml |
  awk 'BEGIN { RS = "\n---\n" } /\nkind: (ServiceAccount|ClusterRole|ClusterRoleBinding)\n/ { print "---"; print }' >"$work/rolesync-rbac.yaml"
[ "$(grep -c '^kind:' "$work/rolesync-rbac.yaml")" = 3 ] || { echo "selfcheck: the chart didn't render the role syncer's ServiceAccount, ClusterRole and binding" >&2; exit 1; }
kubectl apply -f "$work/rolesync-rbac.yaml"
cd "$root"
SELFCHECK_KUBECONFIG=$KUBECONFIG go test -count=1 -run TestSelfCheckKind -v ./internal/agent/
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
