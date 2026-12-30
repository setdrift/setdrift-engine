#!/usr/bin/env bash
# tests footprint.sh without a cluster: kubectl is a stand-in on PATH that answers from fixed lists, and the registry reads are off
# it checks what the inventory counts and leaves out, the usage samples, the Job runs, the budget's breach and 80% warning, the diff with the last run,
# a missing metrics API, a cloud resource, and that a Secret is only ever counted
#
#   footprint-unit-test.sh   prints ok or FAILED for each case, and exits 1 when any failed
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
tmp=$(mktemp -d)
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  touch "$tmp"/runs/*/footprint/stop 2>/dev/null || true
  rm -rf "$tmp"
  exit "$rc"
}
trap cleanup EXIT

fails=0
ok() { say "ok: $1"; }
bad() { say "FAILED: $1"; fails=$((fails + 1)); }
# expect takes a description and a command that must succeed
expect() {
  local what=$1
  shift
  if "$@" >/dev/null 2>&1; then ok "$what"; else bad "$what"; fi
}

fake=$tmp/fake
mkdir -p "$fake/bin" "$tmp/runs"
export FAKE_DIR=$fake FOOTPRINT_NO_REGISTRY=1 FOOTPRINT_INTERVAL=1 E2E_KEEP_DIR=$tmp/runs E2E_RETRY_FIRST_PAUSE=0
export PATH=$fake/bin:$PATH

# the stand-in kubectl: it drops --context and --request-timeout, then answers from $FAKE_DIR, an empty list for anything it doesn't know
cat >"$fake/bin/kubectl" <<'SH'
#!/usr/bin/env bash
args=()
while (($#)); do
  case $1 in
    --context) shift ;;
    --request-timeout=*) ;;
    *) args+=("$1") ;;
  esac
  shift
done
set -- "${args[@]}"
echo "$*" >>"$FAKE_DIR/calls"
# with a hang file, as on a cluster whose /readyz answers and nothing else does, every other call waits that many seconds and fails
if [[ -f $FAKE_DIR/hang && $* != *"/readyz"* ]]; then
  sleep "$(cat "$FAKE_DIR/hang")"
  echo "Unable to connect to the server: dial tcp 10.0.0.1:443: i/o timeout" >&2
  exit 1
fi
ns=""
if [[ $1 == -n ]]; then ns=$2; shift 2; fi
case "$*" in
  "get --raw /apis/metrics.k8s.io/v1beta1") [[ -f $FAKE_DIR/metrics ]] && echo '{}' || { echo 'Error from server (NotFound)' >&2; exit 1; } ;;
  "get --raw /readyz") [[ ! -f $FAKE_DIR/down ]] || { echo 'connection refused' >&2; exit 1; } ;;
  "api-resources --namespaced -o name") printf 'pods\nconfigmaps\n' ;;
  "get namespace kube-system -o jsonpath={.metadata.uid}") cat "$FAKE_DIR/uid" ;;
  "get namespace "*) [[ $3 == setdrift ]] || { echo "Error from server (NotFound): namespaces \"$3\" not found" >&2; exit 1; } ;;
  "get secrets --no-headers") cat "$FAKE_DIR/secrets.txt" ;;
  "top pod -n setdrift --containers --no-headers") [[ -f $FAKE_DIR/metrics ]] && cat "$FAKE_DIR/top.txt" || exit 1 ;;
  "get "*" -o json" | "get "*" -A -o json")
    kind=$2
    f=$FAKE_DIR/${ns:+ns-}$kind.json
    [[ -f $f ]] && cat "$f" || echo '{"items":[]}' ;;
  *) echo "fake kubectl: unexpected $*" >&2; exit 1 ;;
esac
SH
chmod +x "$fake/bin/kubectl"

now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
cat >"$fake/namespaces.json" <<'JSON'
{"items": [{"metadata": {"name": "setdrift"}}, {"metadata": {"name": "shop"}}, {"metadata": {"name": "kube-system"}}]}
JSON
cat >"$fake/ns-pods.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme-7d9"},
  "spec": {"nodeName": "node-1", "overhead": {"cpu": "10m", "memory": "16Mi"},
    "initContainers": [{"name": "init", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "200m", "memory": "32Mi"}}}],
    "containers": [
      {"name": "agent", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "50m", "memory": "128Mi"}, "limits": {"memory": "512Mi"}}},
      {"name": "gatekeeper", "image": "ghcr.io/setdrift/gatekeeper:v0.2.0", "resources": {"requests": {"cpu": "20m", "memory": "64Mi"}, "limits": {"cpu": "1", "memory": "0.5Gi"}}}]},
  "status": {"phase": "Running", "containerStatuses": [{"name": "agent", "restartCount": 1, "imageID": "ghcr.io/setdrift/agent@sha256:aa"}]}},
 {"metadata": {"namespace": "setdrift", "name": "acme-rbac-sync-1-x2"}, "spec": {"containers": [
   {"name": "sync", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "500m", "memory": "1Gi"}}}]},
  "status": {"phase": "Succeeded"}}]}
JSON
cat >"$fake/ns-deployments.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"template": {"spec": {"containers": [
  {"name": "agent", "args": ["--destination=ingest", "--ingest-url=https://ingest.shop.example:8443", "--ingest-ca-file=/etc/ca.crt", "--settle=60s"]}]}}}}]}
JSON
cat >"$fake/ns-cronjobs.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme-rbac-sync"}, "spec": {"schedule": "*/10 * * * *"}}]}
JSON
cat >"$fake/ns-jobs.json" <<JSON
{"items": [
  {"metadata": {"namespace": "setdrift", "name": "acme-rbac-sync-1", "uid": "j1", "ownerReferences": [{"kind": "CronJob", "name": "acme-rbac-sync"}]},
   "status": {"startTime": "$now", "completionTime": "$now", "succeeded": 1}},
  {"metadata": {"namespace": "setdrift", "name": "acme-rbac-sync-2", "uid": "j2", "ownerReferences": [{"kind": "CronJob", "name": "acme-rbac-sync"}]},
   "status": {"startTime": "$now", "succeeded": 0}},
  {"metadata": {"namespace": "setdrift", "name": "acme-rbac-install", "uid": "j3"}, "status": {"startTime": "$now", "completionTime": "$now", "succeeded": 1}},
  {"metadata": {"namespace": "setdrift", "name": "acme-old", "uid": "j0"}, "status": {"startTime": "2020-01-01T00:00:00Z", "completionTime": "2020-01-01T00:01:00Z"}}]}
