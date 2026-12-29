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
ns=""
if [[ $1 == -n ]]; then ns=$2; shift 2; fi
case "$*" in
  "get --raw /apis/metrics.k8s.io/v1beta1") [[ -f $FAKE_DIR/metrics ]] && echo '{}' || { echo 'Error from server (NotFound)' >&2; exit 1; } ;;
  "get --raw /readyz") [[ ! -f $FAKE_DIR/down ]] || { echo 'connection refused' >&2; exit 1; } ;;
  "api-resources --namespaced -o name") printf 'pods\nconfigmaps\n' ;;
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
  "spec": {"nodeName": "node-1",
    "initContainers": [{"name": "init", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "200m", "memory": "32Mi"}}}],
    "containers": [
      {"name": "agent", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "50m", "memory": "128Mi"}, "limits": {"memory": "512Mi"}}},
      {"name": "gatekeeper", "image": "ghcr.io/setdrift/gatekeeper:v0.2.0", "resources": {"requests": {"cpu": "20m", "memory": "64Mi"}, "limits": {"cpu": "1", "memory": "0.5Gi"}}}]},
  "status": {"phase": "Running", "containerStatuses": [{"name": "agent", "restartCount": 1, "imageID": "ghcr.io/setdrift/agent@sha256:aa"}]}}]}
JSON
cat >"$fake/ns-deployments.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"template": {"spec": {"containers": [
  {"name": "agent", "args": ["--destination=ingest", "--ingest-url=https://ingest.shop.example:8443", "--settle=60s"]}]}}}}]}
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
touch "$fake/metrics"

fp() { "$here/footprint.sh" "$@"; }
budget=$tmp/budget.yaml
# run_once takes a run folder name and a budget, begins, marks, waits for samples and ends, and gives back end's status
run_once() {
  local keep=$tmp/runs/$1
  FOOTPRINT_BUDGET=$2
  export FOOTPRINT_BUDGET
  fp begin --context kind-shop --namespaces setdrift,setdrift-agent --keep "$keep" --cloud kind 2>/dev/null
  fp mark after-install --keep "$keep" 2>/dev/null
  sleep 3
  fp end --keep "$keep" 2>"$tmp/end.err"
}
t() { jq -e "$1" "$tmp/runs/$run/footprint.json"; }

say "a run within budget"
printf '# limits\npods: 3\nrequests_cpu_m: 1000   # millicores\nrbac_rules: 100\ncloud_resources: 0\nservice_accounts: 10\n' >"$budget"
run=r1
rc=0
run_once r1 "$budget" || rc=$?
expect "end passes within budget" test "$rc" = 0
expect "one pod, two containers and an init container" t '.totals.pods == 1 and .totals.containers == 2 and .totals.init_containers == 1'
expect "requests take the larger of the init container and the rest, as the scheduler does" t '.totals.requests_cpu_m == 200 and .totals.requests_memory_mib == 192'
expect "limits sum the containers, 1 CPU and 1 GiB" t '.totals.limits_cpu_m == 1000 and .totals.limits_memory_mib == 1024'
expect "restarts are counted" t '.totals.restarts == 1'
expect "only SetDrift's ClusterRole, and the Role bound to its ServiceAccount" t '.totals.cluster_roles == 1 and .totals.roles == 1 and ([.rbac.clusterRoles[].name] == ["acme"])'
expect "the other namespace's own Role is left out" t '[.rbac.roles[].name] == ["shop/setdrift-reads"]'
expect "rules and resources are counted, a CRD's group apart" t '.totals.rbac_rules == 5 and .totals.rbac_resources == 5 and .totals.rbac_custom_groups == 1'
expect "bindings: SetDrift's ClusterRoleBinding and RoleBinding" t '.totals.bindings == 2'
expect "jobs: the two runs during the test, not the old one" t '.totals.job_runs == 2 and .totals.cronjobs == 1 and .totals.cronjob_runs_per_hour > 0'
expect "usage is sampled, peak 15m and 60 MiB" t '.usage.measured and .usage.samples >= 1 and .totals.usage_cpu_peak_m == 15 and .totals.usage_memory_peak_mib == 60'
expect "Secrets are counted, never read, Helm's history apart" t '.totals.secrets == 1 and .totals.helm_release_secrets == 1 and (.objects.secrets | keys) == ["count", "names", "types"]'
expect "kubectl was never asked for a Secret as an object" sh -c "! grep -E 'get secrets? .*-o' '$fake/calls'"
expect "kube-root-ca.crt isn't counted as SetDrift's ConfigMap" t '.totals.configmaps == 1'
expect "the PriorityClass of the release is counted, not the cluster's" t '.totals.priority_classes == 1'
expect "the claim's storage is counted" t '.totals.pvcs == 1 and .totals.pvc_storage_mib == 314'
expect "egress comes from the flags" t '.egress.config == ["destination=ingest", "ingest-url=https://ingest.shop.example:8443"]'
expect "registry reads off, each image says why" t '.totals.images == 2 and (.images_skipped | length) == 2'
expect "the agent's image is read by the digest the node pulled" t '.images["ghcr.io/setdrift/agent:v0.6.1"].ref == "ghcr.io/setdrift/agent@sha256:aa"'
expect "no cloud resources" t '.totals.cloud_resources == 0'
expect "report.md has the table" grep -q '^| Pods | 1 | 3 | - |' "$tmp/runs/r1/report.md"
expect "no earlier run to diff with" jq -e '.previous == null' "$tmp/runs/r1/footprint-diff.json"
expect "the raw lists are gone" sh -c "! ls -d '$tmp'/runs/r1/footprint/raw-* 2>/dev/null"
expect "the sampler stopped" sh -c "! kill -0 \$(cat '$tmp/runs/r1/footprint/sampler.pid') 2>/dev/null"

