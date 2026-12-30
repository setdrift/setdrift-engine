#!/usr/bin/env bash
# measures SetDrift's footprint on a one-node kind cluster, for free, and checks footprint.json: the Guarded install (topology=split), a collector
# and a gatekeeper from the released images by digest, against a stand-in ingest, with metrics-server so usage is sampled
# the footprint begins before the install, as in a cloud run, and the agent snapshots a small shop namespace that changes every 30 seconds
#
#   test/e2e/footprint-test.sh            create, measure, check, delete
#   E2E_KEEP=1 test/e2e/footprint-test.sh   leave the cluster for a look, kind delete cluster --name <name> removes it
#
# FOOTPRINT_TEST_MINUTES sets how long usage is sampled after the first snapshot (4), FOOTPRINT_INTERVAL the time between samples (15 here)
# the run folder, with footprint.json and report.md, is ~/.cache/setdrift-e2e/kind-footprint-<time>
# needs docker, kind, kubectl, helm and jq; it touches no cluster but the one it makes, and reads registries only for image manifests
# shellcheck disable=SC2016 # the jq programs keep their own $ variables in single quotes
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
# FOOTPRINT_TEST_CLUSTER names the kind cluster, sd-footprint-<time> by default
name=${FOOTPRINT_TEST_CLUSTER:-sd-footprint-$run}
context=kind-$name
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig
ns=setdrift
ins=setdrift-ingest
release=acme
img=setdrift-footprint-e2e
# the images the cloud split runs install, by digest: the agent from split-steps.sh, the gatekeeper the chart pins
agent_image=ghcr.io/setdrift/agent@sha256:f0fa00fe8057c220b206423cf829e30d2ecbcc6d609977c51329a29e8c114e3a
metrics_version=v0.8.0
metrics_sha256=ff64d1a13b9ac3b0635f0dd985815fb44c23eed4706c04e5db1daadf6bc0a83b
export FOOTPRINT_INTERVAL=${FOOTPRINT_INTERVAL:-15}
minutes=${FOOTPRINT_TEST_MINUTES:-4}

say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
checks_ok=0
checks_failed=0
check() {
  local what=$1
  shift
  if "$@" >/dev/null 2>&1; then
    checks_ok=$((checks_ok + 1))
    say "PASS  $what"
  else
    checks_failed=$((checks_failed + 1))
    say "FAIL  $what"
  fi
}
until_ok() {
  local left=$1
  shift
  until "$@" >/dev/null 2>&1; do
    left=$((left - 2))
    [ "$left" -gt 0 ] || return 1
    sleep 2
  done
}
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  # stopping a sampler still running, its stop file is in the run folder
  [[ -z ${e2e_keep:-} ]] || touch "$e2e_keep/footprint/stop" 2>/dev/null || true
  if [ "${E2E_KEEP:-}" = 1 ]; then
    say "kept: KUBECONFIG=$KUBECONFIG, kind delete cluster --name $name removes it"
  else
    kind delete cluster --name "$name" >/dev/null 2>&1 || true
    rm -rf "$work"
  fi
  exit "$rc"
}
trap cleanup EXIT

k() { kubectl --context "$context" "$@"; }
state() { k get --raw "/api/v1/namespaces/$ins/services/http:ingest:8081/proxy/state" | jq -r "$1"; }
more_snapshots() { [ "$(state '.snapshots | length')" -gt "$1" ]; }
fj() { jq -e "$1" "$e2e_keep/footprint.json"; }

for tool in docker kind kubectl helm jq; do
  command -v "$tool" >/dev/null || { say "install docker, kind, kubectl, helm and jq"; exit 1; }
done
e2e_keep_dir kind-footprint
say "run $run, its folder is $e2e_keep"

# the metrics-server manifest, cached with the other pinned inputs and checked against its digest
mf=$e2e_inputs/metrics-server-$metrics_version.yaml
mkdir -p "$e2e_inputs"
[[ -s $mf ]] || e2e_fetch_url "https://github.com/kubernetes-sigs/metrics-server/releases/download/$metrics_version/components.yaml" "metrics-server-$metrics_version.yaml"
[[ $(shasum -a 256 "$mf" | awk '{print $1}') == "$metrics_sha256" ]] || { say "$mf doesn't match its pinned digest"; exit 1; }

