#!/usr/bin/env bash
# runs the agent's role syncer and its admission policy against a real API server on a one-node kind cluster, for free
# it builds the agent image from this checkout, installs the chart with the role syncer, then the Go test TestRoleSyncKind checks each layer,
# and this script checks the parts only the cluster runs: the install's own run and the hourly schedule, the CronJob's own run, the agent's findings,
# a CRD that needs an opt-in and the opt-in, helm upgrade leaving the role alone,
# the switch to rbac.syncRoles=false, a downgrade and a rollback to the v0.6.1 chart and back with a CRD in a group only this chart never reads and with an aggregated API's group in rbac.extraApiGroups, the agent's read-only check,
# the syncer's Jobs and pods staying bounded over many runs, and uninstall leaving nothing labeled as SetDrift
#
#   rolesync.sh             create, check, delete
#   ROLESYNC_NODE=kindest/node:v1.35.1 rolesync.sh   on another Kubernetes version
#   ROLESYNC_RELEASE=<name> rolesync.sh               under another release name, up to Helm's 53 characters
#   ROLESYNC_CLUSTER=<name> rolesync.sh               with another kind cluster name
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# every kubectl and helm call gets a deadline, see e2e_bound_clis
e2e_bound_clis 120
root=$(cd "$here/../.." && pwd)
name=${ROLESYNC_CLUSTER:-sd-rolesync-$(date -u +%m%d%H%M%S)}
release=${ROLESYNC_RELEASE:-setdrift-agent}
# the CronJob's name, from the release's, or for one past 46 characters its first 37 and 8 hex digits of its SHA-256, as the chart names it
if [ ${#release} -gt 46 ]; then
  base=${release:0:37}
  cronjob=${base%-}-$(printf %s "$release" | shasum -a 256 | cut -c1-8)-roles
else
  cronjob=$release-roles
fi
ns=setdrift
arch=$(docker info --format '{{.Architecture}}' | sed 's/aarch64/arm64/; s/x86_64/amd64/')
image=setdrift.local/agent:rolesync

# cleanup deletes the cluster and the run's folder however the run ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  kind delete cluster --name "$name" >/dev/null 2>&1 || true
  [ -z "${work:-}" ] || rm -rf "$work"
  exit "$rc"
}
e2e_traps cleanup
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig

fail() {
  echo "rolesync: $*" >&2
  exit 1
}

say "building the agent image for linux/$arch"
mkdir -p "$work/ctx/linux/$arch"
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -o "$work/ctx/linux/$arch/setdrift-agent" ./cmd/agent)
cp "$root/LICENSE" "$root/NOTICE" "$root/THIRD_PARTY_NOTICES" "$work/ctx/"
docker build -q --platform "linux/$arch" --build-arg "TARGETPLATFORM=linux/$arch" -f "$root/deploy/agent/Dockerfile" -t "$image" "$work/ctx" >/dev/null

say "creating kind cluster $name"
e2e_kind_create --name "$name" --wait 120s ${ROLESYNC_NODE:+--image "$ROLESYNC_NODE"}
kind load docker-image "$image" --name "$name" >/dev/null
kubectl create namespace $ns

# install runs helm upgrade --install from this checkout's chart, writing snapshots in the pod, with a short settle so the agent's finding shows soon
install() {
  helm upgrade --install $release "$root/charts/setdrift-agent" -n $ns -f "$e2e_capped_values" --wait --timeout 3m \
    --set destination.type=dir --set image.repository=setdrift.local/agent --set image.tag=rolesync --set image.pullPolicy=Never \
    --set capture.settle=5s "$@"
}
install

