#!/usr/bin/env bash
# checks the chart's tokens and exec admission policies against a real API server on a one-node kind cluster, for free
# a user with the RBAC for each path tries to get the agent's credential (a TokenRequest, a legacy token Secret, a Pod, a Deployment
# and a change to the chart's Deployment) and to exec, attach, port-forward and debug in each SetDrift pod; each is refused by the policy, not by RBAC,
# the same user does each to a pod of their own, and a break-glass member execs once
# then the chart's lifecycle with the policies on: the pods start and restart, scale to zero and back, upgrade, rollback and uninstall
#
#   accesspolicies.sh                                   create, check, delete
#   ACCESS_KUBECONFIG=/path/to/kubeconfig accesspolicies.sh   check a kind cluster you made, and leave it
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
e2e_bound_clis 180
root=$(cd "$here/../.." && pwd)
chart=$root/charts/setdrift-agent
name=sd-access-$(date -u +%m%d%H%M%S)
ns=setdrift
# a released agent image, so the check runs before this version's image is published
tag=v0.7.0

# cleanup deletes the cluster and the run's folder however the run ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  if [ -z "${ACCESS_KUBECONFIG:-}" ]; then
    kind delete cluster --name "$name" >/dev/null 2>&1 || true
  fi
  rm -rf "$work"
  exit "$rc"
}
e2e_traps cleanup
work=$(mktemp -d)
if [ -n "${ACCESS_KUBECONFIG:-}" ]; then
  export KUBECONFIG=$ACCESS_KUBECONFIG
else
  export KUBECONFIG=$work/kubeconfig
  kind create cluster --name "$name" --wait 120s
fi

fails=0
pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

# refused <policy> <case> <command...> passes when the command fails and the API server names the policy
refused() {
  local policy=$1 what=$2 out
  shift 2
  if out=$("$@" 2>&1); then
    fail "$what: allowed"
  elif grep -q "ValidatingAdmissionPolicy '$policy'" <<<"$out"; then
    pass "$what: refused by $policy"
  else
    fail "$what: refused, but not by $policy: $(head -c 300 <<<"$out")"
  fi
}
# allowed <case> <command...> passes when the command succeeds
allowed() {
  local what=$1 out
  shift
  if out=$("$@" 2>&1); then pass "$what"; else fail "$what: $(head -c 300 <<<"$out")"; fi
}

# reached <case> <command...> passes when the API server lets the command through to the container, whatever the command itself returns
reached() {
  local what=$1 out
  shift
  out=$("$@" 2>&1) || true
  if grep -qi "forbidden" <<<"$out"; then fail "$what: $(head -c 300 <<<"$out")"; else pass "$what"; fi
}

install() {
  helm "$1" setdrift-agent "$chart" -n "$ns" --set destination.type=dir --set clusterName=acme --set image.tag="$tag" \
    --set rbac.renderedGroupsOnly=true "${@:2}" >/dev/null
}

kubectl create namespace "$ns" >/dev/null
# the agent and the gatekeeper's names, with request = limit on each so the run takes a fixed share of the node
install install --set resources.requests.cpu=300m --set resources.requests.memory=960Mi --wait --timeout 170s
for p in setdrift-agent-tokens setdrift-agent-exec; do
  kubectl get validatingadmissionpolicy "$p" >/dev/null && kubectl get validatingadmissionpolicybinding "$p" >/dev/null || fail "$p missing"
done

# the kubelet's own token path: a pod made after the policy is live starts and gets its token
kubectl -n "$ns" delete pod -l app.kubernetes.io/name=setdrift-agent --wait=true >/dev/null
allowed "the agent's pod restarts under the policies" kubectl -n "$ns" rollout status deploy/setdrift-agent --timeout=120s

# the user mallory has the RBAC for every path, in the release's namespace
kubectl apply -f - >/dev/null <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: mallory, namespace: $ns}
rules:
  - apiGroups: [""]
    resources: [serviceaccounts/token, secrets, pods, pods/exec, pods/attach, pods/portforward, pods/ephemeralcontainers]
    verbs: [create, get, list, update, patch]
  - apiGroups: [apps]
    resources: [deployments, replicasets]
    verbs: [create, get, list, update, patch]
  - apiGroups: [batch]
    resources: [jobs, cronjobs]
    verbs: [create]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: mallory, namespace: $ns}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: mallory}