JSON
cat >"$fake/ns-serviceaccounts.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}}, {"metadata": {"namespace": "setdrift", "name": "default"}}]}
JSON
cat >"$fake/clusterroles.json" <<'JSON'
{"items": [
  {"metadata": {"name": "acme", "labels": {"app.kubernetes.io/name": "setdrift-agent"}},
   "rules": [{"apiGroups": [""], "resources": ["pods", "services"], "verbs": ["get", "list", "watch"]},
             {"apiGroups": ["apps"], "resources": ["deployments"], "verbs": ["list"]},
             {"apiGroups": [""], "resources": ["pods"], "verbs": ["get"]},
             {"apiGroups": ["*"], "resources": ["leases"], "verbs": ["get"]},
             {"apiGroups": ["argoproj.io"], "resources": ["*"], "verbs": ["list"]},
             {"nonResourceURLs": ["/version"], "verbs": ["get"]}]},
  {"metadata": {"name": "shop-admin"}, "rules": [{"apiGroups": ["*"], "resources": ["*"], "verbs": ["*"]}]}]}
JSON
cat >"$fake/clusterrolebindings.json" <<'JSON'
{"items": [
  {"metadata": {"name": "acme"}, "roleRef": {"kind": "ClusterRole", "name": "acme"}, "subjects": [{"kind": "ServiceAccount", "namespace": "setdrift", "name": "acme"}]},
  {"metadata": {"name": "shop-admin"}, "roleRef": {"kind": "ClusterRole", "name": "shop-admin"}, "subjects": [{"kind": "User", "name": "shop"}]}]}
