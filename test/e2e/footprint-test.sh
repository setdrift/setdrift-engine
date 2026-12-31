#!/usr/bin/env bash
# measures SetDrift's footprint on a one-node kind cluster, for free, and checks footprint.json: the Guarded install (topology=split), a collector
# and a gatekeeper from the released images by digest, against a stand-in ingest, with metrics-server as the usage fallback; usage and peaks come from the kubelet's cAdvisor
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
# set once kind create makes the cluster, so the cleanup deletes only a cluster this test made, never one FOOTPRINT_TEST_CLUSTER names that was there
created=0
ns=setdrift
ins=setdrift-ingest
release=acme
img=setdrift-footprint-e2e
# the released images by digest: v0.7.0's agent, as docs/agent/install.md pins it, and the gatekeeper the chart pins
agent_image=ghcr.io/setdrift/agent@sha256:83fa5c109d0aaa0726c9496dc1434084513005e5ef028a12957fe1904b719ba4
metrics_version=v0.8.0
metrics_sha256=ff64d1a13b9ac3b0635f0dd985815fb44c23eed4706c04e5db1daadf6bc0a83b
export FOOTPRINT_INTERVAL=${FOOTPRINT_INTERVAL:-15}
minutes=${FOOTPRINT_TEST_MINUTES:-4}
# the kind node's cap, its reservation the same, so it can't starve a shared host's other jobs; FOOTPRINT_NODE_CPUS and FOOTPRINT_NODE_MEMORY change it
node_cpus=${FOOTPRINT_NODE_CPUS:-3}
node_memory=${FOOTPRINT_NODE_MEMORY:-4g}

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
  if [ "${E2E_KEEP:-}" = 1 ] && [ "$created" = 1 ]; then
    say "kept: KUBECONFIG=$KUBECONFIG, kind delete cluster --name $name removes it"
  else
    [ "$created" != 1 ] || kind delete cluster --name "$name" >/dev/null 2>&1 || true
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
! grep -qxF "$name" <<<"$(kind get clusters 2>/dev/null)" || { say "a kind cluster named $name is already there, this test makes its own"; exit 1; }
kind create cluster --name "$name" ${KIND_NODE_IMAGE:+--image "$KIND_NODE_IMAGE"} >/dev/null 2>&1
created=1
docker update --cpus "$node_cpus" --memory "$node_memory" --memory-swap "$node_memory" --memory-reservation "$node_memory" "$name-control-plane" >/dev/null
until_ok 120 k wait --for=condition=Ready nodes --all --timeout=5s
kind load docker-image --name "$name" "$img/splittest:e2e" >/dev/null 2>&1
pod_cidr=$(k get node "$name-control-plane" -o jsonpath='{.spec.podCIDR}')
k get --raw /openid/v1/jwks >"$work/keys.json"

say "installing metrics-server $metrics_version, kind's kubelets serve self-signed certificates"
awk '{print} /- --metric-resolution=/ {sub(/-.*/, "- --kubelet-insecure-tls"); print}' "$mf" | k apply -f - >/dev/null
# every pod the test runs requests what it's limited to, so nothing of the test's own competes for the node
k -n kube-system set resources deploy/metrics-server --requests=cpu=100m,memory=200Mi --limits=cpu=100m,memory=200Mi >/dev/null
until_ok 180 k -n kube-system rollout status deploy/metrics-server --timeout=5s

# the shop the agent reads, a few Deployments and ConfigMaps
k create ns shop >/dev/null
for app in web cart checkout; do
  k -n shop create deployment "$app" --image=registry.k8s.io/pause:3.10 --replicas=1 >/dev/null
  k -n shop set resources deploy/"$app" --requests=cpu=5m,memory=8Mi --limits=cpu=5m,memory=8Mi >/dev/null
  k -n shop create configmap "$app" --from-literal=color=teal >/dev/null
done

say "a canary Secret, applied client side so its value is in its last-applied annotation too, is listed as the footprint lists Secrets"
canary=canary-$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')
k create ns canary >/dev/null
k -n canary apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Secret
metadata: {name: acme-canary}
stringData: {token: $canary}
YAML
FOOTPRINT_TRACE=$work/trace.log "$here/footprint.sh" secrets --context "$context" --namespaces canary >"$work/canary.txt"
k -n canary get secrets -v=9 >/dev/null 2>"$work/trace-kubectl.log"
check "the footprint lists the canary by name and type" grep -qx 'canary acme-canary Opaque' "$work/canary.txt"
check "its trace holds the API server's answer, a Table whose row has no object" sh -c "grep -Eq '\"kind\": ?\"Table\"' '$work/trace.log' && grep -q acme-canary '$work/trace.log' && grep -Eq '\"object\": ?null' '$work/trace.log'"
check "and never the canary's value" sh -c "! grep -q '$canary' '$work/trace.log' '$work/canary.txt'"
check "while kubectl get secrets -v=9, which asks for each row's metadata, carries it" grep -q "$canary" "$work/trace-kubectl.log"
k delete ns canary --wait=false >/dev/null
# the traces hold whole answers, so they go as soon as they're checked, see FOOTPRINT_TRACE in footprint.sh
rm -f "$work/trace-kubectl.log" "$work/trace.log"
canary=""

say "footprint: begin, before anything of SetDrift is installed"
"$here/footprint.sh" begin --context "$context" --cluster "$name" --namespaces "$ns" --keep "$e2e_keep" --cloud kind --owner "$$"