arch=$(docker version -f '{{.Server.Arch}}')
say "building the stand-in ingest for linux/$arch, not part of the footprint"
mkdir -p "$work/splittest"
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -o "$work/splittest/splittest" ./test/e2e/split/splittest)
printf 'FROM gcr.io/distroless/static-debian12:nonroot\nCOPY splittest /splittest\nENTRYPOINT ["/splittest"]\n' >"$work/splittest/Dockerfile"
docker build -q --platform "linux/$arch" -t "$img/splittest:e2e" "$work/splittest" >/dev/null

say "creating kind cluster $name, its own CNI enforces NetworkPolicy"
kind create cluster --name "$name" ${KIND_NODE_IMAGE:+--image "$KIND_NODE_IMAGE"} >/dev/null 2>&1
until_ok 120 k wait --for=condition=Ready nodes --all --timeout=5s
kind load docker-image --name "$name" "$img/splittest:e2e" >/dev/null 2>&1
pod_cidr=$(k get node "$name-control-plane" -o jsonpath='{.spec.podCIDR}')
k get --raw /openid/v1/jwks >"$work/keys.json"

say "installing metrics-server $metrics_version, kind's kubelets serve self-signed certificates"
awk '{print} /- --metric-resolution=/ {sub(/-.*/, "- --kubelet-insecure-tls"); print}' "$mf" | k apply -f - >/dev/null
until_ok 180 k -n kube-system rollout status deploy/metrics-server --timeout=5s

# the shop the agent reads, a few Deployments and ConfigMaps
k create ns shop >/dev/null
for app in web cart checkout; do
  k -n shop create deployment "$app" --image=registry.k8s.io/pause:3.10 --replicas=1 >/dev/null
  k -n shop create configmap "$app" --from-literal=color=teal >/dev/null
done

say "footprint: begin, before anything of SetDrift is installed"
"$here/footprint.sh" begin --context "$context" --cluster "$name" --namespaces "$ns" --keep "$e2e_keep" --cloud kind

say "installing the stand-in ingest"
k create ns $ns >/dev/null
k create ns $ins >/dev/null
# the token goes from the generator straight into both Secrets, never to a file, a log or the screen
head -c 24 /dev/urandom | base64 | k -n $ns create secret generic setdrift-agent-enrollment --from-file=token=/dev/stdin >/dev/null
k -n $ns get secret setdrift-agent-enrollment -o json | jq 'del(.metadata.namespace,.metadata.uid,.metadata.resourceVersion,.metadata.creationTimestamp)' |
  k -n $ins create -f - >/dev/null
k -n $ins apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: ingest}
spec:
  selector: {matchLabels: {app: ingest}}
  template:
    metadata: {labels: {app: ingest}}
    spec:
      containers:
        - name: ingest
          image: $img/splittest:e2e
          imagePullPolicy: Never
          args: [ingest]
          env:
            - {name: INGEST_HOSTS, value: "ingest.$ins.svc"}
            - name: ENROLLMENT_TOKEN
              valueFrom: {secretKeyRef: {name: setdrift-agent-enrollment, key: token}}
---
apiVersion: v1
kind: Service
metadata: {name: ingest}
spec:
  selector: {app: ingest}
  ports:
    - {name: tls, port: 8443}
    - {name: http, port: 8081}
YAML
until_ok 180 k -n $ins rollout status deploy/ingest --timeout=5s
until_ok 60 k get --raw "/api/v1/namespaces/$ins/services/http:ingest:8081/proxy/ca"
k get --raw "/api/v1/namespaces/$ins/services/http:ingest:8081/proxy/ca" >"$work/ca.pem"

say "installing the chart from this checkout, topology split, the released images by digest"
helm --kube-context "$context" upgrade --install $release "$root/charts/setdrift-agent" -n $ns \
  --set image.repository="${agent_image%@*}" --set image.digest="${agent_image#*@}" \
  --set topology=split --set clusterName=acme --set destination.type=ingest --set ingest.url=https://ingest.$ins.svc:8443 \
  --set-file ingest.caBundle="$work/ca.pem" --set capture.settle=10s --set capture.interval=2m \
  --set buffer.persistence.enabled=true --set "networkPolicy.destination.cidrs={$pod_cidr}" \
  --set-file gatekeeper.serviceAccountKeys="$work/keys.json" --wait --timeout 5m >/dev/null
"$here/footprint.sh" mark after-install --keep "$e2e_keep"
check "ingest has a snapshot" until_ok 240 more_snapshots 0