JSON
cat >"$fake/roles.json" <<'JSON'
{"items": [
  {"metadata": {"namespace": "shop", "name": "setdrift-reads", "labels": {"app.kubernetes.io/name": "setdrift-agent"}}, "rules": [{"apiGroups": [""], "resources": ["configmaps"], "verbs": ["get"]}]},
  {"metadata": {"namespace": "shop", "name": "web"}, "rules": [{"apiGroups": [""], "resources": ["secrets"], "verbs": ["get"]}]}]}
JSON
cat >"$fake/rolebindings.json" <<'JSON'
{"items": [{"metadata": {"namespace": "shop", "name": "acme-reads"}, "roleRef": {"kind": "Role", "name": "setdrift-reads"},
  "subjects": [{"kind": "ServiceAccount", "namespace": "setdrift", "name": "acme"}]}]}
JSON
cat >"$fake/ns-networkpolicies.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"policyTypes": ["Egress"],
  "egress": [{"to": [{"ipBlock": {"cidr": "10.0.0.1/32"}}], "ports": [{"port": 443}]}]}}]}
JSON
cat >"$fake/ns-persistentvolumeclaims.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme-buffer"}, "spec": {"resources": {"requests": {"storage": "314Mi"}}}}]}
JSON
cat >"$fake/ns-configmaps.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "kube-root-ca.crt"}, "data": {"ca.crt": "x"}},
  {"metadata": {"namespace": "setdrift", "name": "acme-keys"}, "data": {"keys.json": "{}"}}]}
JSON
cat >"$fake/priorityclasses.json" <<'JSON'
{"items": [{"metadata": {"name": "acme", "annotations": {"meta.helm.sh/release-namespace": "setdrift"}}}, {"metadata": {"name": "system-node-critical"}}]}
JSON
# the table kubectl prints for Secrets, NAME TYPE DATA AGE
printf 'setdrift-agent-enrollment   Opaque   1   5m\nsh.helm.release.v1.acme.v1   helm.sh/release.v1   1   5m\n' >"$fake/secrets.txt"
printf 'acme-7d9   agent   12m   40Mi\nacme-7d9   gatekeeper   3m   20Mi\n' >"$fake/top.txt"
echo 11111111-aaaa-bbbb-cccc-000000000001 >"$fake/uid"
touch "$fake/metrics"

fp() { "$here/footprint.sh" "$@"; }
budget=$tmp/budget.yaml
# stamp takes a number of seconds and prints a run folder's time, so each run folder is named as e2e_keep_dir names one
stamp() { printf '20261229T1200%02dZ' "$1"; }
# run_once takes a run folder name and a budget, begins, marks, waits for samples and ends, and gives back end's status
run_once() {
  local keep=$tmp/runs/$1
  FOOTPRINT_BUDGET=$2
  export FOOTPRINT_BUDGET
  fp begin --context kind-shop --namespaces setdrift,setdrift-agent --keep "$keep" --cloud kind --cluster sd-footprint-1229120000 2>/dev/null
  fp mark after-install --keep "$keep" 2>/dev/null
  sleep 3
  fp end --keep "$keep" 2>"$tmp/end.err"
}
t() { jq -e "$1" "$tmp/runs/$run/footprint.json"; }

