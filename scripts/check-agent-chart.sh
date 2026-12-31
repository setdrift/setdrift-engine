#!/usr/bin/env bash
# checks the agent chart needs a destination, grants only reads and none on Secrets, in no Role at all, pins a digest when given, limits egress, never through a wildcard group, which matches the core group and its subresources like nodes/proxy,
# and that the buffer's volume is bigger than the buffer, so the kubelet never evicts the pod for filling it
set -euo pipefail

# running from the repo root no matter where the script was called from
cd "$(dirname "$0")/.."

chart=charts/setdrift-agent
render() { helm template acme "$chart" --set destination.type=ingest --set ingest.url=https://ingest.example.com --set rbac.renderedGroupsOnly=true "$@"; }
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
grep 'verbs:' <<<"$rbac" | grep -Ev '^ *verbs: \[get, list, watch\]$' && fail "the ClusterRole has verbs other than get, list and watch"
# no rule in any template names Secrets, and theres no Role, the agent keeps its key on its volume
all=$(render)
if grep -Eq '[[ ]secrets[],]' <<<"$rbac"; then fail "the ClusterRole grants something on Secrets"; fi
grep -Eq '^kind: (Role|RoleBinding)$' <<<"$all" && fail "the chart renders a Role or RoleBinding, the agent needs neither"
grep -q -- '--state-file=/var/lib/setdrift-agent/state/state.json' <<<"$all" || fail "the agent's state file isn't on its volume"
grep -q 'fieldPath: spec.serviceAccountName' <<<"$all" || fail "the self-check isn't told the agent's ServiceAccount"
# rbac.create=false renders no RBAC, for RBAC applied from deploy/agent/rbac.yaml
grep -q 'kind: ClusterRole' <<<"$(render --set rbac.create=false)" && fail "rbac.create=false still renders the ClusterRole"
# rendered without a cluster, the common custom resource groups stand in for the CRDs lookup can't find
grep -q '"cert-manager.io"' <<<"$rbac" || fail "without a cluster the ClusterRole reads no custom resource group"
grep -q '"cert-manager.io"' <<<"$(render --set rbac.customResourceGroups=false --show-only templates/rbac.yaml)" &&
  fail "rbac.customResourceGroups=false still reads custom resource groups"
# without a cluster and with no CRD groups named, the render fails and says how to name them, rather than quietly reading only the common groups
bare() { helm template acme "$chart" --set destination.type=ingest --set ingest.url=https://ingest.example.com "$@"; }
out=$(bare 2>&1) && fail "rendered without a cluster or rbac.extraApiGroups, the chart didn't fail"
grep -q 'rbac.extraApiGroups' <<<"$out" || fail "the render without CRD groups failed without naming rbac.extraApiGroups"
grep -q '"acme.example.com"' <<<"$(bare --set 'rbac.extraApiGroups={acme.example.com}' --show-only templates/rbac.yaml)" ||
  fail "rbac.extraApiGroups doesn't stand in for the CRD lookup without a cluster"
bare --set rbac.customResourceGroups=false >/dev/null || fail "rbac.customResourceGroups=false doesn't render without a cluster"
bare --set rbac.create=false >/dev/null || fail "rbac.create=false doesn't render without a cluster"
# runtime state isn't read
grep -Eq 'events|componentstatuses|coordination.k8s.io' <<<"$rbac" && fail "the ClusterRole reads runtime state the collector skips"
# a wildcard group in rbac.extraApiGroups is refused
render --set 'rbac.extraApiGroups={*}' >/dev/null 2>&1 && fail "rbac.extraApiGroups took a wildcard"

# no destination fails the render, with what to set
out=$(helm template acme "$chart" --set rbac.renderedGroupsOnly=true 2>&1) && fail "the chart rendered without destination.type"
grep -q 'destination.type is required' <<<"$out" || fail "no destination failed without saying destination.type is required"

# values from a chart without rbac, as helm upgrade --reuse-values keeps them, read with defaults: without a cluster that's the failure naming rbac.extraApiGroups
grep -q 'rbac.extraApiGroups' <<<"$(render --set rbac=null 2>&1)" || fail "the chart doesn't read its defaults without rbac values, as after helm upgrade --reuse-values"

# the emptyDir is bigger than buffer.maxSize, here 2Gi
limit=$(render --set buffer.persistence.enabled=false --set buffer.maxSize=2Gi --show-only templates/deployment.yaml | sed -n 's/^ *sizeLimit: *//p')
[ "${limit:-0}" -gt 2147483648 ] || fail "the buffer's emptyDir ($limit) is not bigger than buffer.maxSize (2Gi)"
# with ingest the key and sequence are on a claim by default, so a new pod needs no new token; false keeps the emptyDir, and s3 keeps it by default
grep -q 'claimName: acme-buffer' <<<"$(render --show-only templates/deployment.yaml)" || fail "with ingest the agent's state isn't on a claim by default"
grep -q 'kind: PersistentVolumeClaim' <<<"$(render --show-only templates/pvc.yaml)" || fail "with ingest the chart renders no claim by default"
grep -q 'claimName' <<<"$(render --set buffer.persistence.enabled=false --show-only templates/deployment.yaml)" && fail "buffer.persistence.enabled=false still uses the claim"
s3() { helm template acme "$chart" --set destination.type=s3 --set s3.bucket=acme-snapshots --set rbac.renderedGroupsOnly=true "$@"; }
grep -q 'claimName' <<<"$(s3 --show-only templates/deployment.yaml)" && fail "with s3 the agent uses a claim by default"
grep -q 'claimName: acme-buffer' <<<"$(s3 --set buffer.persistence.enabled=true --show-only templates/deployment.yaml)" || fail "buffer.persistence.enabled=true doesn't use the claim with s3"
render --set buffer.persistence.enabled=yes >/dev/null 2>&1 && fail "buffer.persistence.enabled took something other than true, false or empty"
# with no size the claim holds the buffer's volume, maxSize, a quarter more and 64Mi, so a bigger buffer still renders
claim=$(render --show-only templates/pvc.yaml | sed -n 's/^ *storage: *//p')
[ "$claim" = 314Mi ] || fail "the default claim ($claim) isn't 314Mi, the volume for the 200Mi buffer"
claim=$(render --set buffer.maxSize=300Mi --show-only templates/pvc.yaml 2>&1 | sed -n 's/^ *storage: *//p')
[ "$claim" = 439Mi ] || fail "with ingest and buffer.maxSize=300Mi the claim ($claim) isn't 439Mi"
render --set buffer.maxSize=300Mi >/dev/null 2>&1 || fail "ingest with buffer.maxSize=300Mi and no persistence values doesn't render"
grep -q 'storage: 1Gi' <<<"$(render --set buffer.persistence.size=1Gi --show-only templates/pvc.yaml)" || fail "buffer.persistence.size isn't the claim's size"
render --set buffer.persistence=null >/dev/null 2>&1 || fail "the chart doesn't render with buffer.persistence=null"
# a claim no bigger than the buffer is refused, when its size is set
render --set buffer.persistence.enabled=true --set buffer.persistence.size=256Mi --set buffer.maxSize=300Mi >/dev/null 2>&1 &&
  fail "a claim smaller than buffer.maxSize was taken"
render --set buffer.persistence.size=256Mi --set buffer.maxSize=300Mi >/dev/null 2>&1 &&
  fail "a claim smaller than buffer.maxSize was taken with persistence on by default"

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
# DNS no pod serves, like EKS Auto Mode's on each node: by networkPolicy.dns.cidrs, and rendered without a cluster by the private ranges only
dns=$(awk '/# DNS$/,/# the Kubernetes API server/' <<<"$np")
grep -q 'cidr: 172.16.0.0/12' <<<"$dns" || fail "rendered without a cluster, the DNS rule doesn't name the private ranges"
grep -Eq 'cidr: (0\.0\.0\.0/0|::/0)' <<<"$dns" && fail "the DNS rule allows any address"
grep -q 'cidr: 172.20.0.10/32' <<<"$(render --set 'networkPolicy.dns.cidrs={172.20.0.10/32}' --show-only templates/networkpolicy.yaml)" ||
  fail "networkPolicy.dns.cidrs isn't used"

# values from a chart without the new values, as helm upgrade --reuse-values keeps them, still render
grep -q -- '--configmaps=values' <<<"$(render --set configMaps=null --set exclude=null --set networkPolicy=null --show-only templates/deployment.yaml)" ||
  fail "the chart doesn't render without the configMaps, exclude and networkPolicy values"

# the default topology renders no gatekeeper, and split renders the collector with no key, token or DNS, and a gatekeeper with no token of the cluster's
# the access policies name the gatekeeper on purpose, so a move to split is covered from the start, so these look past them
workloads=$(render --set accessPolicies.enabled=false)
grep -Eq 'setdrift-gatekeeper|acme-gatekeeper|--destination=gate' <<<"$workloads" && fail "the default topology renders part of the gatekeeper"
keys=$(mktemp)
trap 'rm -f "$keys"' EXIT
printf '{"keys":[{"kty":"EC","kid":"acme","crv":"P-256","x":"AA","y":"AA"}]}' >"$keys"
nokeys() { render --set topology=split --set 'networkPolicy.apiServer.cidrs={10.0.0.1/32}' "$@"; }
split() { nokeys --set-file gatekeeper.serviceAccountKeys="$keys" "$@"; }
collector=$(split --show-only templates/deployment.yaml)
grep -q -- '--destination=gate' <<<"$collector" || fail "split: the collector doesn't send to the gatekeeper"
grep -Eq -- '--ingest-url|enrollment|state\.json|persistentVolumeClaim' <<<"$(split --set buffer.persistence.enabled=true --show-only templates/deployment.yaml)" &&
  fail "split: the collector holds the ingest URL, the enrollment token, the state file or the claim"
grep -q -- '--state-file=$' <<<"$collector" || fail "split: the collector's state file isn't empty"
grep -q 'persistentVolumeClaim' <<<"$collector" && fail "split: the collector mounts the claim by default"
gate=$(split --show-only templates/gatekeeper.yaml)
grep -q 'claimName: acme-buffer' <<<"$gate" || fail "split: the gatekeeper's key and sequence aren't on a claim by default"
grep -q 'automountServiceAccountToken: false' <<<"$gate" || fail "split: the gatekeeper mounts a ServiceAccount token"
grep -q 'publishNotReadyAddresses: true' <<<"$gate" || fail "split: a locked-down gatekeeper would leave its Service"
grep -q 'command: \[/usr/bin/setdrift-gatekeeper, status\]' <<<"$gate" || fail "split: the gatekeeper's readiness probe isn't the status command"
# the collector carries a token made for the gatekeeper, and the gatekeeper takes that ServiceAccount's and no other
grep -q 'audience: setdrift-gatekeeper' <<<"$collector" || fail "split: the collector has no token for the gatekeeper"
grep -q 'audience: setdrift-gatekeeper' <<<"$workloads" && fail "the default topology mounts a token for the gatekeeper"
grep -q -- '--collector=system:serviceaccount:default:acme' <<<"$gate" || fail "split: the gatekeeper isn't told which ServiceAccount the collector is"
grep -q 'jwks.json: "{\\"keys\\"' <<<"$gate" || fail "split: the gatekeeper isn't given the cluster's signing keys"
nokeys >/dev/null 2>&1 && fail "split rendered without the cluster's signing keys"
nokeys --set gatekeeper.serviceAccountKeys=acme >/dev/null 2>&1 && fail "split took signing keys that aren't a key set"
# the collector's policy: the API server and the gatekeeper's submit port, no DNS and never the canary
cpol=$(awk '/^# the collector reaches only/,/^---/' <<<"$gate")
grep -q 'cidr: 10.0.0.1/32' <<<"$cpol" || fail "split: the collector's policy doesn't name the API server"
grep -Eq 'port: (53|8081)$|0\.0\.0\.0/0' <<<"$cpol" && fail "split: the collector's policy allows DNS, the canary port or any address"
grep -Eq 'image: "ghcr.io/setdrift/gatekeeper@sha256:[0-9a-f]{64}"' <<<"$(split --show-only templates/gatekeeper.yaml)" ||
  fail "split doesn't run the released gatekeeper by digest"
split --set gatekeeper.image.tag= --set gatekeeper.image.digest= >/dev/null 2>&1 && fail "split rendered without a gatekeeper image"
render --set topology=split --set-file gatekeeper.serviceAccountKeys="$keys" >/dev/null 2>&1 && fail "split rendered without the API server's addresses"
split --set networkPolicy.enabled=false >/dev/null 2>&1 && fail "split rendered without its NetworkPolicies"
helm template acme "$chart" --set destination.type=s3 --set s3.bucket=acme-snapshots --set rbac.renderedGroupsOnly=true --set topology=split >/dev/null 2>&1 && fail "split rendered with the s3 destination"
render --set topology=both >/dev/null 2>&1 && fail "topology took something other than single or split"
grep -q -- '--state-file=/var/lib/setdrift-agent/state/state.json' <<<"$(render --set topology=null --set gatekeeper=null)" ||
  fail "the chart doesn't render without the topology and gatekeeper values"

# no PriorityClass by default; priorityClass.create makes one both pods run with, priorityClassName names another, and a value Kubernetes keeps for itself is refused
grep -Eq 'kind: PriorityClass|priorityClassName' <<<"$all$(split)" && fail "the default render has a PriorityClass"
grep -q 'kind: PriorityClass' <<<"$(render --set priorityClass.create=true --show-only templates/priorityclass.yaml)" ||
  fail "priorityClass.create doesn't make a PriorityClass"
[ "$(split --set priorityClass.create=true | grep -c 'priorityClassName: acme$')" = 2 ] || fail "priorityClass.create doesn't reach both the collector and the gatekeeper"
pcn=$(split --set priorityClass.create=true --set priorityClassName=acme-critical)
[ "$(grep -c 'priorityClassName: acme-critical$' <<<"$pcn")" = 2 ] || fail "priorityClassName doesn't reach both pods"
grep -q 'priorityClassName: acme$' <<<"$pcn" && fail "priorityClassName didn't take the place of the chart's own class"
render --set priorityClass.create=true --set priorityClass.value=2000000000 >/dev/null 2>&1 && fail "priorityClass.value took a system value"
render --set priorityClass.create=true --set priorityClass.preemptionPolicy=Always >/dev/null 2>&1 && fail "priorityClass.preemptionPolicy took something other than PreemptLowerPriority or Never"
render --set priorityClass=null --set priorityClassName=null >/dev/null || fail "the chart doesn't render without the priority values, as after helm upgrade --reuse-values"

echo "agent chart: needs a destination, reads only, none on Secrets, digest pinned, egress limited, buffer volume fits, split topology off by default, no PriorityClass unless asked"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
