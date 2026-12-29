#!/usr/bin/env bash
# measures SetDrift's footprint on a cluster through an e2e run: what it runs, asks for and uses, its images, RBAC and other objects,
# where it sends data and that it makes no cloud resources, then checks it all against footprint-budget.yaml
#
#   footprint.sh begin --context <context> --namespaces <ns,ns> --keep <run folder> --cloud <eks|aks|gke|kind>   takes the first inventory and starts sampling
#   footprint.sh mark <label> --keep <run folder>    takes another inventory, like after-install
#   footprint.sh end --keep <run folder>             stops sampling, takes the last inventory, writes footprint.json and checks the budget
#   footprint.sh check --keep <run folder>           checks an existing footprint.json against the budget again
#
# begin with --keep auto makes a run folder named <cloud>-footprint-<time> and remembers it, so a later mark or end needs only --cloud, as the EKS make targets do
# end writes footprint.json and footprint-diff.json, the diff with the last footprint.json kept for the same cloud, into the run folder,
# and adds a short table to report.md there; it exits 1 when an item is over its budget, and warns at 80%
#
# the namespaces are the release namespaces, setdrift and setdrift-agent in the e2e runs; cluster-scoped objects count when SetDrift's labels,
# a Helm release in one of those namespaces, a setdrift name or a binding to a SetDrift ServiceAccount mark them
# usage comes from the metrics API (metrics-server) every FOOTPRINT_INTERVAL seconds (30); without it the run notes that and goes on
# a Secret is only ever listed as a table, names and types, never read as an object, so no value reaches this script
# FOOTPRINT_BUDGET names another budget file, FOOTPRINT_MAX_HOURS stops a sampler nobody ended (6), FOOTPRINT_NO_REGISTRY=1 skips the image size reads
# it only reads the cluster, and reads registries only for manifests, never layers
set -euo pipefail

fp_here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fp_root=$(cd "$fp_here/../.." && pwd)
# sourcing e2e-lib.sh for say and retry
# shellcheck source=e2e-lib.sh
source "$fp_here/e2e-lib.sh"
fp_cache=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e}