say "a run within budget"
printf '# limits\npods: 3\nrequests_cpu_m: 1000   # millicores\nrbac_rules: 100\ncloud_resources: 0\nservice_accounts: 10\n' >"$budget"
run=kind-unit-$(stamp 1)
r1=$run
rc=0
run_once "$run" "$budget" || rc=$?
expect "end passes within budget" test "$rc" = 0
expect "one running pod, two containers and an init container" t '.totals.pods == 1 and .totals.containers == 2 and .totals.init_containers == 1'
expect "the finished Job's pod is counted apart, not in requests" t '.totals.finished_pods == 1 and (.workloads.finished_pods[0].name == "acme-rbac-sync-1-x2")'
expect "requests take the larger of the init container and the rest, plus the pod's overhead" t '.totals.requests_cpu_m == 210 and .totals.requests_memory_mib == 208'
expect "limits take the same rule, 1 CPU and 1 GiB plus the overhead" t '.totals.limits_cpu_m == 1010 and .totals.limits_memory_mib == 1040'
expect "restarts are counted" t '.totals.restarts == 1'
expect "only SetDrift's ClusterRole, and the Role bound to its ServiceAccount" t '.totals.cluster_roles == 1 and .totals.roles == 1 and ([.rbac.clusterRoles[].name] == ["acme"])'
expect "the other namespace's own Role is left out" t '[.rbac.roles[].name] == ["shop/setdrift-reads"]'
expect "each resource once, whatever its verbs; a CRD group and a * apart" t '.totals.rbac_rules == 7 and .totals.rbac_resources == 5 and .totals.rbac_custom_groups == 1 and .totals.rbac_wildcards == 1'
expect "the custom group is argoproj.io, and * isn't one" t '.rbac.custom_groups == ["argoproj.io"]'
expect "bindings: SetDrift's ClusterRoleBinding and RoleBinding" t '.totals.bindings == 2'
expect "jobs: the CronJob's two runs and the install Job during the test, not the old one" t '.totals.job_runs == 3 and .totals.install_job_runs == 1 and .totals.cronjobs == 1'
expect "CronJob runs an hour count over at least an hour" t '.totals.cronjob_runs_per_hour == 2'
expect "usage is sampled, peak 15m and 60 MiB" t '.usage.measured and .usage.samples >= 1 and .totals.usage_cpu_peak_m == 15 and .totals.usage_memory_peak_mib == 60'
expect "Secrets are counted, never read, Helm's history apart" t '.totals.secrets == 1 and .totals.helm_release_secrets == 1 and (.objects.secrets | keys) == ["count", "names", "types"]'
expect "kubectl was never asked for a Secret as an object" sh -c "! grep -E 'get secrets? .*-o' '$fake/calls'"
expect "kube-root-ca.crt isn't counted as SetDrift's ConfigMap" t '.totals.configmaps == 1'
expect "the PriorityClass of the release is counted, not the cluster's" t '.totals.priority_classes == 1'
expect "the claim's storage is counted" t '.totals.pvcs == 1 and .totals.pvc_storage_mib == 314'
expect "egress comes from the allowed flags only, not the CA file" t '.egress.config == ["destination=ingest", "ingest-url=https://ingest.shop.example:8443"]'
expect "registry reads off, each image says why" t '.totals.images == 2 and (.images_skipped | length) == 2'
expect "the agent's image is read by the digest the node pulled" t '.images["ghcr.io/setdrift/agent:v0.6.1"].ref == "ghcr.io/setdrift/agent@sha256:aa"'
expect "no cloud resources" t '.totals.cloud_resources == 0'
expect "run.json and footprint.json name the kind of run, the cluster and its UID" t '.run_kind == "kind-unit" and .cluster == "sd-footprint-1229120000" and .cluster_uid == "11111111-aaaa-bbbb-cccc-000000000001"'
expect "report.md has the table" grep -q '^| Pods | 1 | 3 | - |' "$tmp/runs/$run/report.md"
expect "no earlier run to diff with" jq -e '.previous == null' "$tmp/runs/$run/footprint-diff.json"
expect "the raw lists are gone" sh -c "! ls -d '$tmp'/runs/$run/footprint/raw-* 2>/dev/null"
expect "the sampler stopped" sh -c "! kill -0 \$(cat '$tmp/runs/$run/footprint/sampler.pid') 2>/dev/null"

