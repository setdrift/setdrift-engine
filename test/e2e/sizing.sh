#!/usr/bin/env bash
# measures the agent and the gatekeeper on the 10k sizing mix on a one-node kind cluster, under each CPU and memory limit given, for free
#
#   test/e2e/sizing.sh                        create, measure, delete; the table is printed and written with the raw results to SIZING_LOGS
#   SIZING_CONFIGS="none@2Gi 500m@2Gi"        the limits, cpu@memory for the agent (or collector) and the gatekeeper alike, none for no CPU limit;
#                                             cpu@memory@gatekeeper-cpu@gatekeeper-memory sets the gatekeeper's apart. The default sweeps the agent's CPU
#                                             with the gatekeeper at 750m, at 2Gi so the Go soft limit never holds a peak down
#   SIZING_TOPOLOGY=single                    the agent alone, writing to a directory in its pod, instead of the collector and gatekeeper
#   SIZING_RUNS=3                             fresh pods and a fresh snapshot this many times per config
#   SIZING_SET="--set resources.requests.cpu=100m"   more chart settings for every config, like the requests
#   SIZING_SETTLE=300                         seconds to wait after the last run before reading the pods' settled working set, 0 skips it
#   SIZING_NAMESPACES=200                     the mix's size, about 50 objects and 22 Pods a namespace, see sizing/mix.py
#
# each run restarts the pods, so every peak is of one snapshot alone, then reads from the node: the snapshot's capture time (its UUIDv7's time to the
# collector's "snapshot" log), the time to "sent", each container's peak RSS (VmHWM), its cgroup's memory.peak, which the limit is held against,
# and its cgroup's cpu.stat, with nr_throttled and throttled_usec. A sampler reads cpu.stat and the working set once a second, for the
# percentiles of CPU and memory
# it also runs the count command from docs/agent/install.md on the cluster and keeps its answer with each result
# it stays inside hard ceilings: the kind node gets SIZING_NODE_CPUS (2.4, two slots) and SIZING_NODE_MEMORY (8g), every container at most 2Gi, the run SIZING_SECONDS (7200)
# the first OOMKill or snapshot not sent stops the run, nothing is retried with more. Needs docker, kind, kubectl, helm, jq, python3 and go;
# it touches no cluster but the one it makes
# shellcheck disable=SC2016 # the jq programs keep their own $ variables in single quotes
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# every kubectl and helm call gets a deadline, see e2e_bound_clis
e2e_bound_clis 120
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-size-$run
ns=setdrift
ins=setdrift-ingest
release=acme
gk=$release-gatekeeper
img=setdrift-sizing-e2e
# the chart tells which agent and gatekeeper fit by their versions, so the local images are tagged as builds of this appVersion
tag=$(awk '$1 == "appVersion:" {print $2}' "$root/charts/setdrift-agent/Chart.yaml")-e2e
configs=${SIZING_CONFIGS:-none@2Gi@none@2Gi 500m@2Gi@750m@2Gi 750m@2Gi@750m@2Gi 1@2Gi@750m@2Gi 1500m@2Gi@750m@2Gi}
topology=${SIZING_TOPOLOGY:-split}
runs=${SIZING_RUNS:-3}
namespaces=${SIZING_NAMESPACES:-200}

say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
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
  [ -z "${watchdog:-}" ] || { pkill -P "$watchdog" && kill "$watchdog"; } 2>/dev/null || true
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  if [ "${E2E_KEEP:-}" = 1 ]; then
    say "kept: KUBECONFIG=${KUBECONFIG:-}, kind delete cluster --name $name removes it"
  else
    kind delete cluster --name "$name" >/dev/null 2>&1 || true
    [ "${logs:-}" = "${work:-}" ] || rm -rf "$work"
  fi
  exit "$rc"
}
e2e_traps cleanup
work=$(mktemp -d)
logs=${SIZING_LOGS:-$work}
export KUBECONFIG=$work/kubeconfig
(sleep "${SIZING_SECONDS:-7200}" && kill -TERM $$) </dev/null >/dev/null 2>&1 &
watchdog=$!
disown "$watchdog"

