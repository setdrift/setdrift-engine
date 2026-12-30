#!/usr/bin/env bash
# measures the memory and CPU the split topology's two pods use on the largest work they can get, on a one-node kind cluster, for free
#
# the collector reads a real cluster holding almost as much as one snapshot may, and the gatekeeper is posted the largest snapshots its contract takes,
# in the shapes that cost the most: deeply encoded text, plain text and as many objects as one snapshot holds. Each is measured under several limits:
# the chart's, to see whether anything is OOMKilled today, 1Gi, to see what it takes when nothing holds it back, and each candidate CPU limit,
# to see what throttling costs in time
#
#   test/e2e/split-load.sh              create, measure, delete; the results are printed and written to load.json in E2E_LOGS
#   E2E_KEEP=1 test/e2e/split-load.sh   leave the cluster for a look
#   SPLIT_LOAD_CONFIGS="chart 500m"     the limits to measure under: chart, 1Gi, a CPU limit for both containers at the chart's memory limits,
#                                       or cpu@gatekeeper memory@agent memory, like 1@512Mi@768Mi
#   SPLIT_LOAD_CLUSTER=large-enterprise SPLIT_LOAD_SHAPES=large-enterprise   the large-enterprise reference instead, see split/splittest/enterprise.go;
#                                       large-enterprise-2x to -4x multiply it
#   SPLIT_LOAD_CONTRACT_MIB=256         builds both from a copy of the source whose contract takes that many MiB, to size a new limit
#
# peak RSS is the process's own peak resident memory (VmHWM), cgroup is its cgroup's peak (memory.peak), which is what the memory limit is held against
# CPU comes from the cgroup's cpu.stat once a second: the highest rate over about 3 seconds, the average while busy, and the time throttled
# it stays inside hard ceilings: no container gets more than 1Gi of memory, the kind node no more than SPLIT_LOAD_NODE_MEMORY (8g), and the whole run
# no longer than SPLIT_LOAD_SECONDS (3600). The first container OOMKilled or work not answered stops the run, it never retries with more
# needs docker, kind, kubectl, helm, jq and python3; it touches no cluster but the one it makes
# shellcheck disable=SC2016 # the jq programs keep their own $ variables in single quotes
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-load-$run
work=$(mktemp -d)
logs=${E2E_LOGS:-$work}
export KUBECONFIG=$work/kubeconfig
ns=setdrift
ins=setdrift-ingest
release=acme
gk=$release-gatekeeper
img=setdrift-split-e2e
# ConfigMaps of about 950kB each, 66 of them leave room under the contract's 64 MiB for the rest of the cluster
maps=${SPLIT_LOAD_MAPS:-66}
configs=${SPLIT_LOAD_CONFIGS:-chart 1Gi 250m 500m 1}
shapes=${SPLIT_LOAD_SHAPES-encoded plain many}
# what the collector reads: encoded, the ConfigMaps above, or large-enterprise
cluster=${SPLIT_LOAD_CLUSTER:-encoded}
# the fewest objects a snapshot of that cluster holds
least=$maps
scale=1
[[ $cluster != large-enterprise-?x ]] || { scale=${cluster#large-enterprise-} && scale=${scale%x}; }
[ "$cluster" = encoded ] || least=$((10000 * scale))
contract_mib=${SPLIT_LOAD_CONTRACT_MIB:-}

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
  if [ "${E2E_KEEP:-}" = 1 ]; then
    say "kept: KUBECONFIG=$KUBECONFIG, kind delete cluster --name $name removes it"
  else
    kind delete cluster --name "$name" >/dev/null 2>&1 || true
    [ "$logs" = "$work" ] || rm -rf "$work"
  fi
  exit "$rc"
}
trap cleanup EXIT
# the deadline for the whole run, the signal runs the cleanup
(sleep "${SPLIT_LOAD_SECONDS:-3600}" && kill -TERM $$) </dev/null >/dev/null 2>&1 &
watchdog=$!
disown "$watchdog"

k() { kubectl "$@"; }
state() { k get --raw "/api/v1/namespaces/$ins/services/http:ingest:8081/proxy/state" | jq -r "$1"; }
# largest gives back the objects in the largest snapshot ingest got
largest() { state '[.snapshots[]?.objects] | max // 0'; }
got_the_cluster() { [ "$(largest)" -ge "$least" ]; }
# pod_of takes a component, setdrift-agent or setdrift-gatekeeper, and gives back its running pod's name
pod_of() {
  k -n $ns get pod -l "app.kubernetes.io/name=$1,e2e!=load" -o json |
    jq -r '[.items[] | select(.metadata.deletionTimestamp == null)][0].metadata.name // empty'
}
# oom_of tells whether a component's container was ever OOMKilled, and its restarts
oom_of() {
  k -n $ns get pod "$(pod_of "$1")" -o json |
    jq -c '.status.containerStatuses[0] | {restarts: .restartCount, oomKilled: ([.state, .lastState] | any(.terminated.reason? == "OOMKilled"))}'
}
# memory takes a component and gives back its peaks in MiB, null where its process is gone
memory() {
  local id pid hwm peak
  id=$(k -n $ns get pod "$(pod_of "$1")" -o jsonpath='{.status.containerStatuses[0].containerID}')
  pid=$(docker exec "$node" crictl inspect -o go-template --template '{{.info.pid}}' "${id#containerd://}" 2>/dev/null) || pid=
  hwm=$(docker exec "$node" sh -c "awk '/VmHWM/ {print int((\$2 + 1023) / 1024)}' /proc/$pid/status" 2>/dev/null) || hwm=
  peak=$(docker exec "$node" sh -c "cat /sys/fs/cgroup\$(cut -d: -f3 /proc/$pid/cgroup)/memory.peak" 2>/dev/null) || peak=
  jq -nc --arg hwm "$hwm" --arg peak "$peak" '{peakRSSMiB: ($hwm | if . == "" then null else tonumber end), cgroupPeakMiB: ($peak | if . == "" then null else (tonumber / 1048576 | ceil) end)}'
}
# now is the node's clock, which the CPU samples are stamped with
now() { docker exec "$node" date +%s.%N; }
# sample_cpu writes each container's cpu.stat to a file on the node once a second, until the node is deleted
sample_cpu() {
  docker exec -d "$node" sh -c 'while :; do
    for id in $(crictl ps -q --name "^(agent|gatekeeper)$"); do
      [ -s /tmp/cg-$id ] || {
        pid=$(crictl inspect -o go-template --template "{{.info.pid}}" $id)
        name=$(crictl inspect -o go-template --template "{{.status.metadata.name}}" $id)
        echo "setdrift-$name /sys/fs/cgroup$(cut -d: -f3 /proc/$pid/cgroup)" >/tmp/cg-$id
      }
      read -r name dir </tmp/cg-$id
      stat=$(awk "\$1 == \"usage_usec\" {u = \$2} \$1 == \"throttled_usec\" {t = \$2} END {if (u != \"\") print u, t + 0}" $dir/cpu.stat 2>/dev/null)
      [ -z "$stat" ] || echo "$(date +%s.%N) $name $id $stat"
    done >>/tmp/cpu.log
    sleep 1
  done'
}
# record takes a limits label, a component, what it was doing, the answer, when it began and the seconds it took, and keeps one result
record() {
  jq -nc --arg limits "$1" --arg c "$2" --arg work "$3" --arg answer "$4" --arg from "$5" --arg to "$(now)" --arg took "$6" --arg cluster "$cluster" --argjson m "$(memory "$2")" --argjson o "$(oom_of "$2")" \
    '{limits: $limits, container: $c, work: $work, cluster: $cluster, answer: $answer, from: ($from | tonumber), to: ($to | tonumber),
      seconds: ($took | if . == "" then null else tonumber end)} + $m + $o' | tee -a "$work/results.jsonl" >&2
  if tail -n 1 "$work/results.jsonl" | jq -e '.oomKilled or (.answer | test("not forwarded|RESULT [^2]|^ *$"))' >/dev/null; then
    say "STOPPED: $2 was OOMKilled or didn't answer on $3 under limits $1, nothing is retried with more"
    exit 1
  fi
}
# took gives the seconds from the collector's first snapshot of the cluster to its "sent", which is the gatekeeper's check and send
took() {
  k -n $ns logs "deploy/$release" 2>/dev/null | jq -rRs --argjson least "$least" '
    def at: (.time | sub("\\.[0-9]+"; "") | fromdateiso8601) + ((.time | capture("(?<f>\\.[0-9]+)").f // "0") | tonumber);
    [split("\n")[] | fromjson?] as $log
    | ([$log[] | select(.msg == "snapshot" and .objects >= $least)][0]) as $s
    | ([$log[] | select(.msg == "sent" and .id == $s.id)][0]) as $d
    | if $s and $d then (($d | at) - ($s | at)) * 10 | round / 10 else empty end'
}
# restart takes a component and starts it afresh, so its peaks are of the next thing it does alone
restart() {
  local dep=$release
  [ "$1" = setdrift-gatekeeper ] && dep=$gk
  k -n $ns rollout restart "deploy/$dep" >/dev/null
  until_ok 300 k -n $ns rollout status "deploy/$dep" --timeout=5s
}
# post takes a shape and has a pod with the collector's labels and token post that snapshot, and gives back the gatekeeper's answer
post() {
  local pod=load-$1-$RANDOM
  k -n $ns apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $pod
  labels: {app.kubernetes.io/name: setdrift-agent, app.kubernetes.io/instance: $release, e2e: load}
spec:
  restartPolicy: Never
  activeDeadlineSeconds: 1800
  serviceAccountName: $release
  automountServiceAccountToken: false
  containers:
    - name: splittest
      image: $img/splittest:e2e
      imagePullPolicy: Never
      resources: {limits: {memory: 2Gi}}
      args: [load, $1]
      env:
        - {name: GATE_ADDRESS, value: "$gate_ip:8080"}
        - {name: CLUSTER_FINGERPRINT, value: "$fingerprint"}
        - {name: TOKEN_FILE, value: /var/run/secrets/setdrift.io/gatekeeper/token}
      volumeMounts:
        - {name: gatekeeper-token, mountPath: /var/run/secrets/setdrift.io/gatekeeper, readOnly: true}
  volumes:
    - name: gatekeeper-token
      projected:
        sources:
          - serviceAccountToken: {audience: setdrift-gatekeeper, expirationSeconds: 3600, path: token}
YAML
  until_ok 1800 sh -c "kubectl -n $ns get pod $pod -o jsonpath='{.status.phase}' | grep -Eq 'Succeeded|Failed'" || true
  k -n $ns logs "$pod" | tr '\n' ' '
  k -n $ns delete pod "$pod" --wait=false >/dev/null
}
install() {
  helm upgrade --install $release "$root/charts/setdrift-agent" -n $ns \
    --set image.repository=$img/agent --set image.tag=e2e --set image.pullPolicy=Never \
    --set gatekeeper.image.repository=$img/gatekeeper --set gatekeeper.image.tag=e2e --set gatekeeper.image.digest= --set gatekeeper.image.pullPolicy=Never \
    --set clusterName=acme --set destination.type=ingest --set ingest.url=https://ingest.$ins.svc:8443 \
    --set-file ingest.caBundle="$work/ca.pem" --set capture.settle=10s --set capture.interval=1h --set health.interval=15s --set topology=split \
    --set buffer.persistence.enabled=true --set "networkPolicy.destination.cidrs={$pod_cidr}" --set-file gatekeeper.serviceAccountKeys="$work/keys.json" "$@" >/dev/null
}

for tool in docker kind kubectl helm jq python3; do
  command -v "$tool" >/dev/null || { say "install docker, kind, kubectl, helm, jq and python3"; exit 1; }
done

if [ -n "$contract_mib" ]; then
  say "copying the source and raising the copy's contract to $contract_mib MiB, a quarter of that compressed, and 1,000,000 objects"
  mkdir -p "$work/src"
  tar -C "$root" --exclude .git -cf - . | tar -C "$work/src" -xf -
  root=$work/src
  python3 -I - "$root/internal/gatekeeper/contract/contract.go" "$contract_mib" <<'PY'
import re, sys
path, mib = sys.argv[1], int(sys.argv[2])
text = open(path).read()
for name, value in (("MaxCompressed", "%d << 20" % (mib // 4)), ("MaxDecompressed", "%d << 20" % mib), ("MaxObjects", "1000000")):
    text, n = re.subn(r"(?m)^(\t%s += ).*$" % name, lambda m: m.group(1) + value, text)
    assert n == 1, name
open(path, "w").write(text)
PY
else
  say "run $run: the contract's largest snapshots, checked without a cluster first"
  (cd "$root" && SPLIT_LOAD_TEST=1 go test -count=1 -run '^TestLoadShapesFillTheContract$' ./test/e2e/split/splittest)
fi
say "building the agent, gatekeeper and test images"
arch=$(docker version -f '{{.Server.Arch}}')
for bin in agent gatekeeper; do
  ctx=$work/$bin
  mkdir -p "$ctx/linux/$arch"
  (cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w -X setdrift.io/setdrift-engine/internal/version.Version=v0.0.0-e2e" \
    -o "$ctx/linux/$arch/setdrift-$bin" ./cmd/$bin)
  cp "$root"/{LICENSE,NOTICE,THIRD_PARTY_NOTICES} "$ctx/"
  docker build -q --platform "linux/$arch" --build-arg "TARGETPLATFORM=linux/$arch" -f "$root/deploy/$bin/Dockerfile" -t "$img/$bin:e2e" "$ctx" >/dev/null
done
mkdir -p "$work/splittest"
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -o "$work/splittest/splittest" ./test/e2e/split/splittest)
printf 'FROM gcr.io/distroless/static-debian12:nonroot\nCOPY splittest /splittest\nENTRYPOINT ["/splittest"]\n' >"$work/splittest/Dockerfile"
docker build -q --platform "linux/$arch" -t "$img/splittest:e2e" "$work/splittest" >/dev/null

say "creating kind cluster $name"
kind create cluster --name "$name" ${KIND_NODE_IMAGE:+--image "$KIND_NODE_IMAGE"} >/dev/null 2>&1
node=$name-control-plane
docker update --memory "${SPLIT_LOAD_NODE_MEMORY:-8g}" --memory-swap "${SPLIT_LOAD_NODE_MEMORY:-8g}" "$node" >/dev/null
until_ok 180 k wait --for=condition=Ready "node/$node" --timeout=5s
kind load docker-image --name "$name" $img/agent:e2e $img/gatekeeper:e2e $img/splittest:e2e >/dev/null 2>&1
pod_cidr=$(k get node "$node" -o jsonpath='{.spec.podCIDR}')
fingerprint=$(k get ns kube-system -o jsonpath='{.metadata.uid}')
k get --raw /openid/v1/jwks >"$work/keys.json"

if [ "$cluster" = encoded ]; then
say "filling the cluster with $maps ConfigMaps of encoded text"
k create ns shop >/dev/null
python3 -I - "$maps" <<'PY' | k create -f - >/dev/null
import base64, json, sys
text = "".join("line %d of the shop's settings, region us-east-1, owner team-%d\n" % (i, i % 1000) for i in range(8000))[:400000].encode()
for _ in range(3):
    text = base64.b64encode(text)
for i in range(int(sys.argv[1])):
    print(json.dumps({"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "web-%02d" % i, "namespace": "shop"}, "data": {"blob": text.decode()}}))
    print("---")
PY
else
  say "filling the cluster with the large-enterprise reference"
  (cd "$root" && go run ./test/e2e/split/splittest manifests "$cluster") >"$work/manifests.json"
  # the CRDs first, their objects can't be created until the API server serves them
  head -n 2 "$work/manifests.json" | k create -f - >/dev/null
  k wait --for=condition=Established crd/backups.velero.io crd/schedules.velero.io --timeout=120s >/dev/null
  tail -n +3 "$work/manifests.json" | k create -f - >/dev/null
  # each CronJob's history, four finished runs' worth of Jobs it owns, suspended so none starts a Pod
  k get cronjobs -A -o json | python3 -I -c '
import json, sys
for c in json.load(sys.stdin)["items"]:
    m = c["metadata"]
    for n in range(4):
        spec = dict(c["spec"]["jobTemplate"]["spec"], suspend=True)
        owner = {"apiVersion": "batch/v1", "kind": "CronJob", "name": m["name"], "uid": m["uid"], "controller": True}
        print(json.dumps({"apiVersion": "batch/v1", "kind": "Job", "metadata": {"name": "%s-%d" % (m["name"], n), "namespace": m["namespace"], "ownerReferences": [owner]}, "spec": spec}))
' | k create -f - >/dev/null
  until_ok 900 sh -c "[ \$(kubectl get pods -A --no-headers 2>/dev/null | wc -l) -ge $((2500 * scale)) ]"
  say "$(k get pods -A --no-headers | wc -l | tr -d ' ') Pods, Pending as meant"
fi

say "installing the stand-in ingest"
k create ns $ns >/dev/null
k create ns $ins >/dev/null
# the token goes from the generator straight into both Secrets, never to a file, a log or the screen
head -c 24 /dev/urandom | base64 | k -n $ns create secret generic setdrift-agent-enrollment --from-file=token=/dev/stdin >/dev/null
# the stand-in ingest gets a copy of the same Secret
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

: >"$work/results.jsonl"
sample_cpu
gate_ip=
for limits in $configs; do
  set --
  case $limits in
    chart) ;;
    1Gi) set -- --set resources.limits.memory=1Gi --set gatekeeper.resources.limits.memory=1Gi ;;
    *@*@*)
      # a size to try: CPU limit for both, or none, then the gatekeeper's memory and the agent's
      IFS=@ read -r cpu gm am <<<"$limits"
      set -- --set "gatekeeper.resources.limits.memory=$gm" --set "resources.limits.memory=$am"
      [ "$cpu" = none ] || set -- "$@" --set "resources.limits.cpu=$cpu" --set "gatekeeper.resources.limits.cpu=$cpu"
      ;;
    *) set -- --set "resources.limits.cpu=$limits" --set "gatekeeper.resources.limits.cpu=$limits" ;;
  esac
  say "limits $limits: the collector reads the large cluster and the gatekeeper checks what it posts"
  install "$@"
  gate_ip=$(k -n $ns get svc $gk -o jsonpath='{.spec.clusterIP}')
  # the collector starts once the gatekeeper is ready, so its time to send isn't time spent waiting for it
  k -n $ns scale "deploy/$release" --replicas=0 >/dev/null
  until_ok 120 sh -c "[ -z \"\$(kubectl -n $ns get pod -l app.kubernetes.io/name=setdrift-agent,e2e!=load -o name)\" ]"
  restart setdrift-gatekeeper
  before=$(state '.snapshots | length')
  from=$(now)
  k -n $ns scale "deploy/$release" --replicas=1 >/dev/null
  sent=forwarded
  until_ok 1800 sh -c "[ \"\$(kubectl get --raw /api/v1/namespaces/$ins/services/http:ingest:8081/proxy/state | jq '.snapshots | length')\" -gt $before ]" || sent="not forwarded"
  [ "$sent" != forwarded ] || got_the_cluster || sent="forwarded without the large ConfigMaps"
  # a moment for what the send leaves behind, and for the collector's log to say it sent
  sleep 15
  seconds=$(took) || seconds=
  record "$limits" setdrift-agent cluster "$sent" "$from" "$seconds"
  record "$limits" setdrift-gatekeeper cluster "$sent" "$from" "$seconds"
  k -n $ns scale "deploy/$release" --replicas=0 >/dev/null
  until_ok 120 sh -c "[ -z \"\$(kubectl -n $ns get pod -l app.kubernetes.io/name=setdrift-agent,e2e!=load -o name)\" ]"
  for shape in $shapes; do
    say "limits $limits: the gatekeeper takes the $shape snapshot"
    restart setdrift-gatekeeper
    sleep 3
    from=$(now)
    answer=$(post "$shape")
    sleep 5
    record "$limits" setdrift-gatekeeper "$shape" "$(sed -E 's/TOOK [0-9.]+ *//' <<<"$answer")" "$from" "$(sed -nE 's/.*TOOK ([0-9.]+).*/\1/p' <<<"$answer")"
  done
done
docker exec "$node" cat /tmp/cpu.log >"$work/cpu.log"

mkdir -p "$logs"
cp "$work/results.jsonl" "$work/cpu.log" "$logs/" 2>/dev/null || true
python3 -I "$here/split/load-report.py" "$logs/results.jsonl" "$logs/cpu.log" "$logs/load.json"
say "written to $logs/load.json"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