say "a breach, and a warning at 80%"
printf 'pods: 0\nrequests_cpu_m: 100\nrbac_rules: 8\ncontainers: 2\nnot_measured_here: 1\n' >"$budget"
rc=0
FOOTPRINT_BUDGET=$budget fp check --keep "$tmp/runs/$r1" 2>"$tmp/check.err" || rc=$?
expect "check fails on a breach" test "$rc" = 1
expect "it lists each item over" sh -c "grep -q 'OVER BUDGET: pods is 1' '$tmp/check.err' && grep -q 'OVER BUDGET: requests_cpu_m is 210' '$tmp/check.err'"
expect "an item at 80% or more warns" grep -q 'WARNING: rbac_rules is 7, 88% of its budget of 8' "$tmp/check.err"
expect "an item at its budget warns, not fails" grep -q 'WARNING: containers is 2, 100%' "$tmp/check.err"
expect "an item nothing measured is named" grep -q 'nothing measured this run: not_measured_here' "$tmp/check.err"
printf 'pods: one\n' >"$budget"
expect "a budget line that isn't a number stops the check" sh -c "! FOOTPRINT_BUDGET='$budget' '$here/footprint.sh' check --keep '$tmp/runs/$r1'"

say "a second run of the same kind diffs with the first, one of another kind doesn't"
printf 'pods: 3\n' >"$budget"
run=kind-other-$(stamp 2)
run_once "$run" "$budget" || true
expect "a run of another kind has no earlier run to diff with" jq -e '.previous == null' "$tmp/runs/$run/footprint-diff.json"
sleep 1
jq '.items[0].spec.containers += [{"name": "sync", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "10m"}}}]' "$fake/ns-pods.json" >"$fake/p" && mv "$fake/p" "$fake/ns-pods.json"
run=kind-unit-$(stamp 3)
rc=0
run_once "$run" "$budget" || rc=$?
expect "the second run passes" test "$rc" = 0
expect "footprint-diff.json names the first run of its kind, not the other kind's" jq -e --arg r "$r1/footprint.json" '.previous | endswith($r)' "$tmp/runs/$run/footprint-diff.json"
expect "it shows the containers grew from 2 to 3" jq -e '.changes.containers == [2, 3]' "$tmp/runs/$run/footprint-diff.json"
expect "report.md says what grew" grep -q 'Grew since the last kind-unit run: .*containers 2 to 3' "$tmp/runs/$run/report.md"

say "no metrics API, and a LoadBalancer"
rm -f "$fake/metrics"
printf '{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"type": "LoadBalancer"}}]}\n' >"$fake/ns-services.json"
run=kind-unit-$(stamp 4)
rc=0
run_once "$run" "$budget" || rc=$?
expect "a cloud resource fails the run even with no budget line for it" test "$rc" = 1
expect "it names the LoadBalancer" grep -q 'SetDrift made cloud resources: Service setdrift/acme (LoadBalancer)' "$tmp/end.err"
expect "usage isn't measured, with the reason" t '(.usage.measured | not) and (.usage.note | test("no metrics API")) and (.totals | has("usage_cpu_peak_m") | not)'
rm -f "$fake/ns-services.json"

say "an API that's down at the end"
run=gke-$(stamp 5)
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud gke 2>/dev/null
touch "$fake/down"
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || true
rm -f "$fake/down"
expect "end still writes footprint.json from the earlier inventories" t '.inventories == ["begin"] and .totals.pods == 1'
expect "and says why" grep -q "the API doesn't answer" "$tmp/end.err"

say "an API that answers /readyz and fails everything else, slowly"
for wait in 1 30; do
  run=aks-$(stamp $((5 + wait % 10)))
  fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud aks 2>/dev/null
  echo "$wait" >"$fake/hang"
  calls_before=$(wc -l <"$fake/calls")
  t0=$(date +%s)
  FOOTPRINT_END_SECONDS=8 FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || true
  took=$(($(date +%s) - t0))
  rm -f "$fake/hang"
  expect "with calls failing after ${wait}s, end returns within its 8 second deadline and a little ($took s)" test "$took" -le 20
  expect "and measures from the earlier inventories" t '.inventories == ["begin"] and .totals.pods == 1'
  expect "end tried each call once, no retries" test "$(tail -n +$((calls_before + 1)) "$fake/calls" | grep -c '^get clusterroles -o json')" -le 1
  expect "and leaves no raw folder or half an inventory" sh -c "! ls '$tmp/runs/$run/footprint/' | grep -Eq '^raw-|\.part$|inventory-end'"