k() { kubectl "$@"; }
# pod_of takes a component, setdrift-agent or setdrift-gatekeeper, and gives back its running pod's name
pod_of() {
  k -n $ns get pod -l "app.kubernetes.io/name=$1" -o json |
    jq -r '[.items[] | select(.metadata.deletionTimestamp == null and .status.phase == "Running")][0].metadata.name // empty'
}
# stats takes a component and gives back its container's peaks and cpu.stat from the node, as JSON
stats() {
  local pod id pid
  pod=$(pod_of "$1")
  id=$(k -n $ns get pod "$pod" -o jsonpath='{.status.containerStatuses[0].containerID}')
  pid=$(docker exec "$node" crictl inspect -o go-template --template '{{.info.pid}}' "${id#containerd://}")
  docker exec "$node" sh -c "cg=/sys/fs/cgroup\$(cut -d: -f3 /proc/$pid/cgroup)
    echo hwm \$(awk '/VmHWM/ {print \$2}' /proc/$pid/status) peak \$(cat \$cg/memory.peak) \$(cat \$cg/cpu.stat | tr '\n' ' ')" |
    jq -Rc --arg pod "$pod" '[splits(" +") | select(. != "")] as $w | [range(0; $w | length; 2) | {key: $w[.], value: ($w[. + 1] | tonumber)}] | from_entries
      | {pod: $pod, peakRSSMiB: (.hwm / 1024 | ceil), cgroupPeakMiB: (.peak / 1048576 | ceil), usageSeconds: (.usage_usec / 1e6),
         periods: .nr_periods, throttledPeriods: .nr_throttled, throttledSeconds: (.throttled_usec / 1e6)}'
}
oom_of() {
  k -n $ns get pod -l "app.kubernetes.io/name=$1" -o json |
    jq -e '[.items[].status.containerStatuses[]? | .restartCount > 0 or ([.state, .lastState] | any(.terminated.reason? == "OOMKilled"))] | any' >/dev/null
}
# times gives back the first snapshot's capture seconds, from its UUIDv7's time to the "snapshot" log, and the seconds from there to "sent"
times() {
  k -n $ns logs "deploy/$release" | jq -Rsc '
    def at: (.time | sub("\\.[0-9]+"; "") | sub("[+-][0-9:]+$|Z$"; "Z") | fromdateiso8601) + ((.time | capture("(?<f>\\.[0-9]+)").f // "0") | tonumber);
    def uuid7: .id | gsub("-"; "") | .[0:12] | explode | map(if . >= 97 then . - 87 else . - 48 end) | reduce .[] as $d (0; . * 16 + $d) / 1000;
    [split("\n")[] | fromjson?] as $log
    | ([$log[] | select(.msg == "snapshot")][0]) as $s
    | ([$log[] | select(.msg == "sent" and .id == $s.id)][0]) as $d
    | if $s and $d then {objects: $s.objects, bytes: $s.bytes, captureSeconds: ((($s | at) - ($s | uuid7)) * 10 | round / 10),
        sendSeconds: ((($d | at) - ($s | at)) * 10 | round / 10)} else empty end'
}
sample_cpu() {
  docker exec -d "$node" sh -c 'while :; do
    for id in $(crictl ps -q --name "^(agent|gatekeeper)$"); do
      [ -s /tmp/cg-$id ] || {
        pid=$(crictl inspect -o go-template --template "{{.info.pid}}" $id)
        name=$(crictl inspect -o go-template --template "{{.status.metadata.name}}" $id)
        echo "$name /sys/fs/cgroup$(cut -d: -f3 /proc/$pid/cgroup)" >/tmp/cg-$id
      }
      read -r name dir </tmp/cg-$id
      u=$(awk "\$1 == \"usage_usec\" {print \$2}" $dir/cpu.stat 2>/dev/null)
      # the working set, as kubectl top and the kubelet count it: memory.current less inactive file pages
      ws=$(awk -v c="$(cat $dir/memory.current 2>/dev/null)" "\$1 == \"inactive_file\" {print c - \$2}" $dir/memory.stat 2>/dev/null)
      [ -z "$u" ] || echo "$(date +%s.%N) $name $id $u ${ws:-0}"
    done >>/tmp/cpu.log
    sleep 1
  done'
}
install() {
  if [ "$topology" = split ]; then
    set -- --set destination.type=ingest --set ingest.url=https://ingest.$ins.svc:8443 --set-file ingest.caBundle="$work/ca.pem" --set topology=split \
      --set "networkPolicy.destination.cidrs={$pod_cidr}" --set-file gatekeeper.serviceAccountKeys="$work/keys.json" "$@"
  else
    set -- --set destination.type=dir "$@"
  fi
  helm upgrade --install $release "$root/charts/setdrift-agent" -n $ns \
    --set image.repository=$img/agent --set image.tag="$tag" --set image.pullPolicy=Never \
    --set gatekeeper.image.repository=$img/gatekeeper --set gatekeeper.image.tag="$tag" --set gatekeeper.image.digest= --set gatekeeper.image.pullPolicy=Never \
    --set clusterName=acme --set capture.settle=10m --set capture.interval=1h --set health.interval=15s \
    --set buffer.persistence.enabled=true --set "rbac.extraApiGroups={shop.acme.io}" "$@" >/dev/null
}
gone() { [ -z "$(k -n $ns get pod -l app.kubernetes.io/name=setdrift-agent -o name)" ]; }

for tool in docker kind kubectl helm jq python3 go; do
  command -v "$tool" >/dev/null || { say "install docker, kind, kubectl, helm, jq, python3 and go"; exit 1; }
done

say "run $run: building the agent, gatekeeper and stand-in ingest images"
arch=$(docker version -f '{{.Server.Arch}}')
for bin in agent gatekeeper; do
  ctx=$work/$bin
  mkdir -p "$ctx/linux/$arch"
  (cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w -X setdrift.io/setdrift-engine/internal/version.Version=v0.0.0-e2e" \
    -o "$ctx/linux/$arch/setdrift-$bin" ./cmd/$bin)
  cp "$root"/{LICENSE,NOTICE,THIRD_PARTY_NOTICES} "$ctx/"
  docker build -q --platform "linux/$arch" --build-arg "TARGETPLATFORM=linux/$arch" -f "$root/deploy/$bin/Dockerfile" -t "$img/$bin:$tag" "$ctx" >/dev/null
done
mkdir -p "$work/splittest"
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -o "$work/splittest/splittest" ./test/e2e/split/splittest)
printf 'FROM gcr.io/distroless/static-debian12:nonroot\nCOPY splittest /splittest\nENTRYPOINT ["/splittest"]\n' >"$work/splittest/Dockerfile"
docker build -q --platform "linux/$arch" -t "$img/splittest:$tag" "$work/splittest" >/dev/null

say "creating kind cluster $name"
# the one node holds the sizing mix, the agent and the gatekeeper, so it gets more than e2e_kind_create's default control plane
E2E_KIND_CP_CPUS=${SIZING_NODE_CPUS:-2.4} E2E_KIND_CP_MEMORY=${SIZING_NODE_MEMORY:-8g} e2e_kind_create --name "$name" ${KIND_NODE_IMAGE:+--image "$KIND_NODE_IMAGE"} >/dev/null 2>&1
node=$name-control-plane
until_ok 180 k wait --for=condition=Ready "node/$node" --timeout=5s
kind load docker-image --name "$name" "$img/agent:$tag" "$img/gatekeeper:$tag" "$img/splittest:$tag" >/dev/null 2>&1
pod_cidr=$(k get node "$node" -o jsonpath='{.spec.podCIDR}')
k get --raw /openid/v1/jwks >"$work/keys.json"

say "filling the cluster with the sizing mix, $namespaces namespaces"
python3 -I "$here/sizing/mix.py" "$namespaces" >"$work/mix.json"
head -n 1 "$work/mix.json" | k create -f - >/dev/null
k wait --for=condition=Established crd -l app.kubernetes.io/part-of=shop --timeout=120s >/dev/null
tail -n 1 "$work/mix.json" | k create -f - >/dev/null
want=$((22 * namespaces))
pending() { [ "$(k get pods -A --no-headers 2>/dev/null | grep -c Pending)" -ge "$want" ]; }
until_ok 900 pending
say "$(k get pods -A --no-headers | grep -c Pending) Pods Pending, as meant"

k create ns $ns >/dev/null
if [ "$topology" = split ]; then
  say "installing the stand-in ingest"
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
          image: $img/splittest:$tag
          imagePullPolicy: Never
          resources: {limits: {memory: 2Gi}}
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
fi

: >"$work/results.jsonl"
# the docs' count command, as a reader would run it, with SetDrift's own objects and kind's in the cluster too
install --set resources.limits.memory=1Gi
k -n $ns scale "deploy/$release" --replicas=0 >/dev/null
countcmd=$(sed -n '/^skip=/,/wc -l$/p' "$root/docs/agent/install.md")
count=$(E2E_CLI_DEADLINE=600 e2e_timed bash -c "$countcmd" | tr -d ' ')
say "the docs' count command gives $count"
sample_cpu
for limits in $configs; do
  IFS=@ read -r cpu mem gcpu gmem <<<"$limits"
  gcpu=${gcpu:-$cpu}
  gmem=${gmem:-$mem}
  set -- --set resources.limits.memory="$mem" --set gatekeeper.resources.limits.memory="$gmem"
  if [ "$cpu" = none ]; then set -- "$@" --set resources.limits.cpu=null; else set -- "$@" --set resources.limits.cpu="$cpu"; fi
  if [ "$gcpu" = none ]; then set -- "$@" --set gatekeeper.resources.limits.cpu=null; else set -- "$@" --set gatekeeper.resources.limits.cpu="$gcpu"; fi
  # shellcheck disable=SC2086 # SIZING_SET is helm arguments, split on spaces
  set -- "$@" ${SIZING_SET:-}
  install "$@"
  for i in $(seq 1 "$runs"); do
    say "limits $limits, run $i of $runs"
    k -n $ns scale "deploy/$release" --replicas=0 >/dev/null
    until_ok 120 gone
    if [ "$topology" = split ]; then
      k -n $ns rollout restart "deploy/$gk" >/dev/null
      until_ok 300 k -n $ns rollout status "deploy/$gk" --timeout=5s
      sleep 3
    fi
    from=$(docker exec "$node" date +%s.%N)
    k -n $ns scale "deploy/$release" --replicas=1 >/dev/null
    t=
    for _ in $(seq 1 600); do
      t=$(times 2>/dev/null) && [ -n "$t" ] && break
      ! oom_of setdrift-agent && { [ "$topology" != split ] || ! oom_of setdrift-gatekeeper; } || break
      sleep 2
    done
    # a moment for what the send leaves behind
    sleep 10
    to=$(docker exec "$node" date +%s.%N)
    if [ -z "$t" ] || oom_of setdrift-agent || { [ "$topology" = split ] && oom_of setdrift-gatekeeper; }; then
      say "STOPPED: no snapshot sent, or a container was OOMKilled or restarted, under limits $limits; nothing is retried with more"
      k -n $ns get pods -o wide >&2
      exit 1
    fi
    a=$(stats setdrift-agent)
    g=null
    [ "$topology" != split ] || g=$(stats setdrift-gatekeeper)
    jq -nc --arg limits "$limits" --arg topology "$topology" --argjson run "$i" --argjson t "$t" --argjson a "$a" --argjson g "$g" \
      --arg from "$from" --arg to "$to" --argjson count "$count" \
      '{limits: $limits, topology: $topology, run: $run, from: ($from | tonumber), to: ($to | tonumber), docsCount: $count, agent: $a, gatekeeper: $g} + $t' |
      tee -a "$work/results.jsonl" >&2
  done
done
# the working set once the last snapshot has settled, what the pods hold between snapshots most of each hour
settle=${SIZING_SETTLE:-300}
if [ "$settle" -gt 0 ]; then
  say "waiting ${settle}s for the pods to settle after the last snapshot"
  sleep "$settle"
  for c in setdrift-agent setdrift-gatekeeper; do
    [ "$topology" = split ] || [ "$c" = setdrift-agent ] || continue
    id=$(k -n $ns get pod "$(pod_of $c)" -o jsonpath='{.status.containerStatuses[0].containerID}')
    pid=$(docker exec "$node" crictl inspect -o go-template --template '{{.info.pid}}' "${id#containerd://}")
    docker exec "$node" sh -c "cg=/sys/fs/cgroup\$(cut -d: -f3 /proc/$pid/cgroup); awk -v c=\$(cat \$cg/memory.current) '\$1 == \"inactive_file\" {print c - \$2}' \$cg/memory.stat" |
      jq -c --arg c "$c" --arg limits "$limits" --argjson s "$settle" '{container: $c, limits: $limits, afterSeconds: $s, workingSetMiB: (. / 1048576 | ceil)}' | tee -a "$work/settled.jsonl" >&2
  done
fi
docker exec "$node" cat /tmp/cpu.log >"$work/cpu.log"

mkdir -p "$logs"
cp "$work/results.jsonl" "$work/cpu.log" "$work/settled.jsonl" "$logs/" 2>/dev/null || true
python3 -I "$here/sizing/report.py" "$logs/results.jsonl" "$logs/cpu.log" | tee "$logs/table.md"
say "written to $logs"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
