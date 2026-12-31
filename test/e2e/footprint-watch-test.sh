#!/usr/bin/env bash
# tests footprint-watch.sh and footprint-watch.py without a cluster, with a fake kubectl on PATH
#
#   footprint-watch-test.sh   prints ok or FAILED for each case, and exits 1 when any failed
set -euo pipefail
# the test runs again under timeout, so a hang fails it after 300 seconds rather than holding the job, TEST_DEADLINE marks the run under it
if [ -z "${TEST_DEADLINE:-}" ] && command -v timeout >/dev/null; then
  TEST_DEADLINE=300 exec timeout -k 10 300 bash "$0" "$@"
fi

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
# shellcheck source=footprint-watch.sh
source "$here/footprint-watch.sh"
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
tmp=$(mktemp -d)
# cleanup deletes the scratch folder however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -rf "$tmp"
  exit "$rc"
}
trap cleanup EXIT
mkdir -p "$tmp/bin"
export FAKE_DIR=$tmp
fails=0

# expect takes a description and a command, and counts a failure when the command fails
expect() {
  local what=$1
  shift
  if "$@"; then say "ok: $what"; else say "FAILED: $what"; fails=$((fails + 1)); fi
}

# the fake kubectl answers each get from a file in $FAKE_DIR, and fails when the file is missing, like an API thats not there
cat >"$tmp/bin/kubectl" <<'SH'
#!/usr/bin/env bash
case " $* " in
  *" get pods -A "*) f=pods ;;
  *"/apis/metrics.k8s.io/"*) f=metrics ;;
  *"/proxy/stats/summary "*) f=summary ;;
  *" get deployments,"*) f=workloads ;;
  *" get nodes "*) f=nodes ;;
  *" get cronjobs,jobs,pods,configmaps "*) f=objects ;;
  *) echo "unexpected kubectl $*" >&2; exit 9 ;;
esac
cat "$FAKE_DIR/$f" 2>/dev/null || exit 1
SH
chmod +x "$tmp/bin/kubectl"
export PATH=$tmp/bin:$PATH
e2e_ctx=fake
e2e_keep=$tmp

# pod writes the pods list, an agent pod with the resources given and a neighbor in its namespace
pod() {
  jq -cn --argjson res "$1" --arg reason "${2:-}" '{items: [
    {metadata: {name: "setdrift-agent-abc12-xyz34", namespace: "setdrift", labels: {"app.kubernetes.io/name": "setdrift-agent", "pod-template-hash": "abc12"},
      ownerReferences: [{kind: "ReplicaSet", name: "setdrift-agent-abc12"}]},
     spec: {nodeName: "n1", containers: [{name: "agent", image: "ghcr.io/setdrift/agent:v1", resources: $res}]},
     status: {phase: "Running", containerStatuses: [{name: "agent", image: "ghcr.io/setdrift/agent:v1", imageID: "ghcr.io/setdrift/agent@sha256:aa",
       lastState: (if $reason == "" then {} else {terminated: {reason: $reason}} end)}]}},
    {metadata: {name: "web", namespace: "setdrift", labels: {app: "web"}}, spec: {nodeName: "n1", containers: [{name: "web", image: "nginx"}]}, status: {phase: "Running"}}]}' >"$tmp/pods"
}
good='{"requests": {"cpu": "50m", "memory": "128Mi"}, "limits": {"cpu": "1", "memory": "512Mi"}}'
echo '{"items": [{"metadata": {"name": "setdrift-agent-abc12-xyz34"}, "containers": [{"name": "agent", "usage": {"cpu": "12m", "memory": "100Mi"}}]},
  {"metadata": {"name": "web"}, "containers": [{"name": "web", "usage": {"cpu": "1m", "memory": "10Mi"}}]}]}' >"$tmp/metrics.good"
echo '{"items": []}' >"$tmp/workloads"
echo '{"items": [{"metadata": {"name": "n1"}, "status": {"images": [{"names": ["ghcr.io/setdrift/agent@sha256:aa"], "sizeBytes": 31457280}]}}]}' >"$tmp/nodes"

# measure takes nothing, samples twice and reports, its status the report's
measure() {
  : >"$tmp/footprint-samples.jsonl"
  python3 -I "$here/footprint-watch.py" sample fake "$tmp/footprint-samples.jsonl"
  fp_report >/dev/null 2>"$tmp/out"
}
field() { jq -r "$1" "$tmp/footprint.json"; }