say "installing the stand-in ingest"
k create ns $ns >/dev/null
k create ns $ins >/dev/null
# the token goes from the generator into both Secrets, held only in this shell, never read back from the cluster, written to a file, a log or the screen
token=$(head -c 24 /dev/urandom | base64)
printf '%s' "$token" | k -n $ns create secret generic setdrift-agent-enrollment --from-file=token=/dev/stdin >/dev/null
printf '%s' "$token" | k -n $ins create secret generic setdrift-agent-enrollment --from-file=token=/dev/stdin >/dev/null
token=""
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
          resources:
            requests: {cpu: 100m, memory: 64Mi}
            limits: {cpu: 100m, memory: 64Mi}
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

# the role syncer (#524) needs an agent image newer than v0.7.0, so it's off here, as in accesspolicies.sh, until a released image has it;
# its objects are allowed by name in footprint-budget.yaml either way
say "installing the chart from this checkout, topology split, the released images by digest"
helm --kube-context "$context" upgrade --install $release "$root/charts/setdrift-agent" -n $ns \
  --set image.repository="${agent_image%@*}" --set image.digest="${agent_image#*@}" \
  --set topology=split --set clusterName=acme --set destination.type=ingest --set ingest.url=https://ingest.$ins.svc:8443 \
  --set-file ingest.caBundle="$work/ca.pem" --set capture.settle=10s --set capture.interval=2m \
  --set buffer.persistence.enabled=true --set "networkPolicy.destination.cidrs={$pod_cidr}" \
  --set rbac.syncRoles=false \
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

say "uninstalling, checking what the uninstall left in its namespace, then deleting the namespaces, as a user would"
helm --kube-context "$context" uninstall $release -n $ns --wait >/dev/null
"$here/footprint.sh" leftovers --stage namespace --keep "$e2e_keep" --namespaces "$ns"
k delete namespace $ns $ins --timeout 180s >/dev/null
"$here/footprint.sh" leftovers --stage cluster --keep "$e2e_keep" --namespaces "$ns"

say "footprint: end"
footprint_rc=0
"$here/footprint.sh" end --keep "$e2e_keep" || footprint_rc=$?

check "the footprint is within its budget" test "$footprint_rc" = 0
check "footprint.json names the cloud and both inventories" fj '.cloud == "kind" and (.inventories | index("begin")) and (.inventories | index("after-install"))'
check "it found the collector and the gatekeeper, two pods" fj '.totals.pods == 2 and .totals.containers >= 2'
check "it names the kind of run and the cluster" jq -e --arg name "$name" '.run_kind == "kind-footprint" and .cluster == $name and (.cluster_uid | length) > 0' "$e2e_keep/footprint.json"
check "it measured from the inventory after install" fj '.measured_at != "begin"'
check "it summed requests and limits" fj '.totals.requests_cpu_m > 0 and .totals.requests_memory_mib > 0 and .totals.limits_memory_mib > 0'
check "it read usage from the kubelet's cAdvisor, not the metrics API's average" fj '.usage.measured and .usage.source == "cadvisor" and .usage.samples >= 3 and .totals.usage_memory_peak_mib > 0'
check "every long-running container has its p50 to max, its memory peak and its limit's percent" fj '.peaks.measured and ([.peaks.containers[] | select(.kind == "long-running")] | length) >= 2 and ([.peaks.containers[] | select(.kind == "long-running") | (.memory_peak_mib > 0 and .memory_mib.p99 > 0 and (.cpu_m | has("p90")))] | all)'
check "no long-running container went unread" fj '[.peaks.unsampled[] | select(endswith("(long-running)"))] | length == 0'
check "the report has the peaks table" grep -q '^### Peaks per container on kind' "$e2e_keep/report.md"
check "it read both images' sizes from the registry" fj '.totals.images == 2 and ([.images[] | select(.readable and .bytes > 1000000)] | length) == 2'
check "it found the agent's ClusterRole, binding and rules" fj '.totals.cluster_roles >= 1 and .totals.bindings >= 1 and .totals.rbac_rules >= 1 and .totals.rbac_resources > 10'
check "it found the NetworkPolicies, ServiceAccounts besides the default one, and the buffer claim" fj '.totals.network_policies >= 2 and .totals.service_accounts >= 1 and .totals.pvcs >= 1 and (.objects.serviceAccounts | map(endswith("/default")) | any | not)'
check "SetDrift's RBAC holds no wildcard and no write" fj '.totals.rbac_wildcards == 0 and .totals.rbac_write_verbs == 0'
check "no NetworkPolicy lets it reach anywhere, and every running pod's egress is limited" fj '.totals.egress_open_peers == 0 and .totals.egress_open_pods == 0'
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
check "both leftovers checks ran after the uninstall and found nothing" fj '.leftovers.checked and ([.leftovers.checks[].stage] == ["namespace", "cluster"]) and .totals.leftovers == 0'
check "begin kept the UIDs of what the cluster had before the install, its node among them" sh -c "test \$(wc -l <'$e2e_keep/footprint/baseline-uids.txt') -gt 100 && grep -qx \"\$(kubectl --context kind-$name get node $name-control-plane -o jsonpath='{.metadata.uid}')\" '$e2e_keep/footprint/baseline-uids.txt'"
check "no proxy socket folder was left in /tmp" sh -c "while read -r d; do test ! -e \"\$d\" || exit 1; done <'$e2e_keep/footprint/proxy-dirs.txt'"
check "no binding to an aggregated or missing role" fj '.totals.rbac_unresolved == 0 and .totals.rbac_aggregated == 0'
check "no CronJob kept more than its history limits" fj '(.cronjob_history.over_limits | length) == 0'
check "the sampler stopped" sh -c "! kill -0 \$(cat '$e2e_keep/footprint/sampler.pid') 2>/dev/null"
check "and nothing of its process group is left" sh -c "! pgrep -g \$(cat '$e2e_keep/footprint/sampler.pid') >/dev/null"

say "$checks_ok passed, $checks_failed failed, footprint.json in $e2e_keep"
[ "$checks_failed" = 0 ]
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
