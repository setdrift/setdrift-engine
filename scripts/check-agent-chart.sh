#!/usr/bin/env bash
# checks the agent chart needs a destination, grants only reads and on Secrets only what the secrets value asks, pins a digest when given, limits egress, never through a wildcard group, which matches the core group and its subresources like nodes/proxy,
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
# the only verbs are reads, in the ClusterRole, with each secrets value
for mode in values metadata none; do
  cluster_role=$(render --set secrets=$mode --show-only templates/rbac.yaml | sed -n '/kind: ClusterRole$/,/^---/p')
  grep 'verbs:' <<<"$cluster_role" | grep -Ev '^ *verbs: \[(get, )?list, watch\]$' && fail "the ClusterRole has verbs other than get, list and watch with secrets=$mode"
  # the Secrets rule as each mode needs it, none grants nothing on them, names no get
  secrets_rule=$(grep -A2 'resources: \[secrets\]' <<<"$cluster_role" | grep 'verbs:' || true)
  case $mode in
  none) if grep -Eq '[[ ]secrets[],]' <<<"$cluster_role"; then fail "secrets=none still grants something on Secrets"; fi ;;
  metadata) grep -q 'verbs: \[list, watch\]' <<<"$secrets_rule" || fail "secrets=metadata grants more than list and watch on Secrets" ;;
  *) grep -q 'verbs: \[get, list, watch\]' <<<"$secrets_rule" || fail "secrets=$mode doesn't grant reading Secrets" ;;
  esac
  grep -q -- "--secrets=$mode" <<<"$(render --set secrets=$mode --show-only templates/deployment.yaml)" || fail "secrets=$mode isn't passed to the agent"
done
render --set secrets=keys >/dev/null 2>&1 && fail "secrets took a value other than values, metadata or none"
# rendered without a cluster, the common custom resource groups stand in for the CRDs lookup can't find
grep -q '"cert-manager.io"' <<<"$rbac" || fail "without a cluster the ClusterRole reads no custom resource group"
grep -q '"cert-manager.io"' <<<"$(render --set rbac.customResourceGroups=false --show-only templates/rbac.yaml)" &&
  fail "rbac.customResourceGroups=false still reads custom resource groups"
# runtime state isn't read
grep -Eq 'events|componentstatuses|coordination.k8s.io' <<<"$rbac" && fail "the ClusterRole reads runtime state the collector skips"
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

# a digest pins the image, a bad one is refused
digest=sha256:$(printf '%064d' 0)
grep -q "image: \"ghcr.io/setdrift/agent@$digest\"" <<<"$(render --set image.digest="$digest" --show-only templates/deployment.yaml)" ||
  fail "image.digest isn't used as repository@digest"
render --set image.digest=latest >/dev/null 2>&1 && fail "image.digest took something other than sha256:<64 hex>"

# the exclusions reach the agent's flags
grep -q -- '--exclude-namespaces=vault,kube-system' <<<"$(render --set 'exclude.namespaces={vault,kube-system}' --set 'exclude.kinds={Certificate.cert-manager.io}' \
  --show-only templates/deployment.yaml)" || fail "exclude.namespaces isn't passed to the agent"

# the egress policy is on by default, limits egress, lets nothing in without metrics, and goes away when turned off
np=$(render --show-only templates/networkpolicy.yaml)
grep -q 'policyTypes: \[Ingress, Egress\]' <<<"$np" || fail "the NetworkPolicy isn't on by default for ingress and egress"
grep -q 'ingress: \[\]' <<<"$np" || fail "the NetworkPolicy lets traffic in without metrics"
grep -q '169.254.0.0/16' <<<"$np" || fail "the NetworkPolicy's destination rule doesn't leave out link-local addresses, the cloud metadata address"
grep -q 'kind: NetworkPolicy' <<<"$(render --set networkPolicy.enabled=false --show-only templates/networkpolicy.yaml)" && fail "networkPolicy.enabled=false still renders the policy"
grep -q 'cidr: 10.0.0.1/32' <<<"$(render --set 'networkPolicy.apiServer.cidrs={10.0.0.1/32}' --show-only templates/networkpolicy.yaml)" ||
  fail "networkPolicy.apiServer.cidrs isn't used"

# values from a chart without the new values, as helm upgrade --reuse-values keeps them, still render, reading Secrets as before
grep -q -- '--secrets=values' <<<"$(render --set secrets=null --set configMaps=null --set exclude=null --set networkPolicy=null --show-only templates/deployment.yaml)" ||
  fail "the chart doesn't render without the secrets, exclude and networkPolicy values"

echo "agent chart: needs a destination, reads only, Secrets as asked, digest pinned, egress limited, buffer volume fits"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