cp "$tmp/metrics.good" "$tmp/metrics"
pod "$good"
expect "a container with requests and limits passes" measure
expect "its peak use, image size and samples are recorded" \
  test "$(field '.containers[0] | "\(.memoryBytes.peak | floor) \(.cpuCores.median) \(.imageBytes) \(.samples) \(.workload)"')" = "104857600 0.012 31457280 2 setdrift-agent"
expect "the namespace's total counts every pod in it" test "$(field '.namespaces.setdrift | "\(.memoryBytes.peak | floor) \(.pods.peak) \(.setdriftPods)"')" = "115343360 2 1"
expect "its neighbor isn't listed as SetDrift's" test "$(field '[.containers[].container] | join(",")')" = agent
expect "the table is printed" grep -q "setdrift/setdrift-agent agent" "$tmp/out"

for res in '{}' '{"requests": {"cpu": "50m", "memory": "128Mi"}, "limits": {"memory": "512Mi"}}' '{"limits": {"memory": "1Gi"}}' '{"requests": {"cpu": "1m", "memory": "1Mi"}}' '{"requests": {"memory": "1Mi"}, "limits": {"memory": "1Gi"}}' \
  '{"requests": {"cpu": "1m"}, "limits": {"memory": "1Gi"}}' '{"requests": {"cpu": "1m", "memory": "1Mi"}, "limits": {"cpu": "1"}}'; do
  pod "$res"
  expect "resources $res fail" eval '! measure'
done
for res in '{"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"cpu": "1", "memory": "99Mi"}}' '{"requests": {"cpu": "1m", "memory": "64Mi"}, "limits": {"cpu": "0.01", "memory": "512Mi"}}'; do
  pod "$res"
  expect "use over a limit fails, $res" eval '! measure'
done
pod "$good" OOMKilled
expect "an OOMKilled container fails" eval '! measure'

pod "$good"
rm "$tmp/metrics"
echo '{"pods": [{"podRef": {"name": "setdrift-agent-abc12-xyz34", "namespace": "setdrift"}, "containers": [{"name": "agent", "cpu": {"usageNanoCores": 5000000}, "memory": {"workingSetBytes": 52428800}}]}]}' >"$tmp/summary"
expect "without metrics-server the kubelet's stats measure it" measure
expect "and the source is named" test "$(field '.sources | join(",")')" = kubelet
rm "$tmp/summary"
expect "with no usage at all it fails, never passes unmeasured" eval '! measure'
echo '{"items": []}' >"$tmp/pods"
expect "with no SetDrift pod it fails" eval '! measure'

cp "$tmp/metrics.good" "$tmp/metrics"
pod "$good"
echo '{"items": [{"kind": "CronJob", "metadata": {"name": "setdrift-agent-roles", "namespace": "setdrift", "labels": {"app.kubernetes.io/name": "setdrift-agent"}},
  "spec": {"jobTemplate": {"spec": {"template": {"spec": {"containers": [{"name": "roles", "image": "ghcr.io/setdrift/agent:v1"}]}}}}}}}]}' >"$tmp/workloads"
expect "a CronJob's container with no resources fails though none of its pods ran" eval '! measure'

# the leftovers, one case each, the run's prefix is sd-e2e-r1-
export LEFTOVERS_NOW=2026-01-01T12:00:00+00:00
cron='{"kind": "CronJob", "metadata": {"name": "roles", "namespace": "setdrift", "uid": "c1", "labels": {"app.kubernetes.io/name": "setdrift-agent"}},
  "spec": {"successfulJobsHistoryLimit": 1, "failedJobsHistoryLimit": 1, "jobTemplate": {"spec": {"ttlSecondsAfterFinished": 86400, "template": {"spec": {"containers": []}}}}}}'