say "sampling for $minutes minutes, with a change in the shop every 30 seconds"
end=$(($(date +%s) + minutes * 60))
i=0
while (($(date +%s) < end)); do
  i=$((i + 1))
  k -n shop create configmap "change-$i" --from-literal=n="$i" >/dev/null
  sleep 30
done
check "a change brought more snapshots" more_snapshots 1

say "uninstalling, then deleting the namespaces, as a user would"
helm --kube-context "$context" uninstall $release -n $ns --wait >/dev/null
k delete namespace $ns $ins --timeout 180s >/dev/null
"$here/footprint.sh" leftovers --keep "$e2e_keep" --namespaces "$ns"

say "footprint: end"
footprint_rc=0
"$here/footprint.sh" end --keep "$e2e_keep" || footprint_rc=$?

check "the footprint is within its budget" test "$footprint_rc" = 0
check "footprint.json names the cloud and both inventories" fj '.cloud == "kind" and (.inventories | index("begin")) and (.inventories | index("after-install"))'
check "it found the collector and the gatekeeper, two pods" fj '.totals.pods == 2 and .totals.containers >= 2'
check "it names the kind of run and the cluster" fj '.run_kind == "kind-footprint" and (.cluster | startswith("sd-footprint-")) and (.cluster_uid | length) > 0'
check "it measured from the inventory after install" fj '.measured_at != "begin"'
check "it summed requests and limits" fj '.totals.requests_cpu_m > 0 and .totals.requests_memory_mib > 0 and .totals.limits_memory_mib > 0'
check "it sampled usage through metrics-server" fj '.usage.measured and .usage.samples >= 3 and .totals.usage_memory_peak_mib > 0'
check "it read both images' sizes from the registry" fj '.totals.images == 2 and ([.images[] | select(.readable and .bytes > 1000000)] | length) == 2'
check "it found the agent's ClusterRole, binding and rules" fj '.totals.cluster_roles >= 1 and .totals.bindings >= 1 and .totals.rbac_rules >= 1 and .totals.rbac_resources > 10'
check "it found the NetworkPolicies, ServiceAccounts besides the default one, and the buffer claim" fj '.totals.network_policies >= 2 and .totals.service_accounts >= 1 and .totals.pvcs >= 1 and (.objects.serviceAccounts | map(endswith("/default")) | any | not)'
check "SetDrift's RBAC holds no wildcard and no write" fj '.totals.rbac_wildcards == 0 and .totals.rbac_write_verbs == 0'
check "no NetworkPolicy lets it reach anywhere" fj '.totals.egress_open_peers == 0'
check "no container was OOMKilled" fj '.totals.oom_killed == 0'
check "each container's request, limit and use is its own total" fj '.totals["container.agent.requests_memory_mib"] > 0 and .totals["container.gatekeeper.usage_memory_p50_mib"] > 0'
check "the watches ran, a record of each SetDrift pod" test -s "$e2e_keep/footprint/pods.jsonl"
check "Secrets are counted by name only, never a value" fj '.totals.secrets >= 1 and (.objects.secrets | keys) == ["count", "names", "types"]'
check "it found where SetDrift sends data" fj '[.egress.config[] | select(startswith("ingest-url="))] | length >= 1'
check "SetDrift made no cloud resources" fj '.totals.cloud_resources == 0 and (.cloud_resources.disks | length) == 0'
check "it says the kube API load isn't measured yet" fj '.kube_api.measured == false'
check "the stand-in ingest isn't counted" fj '[.workloads.pods[] | select(.namespace == "setdrift-ingest")] | length == 0'
check "report.md has the table" grep -q '^| Pods | 2 |' "$e2e_keep/report.md"
check "footprint-diff.json was written" jq -e 'has("previous") and has("changes")' "$e2e_keep/footprint-diff.json"
check "the leftovers check ran after the uninstall and found nothing" fj '.leftovers.checked and .totals.leftovers == 0'
check "no CronJob kept more than its history limits" fj '(.cronjob_history.over_limits | length) == 0'
check "the sampler stopped" sh -c "! kill -0 \$(cat '$e2e_keep/footprint/sampler.pid') 2>/dev/null"

say "$checks_ok passed, $checks_failed failed, footprint.json in $e2e_keep"
[ "$checks_failed" = 0 ]
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