say "the install's own run wrote $release-crds, and the CronJob runs hourly 5 minutes before the agent's timer snapshot"
kubectl get clusterrole $release-crds >/dev/null || fail "the install's hook Job didn't make $release-crds"
uid=$(kubectl get namespace kube-system -o jsonpath='{.metadata.uid}')
# the agent's IdentityOffset: the first 8 hex digits of the UID's SHA-256, modulo an hour's seconds, and 5 minutes before it
offset=$(( 16#$(printf '%s' "$uid" | shasum -a 256 | cut -c1-8) % 3600 ))
want="$(( (offset / 60 + 55) % 60 )) * * * *"
got=$(kubectl -n $ns get cronjob $cronjob -o jsonpath='{.spec.schedule}')
[ "$got" = "$want" ] || fail "the CronJob runs at \"$got\", want \"$want\" for the agent's offset of ${offset}s"
[ "$(kubectl -n $ns get deploy $release -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="ROLE_SYNC_MINUTE")].value}')" = "${want%% *}" ] ||
  fail "the agent isn't told the syncer's minute"

say "the CronJob's own run, in the cluster, with its ServiceAccount and NetworkPolicy"
kubectl -n $ns create job --from=cronjob/$cronjob $cronjob-first
kubectl -n $ns wait --for=condition=complete job/$cronjob-first --timeout=120s || { kubectl -n $ns logs job/$cronjob-first || true; fail "the role syncer's Job didn't complete"; }
grep -q '"msg":"role synced"' <<<"$(kubectl -n $ns logs job/$cronjob-first)" || fail "the role syncer's Job didn't sync"
kubectl get clusterrole $release-crds >/dev/null || fail "the role syncer didn't make $release-crds"

say "TestRoleSyncKind"
# the test runs the syncer itself and checks what's readable before and after, so the CronJob's hourly run mustn't land in between
kubectl -n $ns patch cronjob $cronjob --type=merge -p '{"spec":{"suspend":true}}' >/dev/null
# the CronJob is resumed once the test passes, a failed test ends the run and its cleanup deletes the cluster
(cd "$root" && ROLESYNC_KUBECONFIG=$KUBECONFIG ROLESYNC_RELEASE=$release go test -count=1 -run TestRoleSyncKind -v ./internal/rolesync/)
kubectl -n $ns patch cronjob $cronjob --type=merge -p '{"spec":{"suspend":false}}' >/dev/null

say "the agent's finding while the policy binding is missing"
kubectl delete validatingadmissionpolicybinding $release-rbac
# a ConfigMap change makes the agent take a snapshot after its 5 second settle
kubectl -n $ns create configmap rolesync-poke --from-literal=at="$(date +%s)"
policy_seen=""
for _ in $(seq 1 60); do
  if grep -q 'RBAC_POLICY_MISSING' <<<"$(kubectl -n $ns logs deploy/$release 2>/dev/null)"; then
    policy_seen=1
    break
  fi
  sleep 2
done
[ -n "$policy_seen" ] || { kubectl -n $ns logs deploy/$release | tail -20; fail "the agent raised no RBAC_POLICY_MISSING finding"; }
kubectl -n $ns create job --from=cronjob/$cronjob $cronjob-refused
kubectl -n $ns wait --for=condition=failed job/$cronjob-refused --timeout=120s || fail "the role syncer's Job didn't fail without the policy binding"
grep -q 'writing nothing' <<<"$(kubectl -n $ns logs job/$cronjob-refused)" || fail "the role syncer's Job failed for another reason"

say "helm upgrade puts the policy back and leaves $release-crds alone"
before=$(kubectl get clusterrole $release-crds -o jsonpath='{.metadata.resourceVersion}')
install --set capture.settle=6s
after=$(kubectl get clusterrole $release-crds -o jsonpath='{.metadata.resourceVersion}')
[ "$before" = "$after" ] || fail "helm upgrade changed $release-crds ($before to $after)"
kubectl get validatingadmissionpolicybinding $release-rbac >/dev/null || fail "helm upgrade didn't put the policy binding back"
grep -qx "$(printf '%s' setdrift-role-syncer)" <<<"$(kubectl get clusterrole $release-crds -o jsonpath='{.metadata.managedFields[*].manager}')" ||
  fail "$release-crds has a field manager besides the role syncer: $(kubectl get clusterrole $release-crds -o jsonpath='{.metadata.managedFields[*].manager}')"

# gone checks the role syncer's objects are all gone, and with them anything they granted: the policy, the CronJob and its ServiceAccount, both its roles and their bindings
# the role it wrote goes by the garbage collector, with the chart's binding that owns it, so that one gets up to 30 seconds
gone() {
  local why=$1 left=""
  for _ in $(seq 1 15); do
    left=""
    kubectl get clusterrole $release-crds >/dev/null 2>&1 && left="$left clusterrole/$release-crds"
    for o in clusterrolebinding/$release-crds clusterrole/$release-roles clusterrolebinding/$release-roles validatingadmissionpolicy/$release-rbac validatingadmissionpolicybinding/$release-rbac; do
      kubectl get "$o" >/dev/null 2>&1 && left="$left $o"
    done
    for o in cronjob/$cronjob serviceaccount/$release-roles; do
      kubectl -n $ns get "$o" >/dev/null 2>&1 && left="$left $o"
    done
    [ -z "$left" ] && return 0
    sleep 2
  done
  fail "$why left$left"
}

# synced runs the CronJob once and checks it wrote its role, owned by the chart's binding
synced() {
  local job=$cronjob-sync-$1
  kubectl -n $ns create job --from=cronjob/$cronjob "$job" >/dev/null
  kubectl -n $ns wait --for=condition=complete "job/$job" --timeout=120s >/dev/null || { kubectl -n $ns logs "job/$job" || true; fail "the role syncer's Job $job didn't complete"; }
  [ "$(kubectl get clusterrole $release-crds -o jsonpath='{.metadata.ownerReferences[0].name}')" = "$release-crds" ] ||
    fail "$release-crds isn't owned by the chart's binding to it"
}

# hooked checks the install, upgrade or rollback's own run wrote the role, owned by the chart's binding, with no manual step
hooked() {
  [ "$(kubectl get clusterrole $release-crds -o jsonpath='{.metadata.ownerReferences[0].name}' 2>/dev/null)" = "$release-crds" ] ||
    fail "$1 didn't write $release-crds, owned by the chart's binding"
}

say "a CRD that names a credential gets an opt-in finding, and rbac.extraApiResources grants it"
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: payments.shop.acme.example.com
spec:
  group: shop.acme.example.com
  scope: Namespaced
  names: {plural: payments, singular: payment, kind: Payment, listKind: PaymentList}
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              properties:
                auth:
                  type: object
                  properties:
                    user: {type: string}
                    password: {type: string}
YAML
kubectl wait --for=condition=established crd/payments.shop.acme.example.com --timeout=60s >/dev/null
synced optin-before
can() { kubectl auth can-i list payments.shop.acme.example.com --as "system:serviceaccount:$ns:$release"; }
[ "$(can || true)" = "no" ] || fail "the syncer granted a CRD that names a credential on its own"
kubectl -n $ns rollout restart deploy/$release >/dev/null
kubectl -n $ns rollout status deploy/$release --timeout=180s >/dev/null
kubectl -n $ns create configmap rolesync-optin --from-literal=at="$(date +%s)" >/dev/null
optin_seen=""
# the new pod's first snapshot comes up to 2 minutes after it starts, once its watches are up
for _ in $(seq 1 120); do
  if grep -q 'shop.acme.example.com/payments' <<<"$(grep 'UNREAD_CRD_NEEDS_OPTIN' <<<"$(kubectl -n $ns logs deploy/$release 2>/dev/null)")"; then
    optin_seen=1
    break
  fi
  sleep 2
done
[ -n "$optin_seen" ] || { kubectl -n $ns logs deploy/$release | tail -20; fail "the agent raised no UNREAD_CRD_NEEDS_OPTIN finding for payments"; }
grep -q 'spec.auth.password' <<<"$(grep 'UNREAD_CRD_NEEDS_OPTIN' <<<"$(kubectl -n $ns logs deploy/$release)")" || fail "the opt-in finding doesn't say which field"
install --set-json 'rbac.extraApiResources=[{"group":"shop.acme.example.com","resource":"payments"}]'
hooked "the upgrade with the opt-in"
[ "$(can || true)" = "yes" ] || fail "rbac.extraApiResources didn't grant payments"
install --set-json 'rbac.extraApiResources=[]'
kubectl delete crd payments.shop.acme.example.com >/dev/null
kubectl -n $ns delete configmap rolesync-optin >/dev/null

say "rbac.syncRoles=false falls back to the install-time lookup, with no manual step, and leaves nothing of the syncer"
install --set rbac.syncRoles=false
gone "rbac.syncRoles=false"
install
hooked "the upgrade back from rbac.syncRoles=false"
synced up

say "a downgrade to the v0.6.1 chart, a rollback, and an upgrade back, each with no manual step, with a CRD in clusterconfig.azure.com"
# v0.6.1 left out only aks.clusterconfig.azure.com, so its role's wildcard rule names this CRD's group, which this chart never reads,
# and Helm applies that role while this chart's policy is still there
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: fluxconfigs.clusterconfig.azure.com
spec:
  group: clusterconfig.azure.com
  scope: Namespaced
  names: {plural: fluxconfigs, singular: fluxconfig, kind: FluxConfig, listKind: FluxConfigList}
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema: {type: object, properties: {spec: {type: object, properties: {url: {type: string}}}}}
YAML
kubectl wait --for=condition=established crd/fluxconfigs.clusterconfig.azure.com --timeout=60s >/dev/null
git -C "$root" archive v0.6.1 charts/setdrift-agent | tar -x -C "$work"
old() {
  helm upgrade $release "$work/charts/setdrift-agent" -n $ns -f "$e2e_capped_values" --timeout 3m \
    --set destination.type=dir --set image.repository=setdrift.local/agent --set image.tag=rolesync --set image.pullPolicy=Never "$@"
}
old || fail "the downgrade to v0.6.1 was refused"
grep -q '"clusterconfig.azure.com"' <<<"$(kubectl get clusterrole $release -o jsonpath='{.rules[1].apiGroups}')" ||
  fail "v0.6.1's role doesn't name clusterconfig.azure.com, so the downgrade didn't test it"
gone "the downgrade to v0.6.1"
helm rollback $release -n $ns --wait --timeout 3m
hooked "helm rollback to this chart"
synced rollback-up
down=$(helm history $release -n $ns -o json | python3 -c 'import json,sys; h=json.load(sys.stdin); print(h[-2]["revision"])')
helm rollback $release "$down" -n $ns --timeout 3m || fail "the rollback to v0.6.1 was refused"
gone "helm rollback to the v0.6.1 chart"
install
hooked "the upgrade back from the v0.6.1 chart"
synced upgrade-up
[ "$(kubectl auth can-i list fluxconfigs.clusterconfig.azure.com --as "system:serviceaccount:$ns:$release" || true)" = "no" ] ||
  fail "the agent reads clusterconfig.azure.com after the upgrade back"
kubectl delete crd fluxconfigs.clusterconfig.azure.com >/dev/null

say "a rollback to the v0.6.1 chart that read an aggregated API's group with rbac.extraApiGroups, refused with the way past, then done that way"
# an APIService that hands its group to a Service, unavailable since nothing serves it, which is all the policy reads
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: apiregistration.k8s.io/v1
kind: APIService
metadata:
  name: v1.usage.acme.example.com
spec:
  group: usage.acme.example.com
  version: v1
  groupPriorityMinimum: 1000
  versionPriority: 15
  insecureSkipTLSVerify: true
  service: {name: usage-api, namespace: default}
YAML
out=$(old --set-json 'rbac.extraApiGroups=["usage.acme.example.com"]' 2>&1) && fail "the downgrade to v0.6.1 with an aggregated API's group in rbac.extraApiGroups wasn't refused"
grep -q 'first run helm upgrade to v0.6.1 with that group taken out of rbac.extraApiGroups' <<<"$out" ||
  fail "the refused downgrade doesn't name the way past: $out"
old --set-json 'rbac.extraApiGroups=null' || fail "the downgrade to v0.6.1 without the aggregated group was refused"
gone "the downgrade to v0.6.1 without the aggregated group"
# the API server's admission plugin drops a deleted policy a few seconds after the object goes, so the second upgrade waits for that
back=""
for _ in $(seq 1 10); do
  old --set-json 'rbac.extraApiGroups=["usage.acme.example.com"]' >/dev/null 2>&1 && { back=yes; break; }
  sleep 3
done
[ -n "$back" ] || fail "v0.6.1 didn't take the aggregated group back once the policy was gone"
grep -q '"usage.acme.example.com"' <<<"$(kubectl get clusterrole $release -o jsonpath='{.rules[1].apiGroups}')" ||
  fail "v0.6.1's role doesn't name usage.acme.example.com after the second upgrade"
install
hooked "the upgrade back from the v0.6.1 chart with the aggregated group"
synced aggregated-up
kubectl delete apiservice v1.usage.acme.example.com >/dev/null

say "the agent refuses to run with more than reads, held through a binding to every authenticated user"
kubectl create clusterrole rolesync-writer --verb=delete --resource=configmaps >/dev/null
kubectl create clusterrolebinding rolesync-writer --clusterrole=rolesync-writer --group=system:authenticated >/dev/null
kubectl -n $ns rollout restart deploy/$release >/dev/null
refused_seen=""
for _ in $(seq 1 60); do
  # every pod's log, the new one stopping beside the old one still running
  if grep -q 'refusing to run' <<<"$(kubectl -n $ns logs -l app.kubernetes.io/name=setdrift-agent,app.kubernetes.io/instance=$release --tail=-1 2>/dev/null)"; then
    refused_seen=1
    break
  fi
  sleep 2
done
kubectl delete clusterrolebinding rolesync-writer >/dev/null
kubectl delete clusterrole rolesync-writer >/dev/null
[ -n "$refused_seen" ] || { kubectl -n $ns logs deploy/$release | tail -20; fail "the agent ran with delete on ConfigMaps"; }
kubectl -n $ns rollout restart deploy/$release >/dev/null
kubectl -n $ns rollout status deploy/$release --timeout=180s >/dev/null || fail "the agent didn't come back once the binding was gone"

say "the role syncer cleans up after itself: after more runs it keeps one that passed and one that failed, with their pods"
# a failing run, while the policy binding is gone, so the failed history has one to keep
kubectl delete validatingadmissionpolicybinding $release-rbac >/dev/null
kubectl -n $ns create job --from=cronjob/$cronjob $cronjob-tidy >/dev/null
kubectl -n $ns wait --for=condition=failed job/$cronjob-tidy --timeout=180s >/dev/null || fail "the role syncer's Job didn't fail without the policy binding"
install
for i in 1 2 3 4 5; do
  synced "tidy-$i"
done
bounded=""
for _ in $(seq 1 45); do
  jobs=$(kubectl -n $ns get jobs -l app.kubernetes.io/name=setdrift-role-syncer -o name | wc -l | tr -d ' ')
  pods=$(kubectl -n $ns get pods -l app.kubernetes.io/name=setdrift-role-syncer -o name | wc -l | tr -d ' ')
  # the failed run's two tries leave a pod each
  if [ "$jobs" -le 2 ] && [ "$pods" -le 3 ]; then
    bounded=1
    break
  fi
  sleep 2
done
[ -n "$bounded" ] || fail "the role syncer left $jobs Jobs and $pods pods after 7 runs, want at most 2 Jobs and 3 pods: $(kubectl -n $ns get jobs -o name | tr '\n' ' ')"
say "the role syncer keeps $jobs Jobs and $pods pods after 7 runs"

say "uninstall removes $release-crds, runs its pre-delete hook, and leaves nothing labeled as SetDrift anywhere in the cluster"
helm uninstall $release -n $ns --wait --timeout 3m
kubectl get clusterrole $release-crds >/dev/null 2>&1 && fail "helm uninstall left $release-crds"
kinds=all,configmaps,serviceaccounts,roles,rolebindings,clusterroles,clusterrolebindings,networkpolicies,persistentvolumeclaims,priorityclasses
kinds=$kinds,validatingadmissionpolicies,validatingadmissionpolicybindings
left=""
for _ in $(seq 1 45); do
  left=$( { kubectl get "$kinds" -A -l app.kubernetes.io/instance=$release -o name
    kubectl get "$kinds" -A -l 'app.kubernetes.io/name in (setdrift-agent,setdrift-role-syncer,setdrift-gatekeeper)' -o name; } 2>/dev/null | sort -u | tr '\n' ' ')
  left="$left$(kubectl -n $ns get jobs,pods -o name 2>/dev/null | tr '\n' ' ')"
  [ -z "${left// /}" ] && break
  sleep 2
done
[ -z "${left// /}" ] || fail "helm uninstall left $left"
e2e_done=1
say "rolesync passed"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