# job takes a name, a uid, the CronJob's uid and how the Job ended
job() {
  jq -cn --arg n "$1" --arg u "$2" --arg c "$3" --arg s "${4:-Complete}" --arg t "${5:-2026-01-01T11:00:00Z}" '{kind: "Job",
    metadata: {name: $n, namespace: "setdrift", uid: $u, labels: {"app.kubernetes.io/name": "setdrift-agent"}, ownerReferences: (if $c == "" then [] else [{kind: "CronJob", uid: $c}] end)},
    spec: {ttlSecondsAfterFinished: 86400, template: {spec: {containers: []}}}, status: {conditions: [{type: $s, status: "True", lastTransitionTime: $t}]}}'
}
# left takes objects and prints what is left of them
left() {
  jq -s '{items: .}' <<<"$*" >"$tmp/objects"
  fp_cronjob_left sd-e2e-r1- sd-extra
}
# leaves takes a description, a pattern and objects, and succeeds when a line of what is left matches
leaves() {
  local what=$1 pat=$2
  shift 2
  expect "$what" grep -q "$pat" <<<"$(left "$@")"
}
# clean takes a description and objects, and succeeds when nothing is left
clean() {
  local what=$1 out
  shift
  out=$(left "$@") || out="the read failed"
  expect "$what" test -z "$out"
}

clean "a CronJob with one passed and one failed run is within its limits" "$cron" "$(job a j1 c1)" "$(job b j2 c1 Failed)"
leaves "two passed runs are over a history limit of 1" "keeps 2 complete Jobs" "$cron" "$(job a j1 c1)" "$(job b j2 c1)"
leaves "a Job whose CronJob is gone is left" "Job setdrift/a outlived its CronJob" "$(job a j1 c9)"
leaves "a finished Job past its TTL is left" "past its ttl" "$cron" "$(job a j1 c1 Complete 2025-12-01T00:00:00Z)"
leaves "a finished hook Job with no TTL is left" "no ttlSecondsAfterFinished" "$(job a j1 "" | jq -c 'del(.spec.ttlSecondsAfterFinished)')"
leaves "a CronJob with no TTL on its Jobs is left" "sets no ttlSecondsAfterFinished" "$(jq -c 'del(.spec.jobTemplate.spec.ttlSecondsAfterFinished)' <<<"$cron")"
leaves "a Pod whose Job is gone is left" "Pod setdrift/p outlived" \
  '{"kind": "Pod", "metadata": {"name": "p", "namespace": "setdrift", "uid": "p1", "labels": {"app.kubernetes.io/name": "setdrift-agent"}, "ownerReferences": [{"kind": "Job", "uid": "j9"}]}, "spec": {"containers": []}}'
leaves "a ConfigMap owned by a Job that is gone is left" "ConfigMap setdrift/m outlived" \
  '{"kind": "ConfigMap", "metadata": {"name": "m", "namespace": "setdrift", "uid": "m1", "labels": {"app.kubernetes.io/name": "setdrift-agent"}, "ownerReferences": [{"kind": "Job", "uid": "j9"}]}}'
for ns in sd-e2e-r1-apps sd-extra; do
  leaves "anything a CronJob made in $ns, a namespace of the run, is left" "Pod $ns/p is still" \
    "{\"kind\": \"Job\", \"metadata\": {\"name\": \"j\", \"namespace\": \"$ns\", \"uid\": \"j1\", \"ownerReferences\": [{\"kind\": \"CronJob\", \"uid\": \"c\"}]}, \"spec\": {\"template\": {\"spec\": {}}}}" \
    "{\"kind\": \"Pod\", \"metadata\": {\"name\": \"p\", \"namespace\": \"$ns\", \"uid\": \"p1\", \"ownerReferences\": [{\"kind\": \"Job\", \"uid\": \"j1\"}]}, \"spec\": {}}"
done
clean "another owner's CronJob and its Jobs aren't the run's to report" \
  '{"kind": "CronJob", "metadata": {"name": "backup", "namespace": "shop", "uid": "c2"}, "spec": {"jobTemplate": {"spec": {"template": {"spec": {"containers": []}}}}}}' \
  '{"kind": "Job", "metadata": {"name": "backup-1", "namespace": "shop", "uid": "j3", "ownerReferences": [{"kind": "CronJob", "uid": "c2"}]}, "spec": {"template": {"spec": {}}}, "status": {"conditions": [{"type": "Complete", "status": "True", "lastTransitionTime": "2020-01-01T00:00:00Z"}]}}'
expect "after an uninstall even a CronJob within its limits is left" grep -q "outlived SetDrift's uninstall" <<<"$(LEFTOVERS_GONE=1 left "$cron")"
rm "$tmp/objects"
expect "a cluster that can't be read never passes as clean" eval '! fp_cronjob_left sd-e2e-r1- >/dev/null 2>&1'

((fails == 0)) || { say "$fails failed"; exit 1; }
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