done

say "a reduce that fails"
cp "$fake/namespaces.json" "$fake/namespaces.ok"
echo '{"items": [' >"$fake/namespaces.json"
rc=0
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-broken 2>/dev/null || rc=$?
mv "$fake/namespaces.ok" "$fake/namespaces.json"
expect "begin fails" test "$rc" != 0
expect "and remembers no folder" test ! -f "$tmp/runs/footprint-current-setdrift-e2e-broken"
expect "and leaves no raw folder" sh -c "! ls -d '$tmp'/runs/eks-footprint-*/footprint/raw-* 2>/dev/null"
rm -rf "$tmp"/runs/eks-footprint-*

say "auto folders by cluster, and an end with no begin"
expect "an end with no begin passes and says so" sh -c "'$here/footprint.sh' end --keep '$tmp/runs/none' 2>&1 | grep -q 'no footprint begun'"
expect "an end by a cluster with no begin passes and says so" sh -c "'$here/footprint.sh' end --cluster setdrift-e2e-none 2>&1 | grep -q 'no footprint begun'"
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-137 2>/dev/null
auto=$(cat "$tmp/runs/footprint-current-setdrift-e2e-137")
expect "begin --keep auto makes an eks-footprint folder, remembered by the cluster's name" test -d "$auto/footprint"
expect "a second begin on the same cluster goes on with the first" sh -c "'$here/footprint.sh' begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-137 2>&1 | grep -q 'already measuring setdrift-e2e-137'"
expect "and keeps its folder" test "$(cat "$tmp/runs/footprint-current-setdrift-e2e-137")" = "$auto"
echo 11111111-aaaa-bbbb-cccc-000000000002 >"$fake/uid"
sleep 1
# the output goes to a file first, a grep -q on a pipe would stop footprint.sh at its next line
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-137 2>"$tmp/begin.err" || true
expect "a begin on a new cluster of the same name doesn't join the old one" grep -q 'measured another cluster' "$tmp/begin.err"
auto2=$(cat "$tmp/runs/footprint-current-setdrift-e2e-137")
expect "it starts a folder of its own" test "$auto2" != "$auto"
expect "with the new cluster's UID" jq -e '.cluster_uid == "11111111-aaaa-bbbb-cccc-000000000002"' "$auto2/footprint/run.json"
expect "and the old sampler stops" sh -c "sleep 3; ! kill -0 \$(cat '$auto/footprint/sampler.pid') 2>/dev/null"
FOOTPRINT_BUDGET=$budget fp end --cluster setdrift-e2e-137 2>/dev/null || true
expect "end --cluster finds it and writes footprint.json" test -s "$auto2/footprint.json"
expect "and forgets it" test ! -f "$tmp/runs/footprint-current-setdrift-e2e-137"
printf '0\n' >"$auto/footprint/sampler.pid"
echo "$auto" >"$tmp/runs/footprint-current-setdrift-e2e-137"
echo 11111111-aaaa-bbbb-cccc-000000000001 >"$fake/uid"
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-137 2>"$tmp/begin.err" || true
expect "a sampler pid of 0 never reads as alive, so begin starts again" sh -c "! grep -q 'already measuring' '$tmp/begin.err' && grep -q 'measuring SetDrift' '$tmp/begin.err'"
FOOTPRINT_BUDGET=$budget fp end --cluster setdrift-e2e-137 2>/dev/null || true

((fails == 0)) || { say "$fails failed"; exit 1; }
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
