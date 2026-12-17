#!/usr/bin/env bash
# checks the agent chart needs a destination, grants only reads, never through a wildcard group, which matches the core group and its subresources like nodes/proxy,
# and that the buffer's volume is bigger than the buffer, so the kubelet never evicts the pod for filling it
set -euo pipefail

# running from the repo root no matter where the script was called from
cd "$(dirname "$0")/.."

chart=charts/setdrift-agent
render() { helm template acme "$chart" --set destination.type=ingest --set ingest.url=https://ingest.example.com "$@"; }
fail() {
  echo "check-agent-chart: $*" >&2
  exit 1
}

rbac=$(render --show-only templates/rbac.yaml)
# no wildcard API group, in a list on one line or in a block list
grep -Eq 'apiGroups:.*"\*"|^ *- "?\*"?$' <<<"$rbac" && fail "a ClusterRole rule uses a wildcard API group"
# the core group's rule names resources, with no wildcard and no subresource
core=$(grep -A2 'apiGroups: \[""\]' <<<"$rbac")
grep -Eq '\*|/' <<<"$core" && fail "the core group's rule grants a wildcard or a subresource"
# the only verbs are reads, in the ClusterRole
cluster_verbs=$(sed -n '/kind: ClusterRole$/,/^---/p' <<<"$rbac" | grep 'verbs:' | sort -u)
[ "$cluster_verbs" = "    verbs: [get, list, watch]" ] || fail "the ClusterRole has verbs other than get, list and watch"
# a wildcard group in rbac.extraApiGroups is refused
render --set 'rbac.extraApiGroups={*}' >/dev/null 2>&1 && fail "rbac.extraApiGroups took a wildcard"

# no destination fails the render, with what to set
out=$(helm template acme "$chart" 2>&1) && fail "the chart rendered without destination.type"
grep -q 'destination.type is required' <<<"$out" || fail "no destination failed without saying destination.type is required"

# values from a chart without rbac, as helm upgrade --reuse-values keeps them, still render
render --set rbac=null >/dev/null || fail "the chart doesn't render without rbac values, as after helm upgrade --reuse-values"

# the emptyDir is bigger than buffer.maxSize, here 2Gi
limit=$(render --set buffer.maxSize=2Gi --show-only templates/deployment.yaml | sed -n 's/^ *sizeLimit: *//p')
[ "${limit:-0}" -gt 2147483648 ] || fail "the buffer's emptyDir ($limit) is not bigger than buffer.maxSize (2Gi)"
# a claim no bigger than the buffer is refused
render --set buffer.persistence.enabled=true --set buffer.persistence.size=256Mi --set buffer.maxSize=300Mi >/dev/null 2>&1 &&
  fail "a claim smaller than buffer.maxSize was taken"

echo "agent chart: needs a destination, reads only, buffer volume fits"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