say "a breach, and a warning at 80%"
printf 'pods: 0\nrequests_cpu_m: 100\nrbac_rules: 6\ncontainers: 2\nnot_measured_here: 1\n' >"$budget"
rc=0
FOOTPRINT_BUDGET=$budget fp check --keep "$tmp/runs/r1" 2>"$tmp/check.err" || rc=$?
expect "check fails on a breach" test "$rc" = 1
expect "it lists each item over" sh -c "grep -q 'OVER BUDGET: pods is 1' '$tmp/check.err' && grep -q 'OVER BUDGET: requests_cpu_m is 200' '$tmp/check.err'"
expect "an item at 80% or more warns" grep -q 'WARNING: rbac_rules is 5, 83% of its budget of 6' "$tmp/check.err"
expect "an item at its budget warns, not fails" grep -q 'WARNING: containers is 2, 100%' "$tmp/check.err"
expect "an item nothing measured is named" grep -q 'nothing measured this run: not_measured_here' "$tmp/check.err"
printf 'pods: one\n' >"$budget"
expect "a budget line that isn't a number stops the check" sh -c "! FOOTPRINT_BUDGET='$budget' '$here/footprint.sh' check --keep '$tmp/runs/r1'"

say "a second run diffs with the first, and grows"
sleep 1
jq '.items[0].spec.containers += [{"name": "sync", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "10m"}}}]' "$fake/ns-pods.json" >"$fake/p" && mv "$fake/p" "$fake/ns-pods.json"
printf 'pods: 3\n' >"$budget"
run=r2
rc=0
run_once r2 "$budget" || rc=$?
expect "the second run passes" test "$rc" = 0
expect "footprint-diff.json names the first run" jq -e '.previous | endswith("r1/footprint.json")' "$tmp/runs/r2/footprint-diff.json"
expect "it shows the containers grew from 2 to 3" jq -e '.changes.containers == [2, 3]' "$tmp/runs/r2/footprint-diff.json"
expect "report.md says what grew" grep -q 'Grew since the last kind run: .*containers 2 to 3' "$tmp/runs/r2/report.md"

say "no metrics API, and a LoadBalancer"
rm -f "$fake/metrics"
printf '{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"type": "LoadBalancer"}}]}\n' >"$fake/ns-services.json"
run=r3
rc=0
run_once r3 "$budget" || rc=$?
expect "a cloud resource fails the run even with no budget line for it" test "$rc" = 1
expect "it names the LoadBalancer" grep -q 'SetDrift made cloud resources: Service setdrift/acme (LoadBalancer)' "$tmp/end.err"
expect "usage isn't measured, with the reason" t '(.usage.measured | not) and (.usage.note | test("no metrics API")) and (.totals | has("usage_cpu_peak_m") | not)'
rm -f "$fake/ns-services.json"

say "an API that's down at the end"
run=r4
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/r4" --cloud gke 2>/dev/null
touch "$fake/down"
rc=0
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/r4" 2>"$tmp/end.err" || rc=$?
rm -f "$fake/down"
expect "end still writes footprint.json from the earlier inventories" t '.inventories == ["begin"] and .totals.pods == 1'
expect "and says why" grep -q "the API doesn't answer" "$tmp/end.err"

say "auto folders and an end with no begin"
expect "an end with no begin passes and says so" sh -c "'$here/footprint.sh' end --keep '$tmp/runs/none' 2>&1 | grep -q 'no footprint begun'"
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks 2>/dev/null
auto=$(cat "$tmp/runs/footprint-current-eks")
expect "begin --keep auto makes an eks-footprint folder" test -d "$auto/footprint"
expect "a second begin --keep auto goes on with the first" sh -c "'$here/footprint.sh' begin --context kind-shop --namespaces setdrift --keep auto --cloud eks 2>&1 | grep -q 'already measuring eks'"
expect "and keeps its folder" test "$(cat "$tmp/runs/footprint-current-eks")" = "$auto"
FOOTPRINT_BUDGET=$budget fp end --cloud eks 2>/dev/null || true
expect "end --cloud eks finds it and writes footprint.json" test -s "$auto/footprint.json"
expect "and forgets it" test ! -f "$tmp/runs/footprint-current-eks"

((fails == 0)) || { say "$fails failed"; exit 1; }
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