subjects:
  - {apiGroup: rbac.authorization.k8s.io, kind: User, name: mallory}
  - {apiGroup: rbac.authorization.k8s.io, kind: User, name: oncall}
EOF
m=(kubectl --as=mallory -n "$ns")

# G20, every API path to the agent's credential
refused setdrift-agent-tokens "TokenRequest" "${m[@]}" create token setdrift-agent
refused setdrift-agent-tokens "legacy token Secret" "${m[@]}" create -f - <<<'{"apiVersion":"v1","kind":"Secret","metadata":{"name":"steal","annotations":{"kubernetes.io/service-account.name":"setdrift-agent"}},"type":"kubernetes.io/service-account-token"}'
refused setdrift-agent-tokens "Pod as the agent" "${m[@]}" run steal --image=busybox:1.36 --overrides='{"spec":{"serviceAccountName":"setdrift-agent"}}' -- sleep 3600
refused setdrift-agent-tokens "Pod by the deprecated serviceAccount field" "${m[@]}" run steal --image=busybox:1.36 --overrides='{"spec":{"serviceAccount":"setdrift-agent"}}' -- sleep 3600
refused setdrift-agent-tokens "Pod with the agent image and another command" "${m[@]}" run steal --image="ghcr.io/setdrift/agent:$tag" --command --overrides='{"spec":{"serviceAccountName":"setdrift-agent"}}' -- sh
refused setdrift-agent-tokens "Deployment as the agent" "${m[@]}" create -f - <<<'{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"steal"},"spec":{"selector":{"matchLabels":{"app":"steal"}},"template":{"metadata":{"labels":{"app":"steal"}},"spec":{"serviceAccountName":"setdrift-agent","containers":[{"name":"c","image":"busybox:1.36"}]}}}}'
refused setdrift-agent-tokens "Deployment with the agent image under another name" "${m[@]}" create -f - <<<"{\"apiVersion\":\"apps/v1\",\"kind\":\"Deployment\",\"metadata\":{\"name\":\"steal\"},\"spec\":{\"selector\":{\"matchLabels\":{\"app\":\"steal\"}},\"template\":{\"metadata\":{\"labels\":{\"app\":\"steal\"}},\"spec\":{\"serviceAccountName\":\"setdrift-agent\",\"containers\":[{\"name\":\"c\",\"image\":\"ghcr.io/setdrift/agent:$tag\"}]}}}}"
refused setdrift-agent-tokens "Job as the agent" "${m[@]}" create -f - <<<'{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"steal"},"spec":{"template":{"spec":{"restartPolicy":"Never","serviceAccountName":"setdrift-agent","containers":[{"name":"c","image":"busybox:1.36"}]}}}}'
refused setdrift-agent-tokens "the chart's Deployment moved to another image" "${m[@]}" set image deploy/setdrift-agent agent=busybox:1.36
refused setdrift-agent-tokens "a sidecar in the chart's Deployment" "${m[@]}" patch deploy/setdrift-agent --type=json -p='[{"op":"add","path":"/spec/template/spec/containers/-","value":{"name":"c","image":"busybox:1.36"}}]'

# G21, on each SetDrift pod: the agent's here, and the collector's and the gatekeeper's after the split upgrade below
exec_cases() {
  local pod=$1
  refused setdrift-agent-exec "exec in $pod" "${m[@]}" exec "$pod" -- true
  refused setdrift-agent-exec "attach to $pod" "${m[@]}" attach "$pod"
  refused setdrift-agent-exec "port-forward to $pod" "${m[@]}" port-forward "$pod" 19999:9090
  refused setdrift-agent-exec "debug container in $pod" "${m[@]}" debug "$pod" --image=busybox:1.36 -- true
}
agent=$(kubectl -n "$ns" get pod -l app.kubernetes.io/name=setdrift-agent -o jsonpath='{.items[0].metadata.name}')
exec_cases "$agent"
# a copy of the agent's pod with a debug container runs as its ServiceAccount, so the tokens policy refuses it
refused setdrift-agent-tokens "debug copy of $agent" "${m[@]}" debug "$agent" --image=busybox:1.36 --copy-to=steal-copy --container=c -- true