fp_usage() {
  sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

# fp_k takes kubectl arguments and runs them against the run's context, retried on transient API errors for up to a minute
fp_k() { E2E_RETRY_FIRST_PAUSE=${E2E_RETRY_FIRST_PAUSE:-5} retry kube 60 -- kubectl --context "$fp_context" --request-timeout=60s "$@"; }

# fp_list takes a file and kubectl get arguments and writes the list they print, or an empty list when the kind isn't served, like admission policies on an old cluster
fp_list() {
  local out=$1
  shift
  fp_k get "$@" -o json >"$out" 2>/dev/null || echo '{"items":[]}' >"$out"
}

# fp_collect takes a label and writes inventory-<label>.json, everything SetDrift has on the cluster now
fp_collect() {
  local label=$1 raw ns kind kinds cloudkinds
  raw=$fp_dir/raw-$label
  rm -rf "$raw"
  mkdir -p "$raw"
  fp_list "$raw/namespaces.json" namespaces
  for kind in clusterroles clusterrolebindings customresourcedefinitions validatingwebhookconfigurations mutatingwebhookconfigurations \
    validatingadmissionpolicies validatingadmissionpolicybindings priorityclasses persistentvolumes nodes; do
    fp_list "$raw/$kind.json" "$kind"
  done
  mv "$raw/customresourcedefinitions.json" "$raw/crds.json"
  mv "$raw/persistentvolumes.json" "$raw/pvs.json"
  # Roles and RoleBindings in every namespace, since SetDrift could grant itself reads beyond its own namespace
  fp_list "$raw/roles.json" roles -A
  fp_list "$raw/rolebindings.json" rolebindings -A
  kinds="pods deployments statefulsets daemonsets jobs cronjobs serviceaccounts networkpolicies persistentvolumeclaims configmaps services ingresses leases"
  # the kinds of the cloud operators (ACK, Config Connector, Azure Service Operator), whose objects in SetDrift's namespaces would be cloud resources
  cloudkinds=$(fp_k api-resources --namespaced -o name 2>/dev/null | grep -E '\.(services\.k8s\.aws|cnrm\.cloud\.google\.com|azure\.com)$' | paste -sd, - || true)
  : >"$raw/secrets.txt"
  for kind in $kinds cloudoperators; do : >"$raw/ns-$kind.parts"; done
  for ns in ${fp_namespaces//,/ }; do
    fp_k get namespace "$ns" >/dev/null 2>&1 || continue
    for kind in $kinds; do
      fp_k -n "$ns" get "$kind" -o json 2>/dev/null >>"$raw/ns-$kind.parts" || true
    done
    [[ -z $cloudkinds ]] || fp_k -n "$ns" get "$cloudkinds" -o json 2>/dev/null >>"$raw/ns-cloudoperators.parts" || true
    # the table kubectl prints, NAME TYPE DATA AGE, with the namespace in front; the table carries no values
    fp_k -n "$ns" get secrets --no-headers 2>/dev/null | awk -v ns="$ns" '{print ns, $1, $2}' >>"$raw/secrets.txt" || true
  done
  for kind in $kinds cloudoperators; do
    jq -s '{items: (map(.items // []) | add // [])}' "$raw/ns-$kind.parts" >"$raw/ns-$kind.json"
    rm -f "$raw/ns-$kind.parts"
  done
  # checking if the cluster serves the metrics API, if so usage can be sampled
  if fp_k get --raw /apis/metrics.k8s.io/v1beta1 >/dev/null 2>&1; then touch "$raw/metrics-api"; fi
  python3 -I "$fp_here/footprint.py" reduce "$raw" "$label" "$fp_namespaces" "$fp_dir/inventory-$label.json"
  # the raw lists go once reduced, they hold ConfigMap data and pod specs nobody needs kept
  rm -rf "$raw"
}

# fp_sample runs until end touches the stop file or FOOTPRINT_MAX_HOURS pass, writing each SetDrift container's usage and every Job it sees
fp_sample() {
  local deadline t ns slept
  deadline=$(($(date +%s) + ${FOOTPRINT_MAX_HOURS:-6} * 3600))
  while [[ ! -f $fp_dir/stop ]] && (($(date +%s) < deadline)); do
    t=$(date +%s)
    for ns in ${fp_namespaces//,/ }; do
      kubectl --context "$fp_context" --request-timeout=30s top pod -n "$ns" --containers --no-headers 2>/dev/null |
        awk -v t="$t" -v ns="$ns" 'NF == 4 {print t, ns, $1, $2, $3, $4}' >>"$fp_dir/samples.txt" || true
      kubectl --context "$fp_context" --request-timeout=30s -n "$ns" get jobs -o json 2>/dev/null | jq -c '.items[] | {
          uid: .metadata.uid, name: (.metadata.namespace + "/" + .metadata.name),
          cronjob: ([.metadata.ownerReferences[]? | select(.kind == "CronJob") | .name][0] // ""),
          start: (.status.startTime // null | if . then fromdateiso8601 else null end),
          end: (.status.completionTime // null | if . then fromdateiso8601 else null end),
          succeeded: (.status.succeeded // 0), failed: (.status.failed // 0)}' >>"$fp_dir/jobs.jsonl" 2>/dev/null || true
    done
    slept=0
    while ((slept < ${FOOTPRINT_INTERVAL:-30})) && [[ ! -f $fp_dir/stop ]]; do
      sleep 1
      slept=$((slept + 1))
    done
  done
}

# fp_load reads the settings begin wrote into the footprint folder
fp_load() {
  [[ -f $fp_dir/run.env ]] || return 1
  # shellcheck source=/dev/null
  source "$fp_dir/run.env"
}

fp_stop_sampler() {
  local pid
  touch "$fp_dir/stop"
  pid=$(cat "$fp_dir/sampler.pid" 2>/dev/null || true)
  [[ -n $pid ]] || return 0
  # the sampler sees the stop file within a second or two, a kill covers one stuck in a kubectl call
  for _ in 1 2 3 4 5; do kill -0 "$pid" 2>/dev/null || return 0; sleep 1; done
  kill "$pid" 2>/dev/null || true
}

cmd=${1:-}
[[ -n $cmd ]] || fp_usage
shift
label=""
if [[ $cmd == mark ]]; then
  label=${1:?mark takes a label, like after-install}
  shift
fi
fp_context="" fp_namespaces="" fp_keep="" fp_cloud=""
while (($#)); do
  case $1 in
    --context) fp_context=$2 ;;
    --namespaces) fp_namespaces=$2 ;;
    --keep) fp_keep=$2 ;;
    --cloud) fp_cloud=$2 ;;
    *) fp_usage ;;
  esac
  shift 2
done
# the run folder begin made with --keep auto, remembered per cloud for the commands after it
fp_pointer=$fp_cache/footprint-current-${fp_cloud:-none}
if [[ -z $fp_keep && -n $fp_cloud && $cmd != begin && -f $fp_pointer ]]; then fp_keep=$(cat "$fp_pointer"); fi
budget=${FOOTPRINT_BUDGET:-$fp_here/footprint-budget.yaml}

case $cmd in
  begin)
    [[ -n $fp_context && -n $fp_namespaces && -n $fp_keep && -n $fp_cloud ]] || fp_usage
    # checking if a footprint begun with --keep auto still samples, if so it goes on, since make e2e-ready runs before each EKS step
    if [[ $fp_keep == auto && -f $fp_pointer ]] && kill -0 "$(cat "$(cat "$fp_pointer")/footprint/sampler.pid" 2>/dev/null || echo 0)" 2>/dev/null; then
      say "footprint: already measuring $fp_cloud in $(cat "$fp_pointer")"
      exit 0
    fi
    if [[ $fp_keep == auto ]]; then
      fp_keep=$fp_cache/$fp_cloud-footprint-$(date -u +%Y%m%dT%H%M%SZ)
      mkdir -p "$fp_cache"
      echo "$fp_keep" >"$fp_pointer"
    fi
    fp_dir=$fp_keep/footprint
    mkdir -p "$fp_dir"
    rm -f "$fp_dir/stop"
    printf 'fp_context=%q\nfp_namespaces=%q\nfp_cloud=%q\n' "$fp_context" "$fp_namespaces" "$fp_cloud" >"$fp_dir/run.env"
    printf '{"cloud": "%s", "context": "%s", "commit": "%s", "started": %s}\n' "$fp_cloud" "$fp_context" \
      "$(git -C "$fp_root" rev-parse --short HEAD 2>/dev/null || true)" "$(date +%s)" >"$fp_dir/run.json"
    say "footprint: measuring SetDrift in $fp_namespaces on $fp_context, kept in $fp_keep"
    fp_collect begin
    nohup "$0" sample --keep "$fp_keep" >/dev/null 2>&1 &
    echo $! >"$fp_dir/sampler.pid"
    ;;
  sample)
    fp_dir=$fp_keep/footprint
    fp_load
    fp_sample
    ;;
  mark)
    fp_dir=$fp_keep/footprint
    fp_load || { say "footprint: no footprint begun in $fp_keep, skipping mark $label"; exit 0; }
    say "footprint: inventory $label"
    fp_collect "$label"
    ;;
  end | check)
    [[ -n $fp_keep ]] || fp_usage
    fp_dir=$fp_keep/footprint
    fp_load || { say "footprint: no footprint begun in $fp_keep, nothing to measure"; exit 0; }
    if [[ $cmd == end ]]; then
      fp_stop_sampler
      # checking if the API answers, if not the footprint is made from the earlier inventories, so a broken cluster never holds up its teardown
      if kubectl --context "$fp_context" --request-timeout=20s get --raw /readyz >/dev/null 2>&1; then
        fp_collect end
      else
        say "footprint: the API doesn't answer, measuring from the earlier inventories"
      fi
      python3 -I "$fp_here/footprint.py" aggregate "$fp_dir" "$fp_keep/footprint.json"
      [[ ! -f $fp_pointer ]] || [[ $(cat "$fp_pointer") != "$fp_keep" ]] || rm -f "$fp_pointer"
    fi
    rc=0
    python3 -I "$fp_here/footprint.py" check "$fp_keep/footprint.json" "$budget" "$(dirname "$fp_keep")" "$fp_keep/report.md" "$fp_keep/footprint-diff.json" || rc=$?
    ((rc == 0)) && say "footprint: within budget, footprint.json in $fp_keep" || say "footprint: OVER BUDGET, see $fp_keep/report.md"
    exit "$rc"
    ;;
  *) fp_usage ;;
esac

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