# the same user does each to a pod of their own, so the refusals above are the policies', not RBAC's
allowed "mallory runs her own pod" "${m[@]}" run own --image=busybox:1.36 -- sleep 3600
allowed "her pod is ready" "${m[@]}" wait --for=condition=Ready pod/own --timeout=90s
allowed "mallory execs in her own pod" "${m[@]}" exec own -- true
allowed "mallory gets a token for her own ServiceAccount" "${m[@]}" create token default

# break-glass: a member of setdrift:break-glass, by impersonation, which the audit log records
# the agent's image has no true, so the exec reaches the container and fails there, past admission
reached "break-glass exec in $agent" kubectl --as=oncall --as-group=setdrift:break-glass -n "$ns" exec "$agent" -- true
refused setdrift-agent-exec "the same user without the group" kubectl --as=oncall -n "$ns" exec "$agent" -- true

# the lifecycle: scale to zero and back, upgrade, rollback, the guarded install's two pods, uninstall
allowed "scale to zero" kubectl -n "$ns" scale deploy/setdrift-agent --replicas=0
allowed "scale back" kubectl -n "$ns" scale deploy/setdrift-agent --replicas=1
allowed "the agent is back" kubectl -n "$ns" rollout status deploy/setdrift-agent --timeout=120s
allowed "rollout restart" kubectl -n "$ns" rollout restart deploy/setdrift-agent
allowed "restarted" kubectl -n "$ns" rollout status deploy/setdrift-agent --timeout=120s
allowed "upgrade" install upgrade --reuse-values --set capture.interval=2h --wait --timeout 170s
# a new image.repository reaches the tokens policy in the same upgrade as the Deployment, which helm applies first,
# so the first upgrade can be refused; the policy names the new repository a moment later and the same upgrade again passes, as docs/agent/upgrade.md says
mirror() { install upgrade --reuse-values --set image.repository=docker.io/setdrift/agent-mirror --set image.tag="$tag"; }
mirror >/dev/null 2>&1 || { sleep 5; true; }
allowed "upgrade to another repository, a mirror, run again" mirror
allowed "rollback" helm rollback setdrift-agent 2 -n "$ns" --wait --timeout 170s
allowed "the agent runs after rollback" kubectl -n "$ns" rollout status deploy/setdrift-agent --timeout=120s

# the guarded install's collector and gatekeeper; the gatekeeper waits for ingest, so the check is that both pods start, not that they're ready
kubectl get --raw /openid/v1/jwks >"$work/keys.json"
allowed "upgrade to the guarded install" install upgrade --reset-values --set topology=split --set destination.type=ingest \
  --set ingest.url=https://ingest.acme.example --set-file gatekeeper.serviceAccountKeys="$work/keys.json" \
  --set networkPolicy.apiServer.cidrs='{10.96.0.1/32}'
allowed "the gatekeeper's pod is made" kubectl -n "$ns" wait --for=condition=PodScheduled pod -l app.kubernetes.io/name=setdrift-gatekeeper --timeout=120s
allowed "the collector's pod is made" kubectl -n "$ns" wait --for=condition=PodScheduled pod -l app.kubernetes.io/name=setdrift-agent --timeout=120s
for pod in $(kubectl -n "$ns" get pod -l 'app.kubernetes.io/name in (setdrift-agent,setdrift-gatekeeper)' -o jsonpath='{.items[*].metadata.name}'); do
  kubectl -n "$ns" wait --for=jsonpath='{.status.phase}'=Running "pod/$pod" --timeout=120s >/dev/null || true
  exec_cases "$pod"
done

allowed "uninstall" helm uninstall setdrift-agent -n "$ns" --wait --timeout 170s
left=$(kubectl get validatingadmissionpolicy,validatingadmissionpolicybinding -o name | grep -c setdrift-agent || true)
[ "$left" = 0 ] && pass "uninstall leaves no policy" || fail "uninstall left $left policies"

echo "accesspolicies: $fails failed"
[ "$fails" = 0 ]
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
