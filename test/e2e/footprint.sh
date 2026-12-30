#!/usr/bin/env bash
# measures SetDrift's footprint on a cluster through an e2e run: what it runs, asks for and uses, its images, RBAC and other objects,
# where it sends data and that it makes no cloud resources, then checks it all against footprint-budget.yaml
#
#   footprint.sh begin --context <context> --namespaces <ns,ns> --keep <run folder> --cloud <eks|aks|gke|kind> [--cluster <name>]   first inventory, then sampling
#   footprint.sh mark <label> --keep <run folder>    takes another inventory, like after-install
#   footprint.sh end --keep <run folder>             stops sampling, takes the last inventory, writes footprint.json and checks the budget
#   footprint.sh check --keep <run folder>           checks an existing footprint.json against the budget again
#   footprint.sh leftovers --keep <run folder> [--namespaces <ns,ns>]   after an uninstall and its cleanup, finds anything of SetDrift's still on the cluster
#
# begin with --keep auto makes a run folder named <cloud>-footprint-<time> and remembers it by cluster, so a later mark or end needs only --cluster, as the EKS make targets do
# end writes footprint.json and footprint-diff.json, the diff with the last footprint.json kept for the same cloud, kind of run and cluster, into the run folder,
# and adds a short table to report.md there; it exits 1 when an item is over its budget, a SetDrift container was OOMKilled or the budget file is wrong,
# and warns at 80%; a measurement that fails or a check that crashes is only a warning, never a failure, so it can't fail a run or hold up its teardown
#
# the namespaces are the release namespaces, setdrift and setdrift-agent in the e2e runs; cluster-scoped objects count when SetDrift's labels,
# a Helm release in one of those namespaces, a setdrift name or a binding to a SetDrift ServiceAccount mark them
# usage comes from the metrics API (metrics-server) every FOOTPRINT_INTERVAL seconds (30); without it the run notes that and goes on
# a Secret is only ever listed as kubectl's table cut to namespace, name and type, never read as an object, so no value or annotation reaches a file
# end's inventory and the registry reads are best effort, one try per call, and stop at FOOTPRINT_END_SECONDS (120), so a sick cluster never holds up its teardown
# FOOTPRINT_BUDGET names another budget file, FOOTPRINT_MAX_HOURS stops a sampler nobody ended (6), FOOTPRINT_UNREACHABLE_SECONDS stops one whose cluster
# hasn't answered that long (600), FOOTPRINT_NO_REGISTRY=1 skips the image size reads
# it only reads the cluster, and reads registries only for manifests, never layers
set -euo pipefail

fp_here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fp_root=$(cd "$fp_here/../.." && pwd)
# sourcing e2e-lib.sh for say and retry
# shellcheck source=e2e-lib.sh
source "$fp_here/e2e-lib.sh"
fp_cache=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e}
# the raw folder being filled, removed however the script ends, since it holds ConfigMap data and pod specs
fp_raw=""
# set when end or check fails on purpose, a breach or a budget file it can't use
fp_breach=""
# fp_cleanup removes it and keeps the script's status, a crash on an unset variable still exits non-zero
# except for end and check, where anything but a breach is a measurement error, a warning that never fails the run
fp_cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  [[ -z $fp_raw ]] || rm -rf "$fp_raw"
  if [[ ${cmd:-} == end || ${cmd:-} == check ]] && ((rc != 0)) && [[ -z $fp_breach ]]; then
    say "footprint: WARNING: the measurement stopped with an error (status $rc), the footprint wasn't checked, the run goes on"
    rc=0
  fi
  exit "$rc"
}
trap fp_cleanup EXIT
# fp_exit takes a status and ends the script there on purpose
fp_exit() {
  e2e_done=1
  exit "$1"
}

fp_usage() {
  sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

# fp_k takes kubectl arguments and runs them against the run's context
# retried on transient API errors for up to a minute, or with FP_QUICK set, as end does, tried once with a 10 second timeout
fp_k() {
  if [[ -n ${FP_QUICK:-} ]]; then
    kubectl --context "$fp_context" --request-timeout=10s "$@"
  else
    E2E_RETRY_FIRST_PAUSE=${E2E_RETRY_FIRST_PAUSE:-5} retry kube 60 -- kubectl --context "$fp_context" --request-timeout=60s "$@"
  fi
}

# fp_kill_tree takes a pid and stops it and every process under it, children first held still so none starts another
fp_kill_tree() {
  local pid=$1 child
  kill -STOP "$pid" 2>/dev/null || return 0
  for child in $(pgrep -P "$pid" 2>/dev/null); do fp_kill_tree "$child"; done
  kill -TERM "$pid" 2>/dev/null || true
  kill -CONT "$pid" 2>/dev/null || true
}

# fp_list takes a file and kubectl get arguments and writes the list they print, or an empty list when the kind isn't served, like admission policies on an old cluster
fp_list() {
  local out=$1
  shift
  fp_k get "$@" -o json >"$out" 2>/dev/null || echo '{"items":[]}' >"$out"
}

# fp_list_meta takes a file and kubectl get arguments and writes the list they print cut to what the leftovers check reads:
# each object's kind, name, namespace, labels, owners and Helm annotations, a binding's subjects and a volume's claim, never data or a spec
fp_list_meta() {
  local out=$1
  shift
  fp_k get "$@" -o json 2>/dev/null | jq '{items: [.items[] | {kind, metadata: (.metadata | {name, namespace, labels, ownerReferences,
      annotations: ((.annotations // {}) | with_entries(select(.key | startswith("meta.helm.sh/"))))}),
    subjects, roleRef, spec: (if .kind == "PersistentVolume" then {claimRef: .spec.claimRef, csi: {driver: .spec.csi.driver}} else null end)}]}' >"$out" ||
    echo '{"items":[]}' >"$out"
}

# fp_leftovers takes a label and the namespaces just uninstalled and records what of SetDrift's is still anywhere on the cluster in leftovers.jsonl
fp_leftovers() {
  local label=$1 scope=$2 raw kind sel rc=0
  raw=$fp_dir/raw-$label
  fp_raw=$raw
  rm -rf "$raw"
  mkdir -p "$raw"
  fp_list "$raw/namespaces.json" namespaces
  for kind in jobs cronjobs pods configmaps serviceaccounts roles rolebindings persistentvolumeclaims networkpolicies deployments statefulsets daemonsets services leases; do
    fp_list_meta "$raw/all-$kind.json" "$kind" -A
  done
  for kind in clusterroles clusterrolebindings validatingwebhookconfigurations mutatingwebhookconfigurations validatingadmissionpolicies \
    validatingadmissionpolicybindings customresourcedefinitions priorityclasses persistentvolumes; do
    fp_list_meta "$raw/all-$kind.json" "$kind"
  done
  # Secrets as kubectl's table only, as in fp_collect: every one's namespace, name and type, then again for each SetDrift label, so a label marks it
  fp_k get secrets -A --no-headers 2>/dev/null | awk '{print $1, $2, $3}' >"$raw/secrets.txt" || true
  : >"$raw/secrets-labeled.txt"
  for sel in 'app.kubernetes.io/name in (setdrift-agent,setdrift-gatekeeper,setdrift-cloud-reader)' 'app.kubernetes.io/part-of=setdrift'; do
    fp_k get secrets -A --no-headers -l "$sel" 2>/dev/null | awk '{print $1, $2, $3}' >>"$raw/secrets-labeled.txt" || true
  done
  python3 -I "$fp_here/footprint.py" leftovers "$raw" "$label" "$scope" "$fp_namespaces" "$fp_dir/leftovers.jsonl" || rc=$?
  rm -rf "$raw"
  fp_raw=""
  return "$rc"
}

# fp_collect takes a label and writes inventory-<label>.json, everything SetDrift has on the cluster now
fp_collect() {
  local label=$1 raw ns kind kinds cloudkinds
  raw=$fp_dir/raw-$label
  fp_raw=$raw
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
    # Secrets are read as the table kubectl prints by default, NAME TYPE DATA AGE, which the API server builds and which holds no data field,
    # never with -o, --sort-by or --show-labels, any of which asks for more of the object; the table's rows come with each Secret's metadata,
    # annotations included, which stays in kubectl's memory and is never printed; awk keeps only the namespace, name and type, so nothing else reaches a file
    fp_k -n "$ns" get secrets --no-headers 2>/dev/null | awk -v ns="$ns" '{print ns, $1, $2}' >>"$raw/secrets.txt" || true
  done
  for kind in $kinds cloudoperators; do
    jq -s '{items: (map(.items // []) | add // [])}' "$raw/ns-$kind.parts" >"$raw/ns-$kind.json"
    rm -f "$raw/ns-$kind.parts"
  done
  # CPU throttling from the kubelet's cAdvisor counters on each node running a SetDrift pod, only the two CFS counters of SetDrift's namespaces kept
  local node nsre
  nsre=$(tr ',' '|' <<<"$fp_namespaces")
  : >"$raw/cadvisor.txt"
  for node in $(jq -r '[.items[].spec.nodeName // empty] | unique | .[]' "$raw/ns-pods.json"); do
    fp_k get --raw "/api/v1/nodes/$node/proxy/metrics/cadvisor" 2>/dev/null | grep -E '^container_cpu_cfs_(throttled_)?periods_total\{' |
      grep -E "namespace=\"($nsre)\"" >>"$raw/cadvisor.txt" || true
  done
  # checking if the cluster serves the metrics API, if so usage can be sampled
  if fp_k get --raw /apis/metrics.k8s.io/v1beta1 >/dev/null 2>&1; then touch "$raw/metrics-api"; fi
  local rc=0
  python3 -I "$fp_here/footprint.py" reduce "$raw" "$label" "$fp_namespaces" "$fp_dir/inventory-$label.json" || rc=$?
  # the raw lists go once reduced, or once reduce failed, they hold ConfigMap data and pod specs nobody needs kept
  rm -rf "$raw"
  fp_raw=""
  return "$rc"
}

# fp_end_inventory takes the last inventory in the background and waits for it until the end's deadline, a Unix time
# on the deadline it stops the collection and every kubectl call under it and removes what they left, so the footprint comes from the earlier inventories
fp_end_inventory() {
  local deadline=$1 pid
  (FP_QUICK=1 fp_collect end) >/dev/null 2>&1 &
  pid=$!
  while kill -0 "$pid" 2>/dev/null && (($(date +%s) < deadline)); do
    sleep 1
  done
  if kill -0 "$pid" 2>/dev/null; then
    say "footprint: the end inventory ran past its deadline, measuring from the earlier inventories"
    fp_kill_tree "$pid"
    wait "$pid" 2>/dev/null || true
    # its children may still be finishing a call, their writes land in the raw folder removed here
    rm -rf "$fp_dir/raw-end" "$fp_dir/inventory-end.json"
    return 0
  fi
  wait "$pid" 2>/dev/null || { say "footprint: the end inventory failed, measuring from the earlier inventories"; rm -rf "$fp_dir/raw-end"; }
}

# the record kept of each Job and each pod the watches see, so a Job that starts and is deleted between inventories, like a Helm hook, still counts
# shellcheck disable=SC2016 # jq's own $ stays in single quotes
fp_job_filter='select(.metadata.uid) | {uid: .metadata.uid, name: (.metadata.namespace + "/" + .metadata.name),
  cronjob: ([.metadata.ownerReferences[]? | select(.kind == "CronJob") | .name][0] // ""),
  start: (.status.startTime // null | if . then fromdateiso8601 else null end),
  end: (.status.completionTime // null | if . then fromdateiso8601 else null end),
  succeeded: (.status.succeeded // 0), failed: (.status.failed // 0)}'
fp_pod_filter='select(.metadata.uid) | {uid: .metadata.uid, name: (.metadata.namespace + "/" + .metadata.name),
  job: ([.metadata.ownerReferences[]? | select(.kind == "Job") | .name][0] // ""), phase: .status.phase,
  containers: [((.status.initContainerStatuses // []) + (.status.containerStatuses // []))[] | {name, restarts: (.restartCount // 0),
    reason: (.state.terminated.reason // ""), exitCode: (.state.terminated.exitCode // null), lastReason: (.lastState.terminated.reason // ""),
    started: (.state.terminated.startedAt // null | if . then fromdateiso8601 else null end),
    finished: (.state.terminated.finishedAt // null | if . then fromdateiso8601 else null end)}]}'

# fp_watch takes a kind, a namespace, a file and a jq filter, and writes a record of each change the API server sends until the stop file
# each watch ends after 5 minutes and starts again, so a dropped connection is picked up
fp_watch() {
  local kind=$1 ns=$2 out=$3 filter=$4
  while [[ ! -f $fp_dir/stop ]]; do
    kubectl --context "$fp_context" --request-timeout=300s -n "$ns" get "$kind" --watch -o json 2>/dev/null | jq -c --unbuffered "$filter" >>"$out" 2>/dev/null || true
    sleep 2
  done
}

# fp_sample runs until end touches the stop file, FOOTPRINT_MAX_HOURS pass or the cluster hasn't answered for FOOTPRINT_UNREACHABLE_SECONDS,
# writing each SetDrift container's usage, and, through watches, every Job and pod change
fp_sample() {
  local deadline t ns slept last_ok watchers=() w
  deadline=$(($(date +%s) + ${FOOTPRINT_MAX_HOURS:-6} * 3600))
  last_ok=$(date +%s)
  for ns in ${fp_namespaces//,/ }; do
    fp_watch jobs "$ns" "$fp_dir/jobs.jsonl" "$fp_job_filter" &
    watchers+=($!)
    fp_watch pods "$ns" "$fp_dir/pods.jsonl" "$fp_pod_filter" &
    watchers+=($!)
  done
  while [[ ! -f $fp_dir/stop ]] && (($(date +%s) < deadline)); do
    t=$(date +%s)
    if kubectl --context "$fp_context" --request-timeout=10s get --raw /readyz >/dev/null 2>&1; then
      last_ok=$t
    elif ((t - last_ok >= ${FOOTPRINT_UNREACHABLE_SECONDS:-600})); then
      echo "footprint: the cluster hasn't answered for $((t - last_ok))s, the sampler stops" >>"$fp_dir/sampler.log"
      break
    fi
    for ns in ${fp_namespaces//,/ }; do
      kubectl --context "$fp_context" --request-timeout=30s top pod -n "$ns" --containers --no-headers 2>/dev/null |
        awk -v t="$t" -v ns="$ns" 'NF == 4 {print t, ns, $1, $2, $3, $4}' >>"$fp_dir/samples.txt" || true
    done
    slept=0
    while ((slept < ${FOOTPRINT_INTERVAL:-30})) && [[ ! -f $fp_dir/stop ]]; do
      sleep 1
      slept=$((slept + 1))
    done
  done
  for w in "${watchers[@]}"; do fp_kill_tree "$w"; done
}

# fp_load reads the settings begin wrote into the footprint folder
fp_load() {
  [[ -f $fp_dir/run.env ]] || return 1
  # shellcheck source=/dev/null
  source "$fp_dir/run.env"
}

# fp_sampler_alive takes a footprint folder and succeeds when its sampler runs: the pid it recorded is a number above 1
# and that process is footprint.sh sample --keep with this folder's run folder, not another run's sampler or a reused pid
fp_sampler_alive() {
  local pid command
  pid=$(cat "$1/sampler.pid" 2>/dev/null || true)
  [[ $pid =~ ^[0-9]+$ ]] && ((pid > 1)) || return 1
  command=$(ps -ww -p "$pid" -o command= 2>/dev/null || true)
  [[ $command == *"footprint.sh sample --keep $(dirname "$1")" ]]
}

fp_stop_sampler() {
  local pid
  touch "$fp_dir/stop"
  fp_sampler_alive "$fp_dir" || return 0
  pid=$(cat "$fp_dir/sampler.pid")
  # the sampler sees the stop file within a second or two; one stuck in a kubectl call is stopped with its watches and calls
  for _ in 1 2 3 4 5; do fp_sampler_alive "$fp_dir" || return 0; sleep 1; done
  fp_kill_tree "$pid"
}

# fp_uid prints the UID of the cluster's kube-system namespace, which tells one cluster from another of the same name, or nothing after three tries
fp_uid() {
  local uid="" try
  for try in 1 2 3; do
    uid=$(kubectl --context "$fp_context" --request-timeout=20s get namespace kube-system -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
    [[ -z $uid ]] || break
    ((try == 3)) || sleep "${FP_UID_PAUSE:-2}"
  done
  echo "$uid"
}

cmd=${1:-}
[[ -n $cmd ]] || fp_usage
shift
label=""
if [[ $cmd == mark ]]; then
  label=${1:?mark takes a label, like after-install}
  shift
fi
fp_context="" fp_namespaces="" fp_keep="" fp_cloud="" fp_cluster="" fp_scope=""
while (($#)); do
  case $1 in
    --context) fp_context=$2 ;;
    --namespaces) fp_namespaces=$2 fp_scope=$2 ;;
    --keep) fp_keep=$2 ;;
    --cloud) fp_cloud=$2 ;;
    --cluster) fp_cluster=$2 ;;
    *) fp_usage ;;
  esac
  shift 2
done
fp_cluster=${fp_cluster:-$fp_context}
# the run folder begin made with --keep auto, remembered per cluster for the commands after it
fp_pointer=$fp_cache/footprint-current-${fp_cluster:-none}
if [[ -z $fp_keep && -n $fp_cluster && $cmd != begin && -f $fp_pointer ]]; then fp_keep=$(cat "$fp_pointer"); fi
budget=${FOOTPRINT_BUDGET:-$fp_here/footprint-budget.yaml}

case $cmd in
  begin)
    [[ -n $fp_context && -n $fp_namespaces && -n $fp_keep && -n $fp_cloud ]] || fp_usage
    uid=$(fp_uid)
    # checking if a footprint begun with --keep auto still samples, if so it goes on, since make e2e-ready runs before each EKS step
    # only on the same cluster: a cluster made again under the same name has another kube-system UID, and the old measurement is stopped
    if [[ $fp_keep == auto && -f $fp_pointer ]]; then
      old=$(cat "$fp_pointer")
      if fp_sampler_alive "$old/footprint"; then
        old_uid=$(jq -r '.cluster_uid // ""' "$old/footprint/run.json" 2>/dev/null || true)
        if [[ -n $uid && $old_uid == "$uid" ]]; then
          say "footprint: already measuring $fp_cluster in $old"
          fp_exit 0
        fi
        # a UID that can't be read either side can't tell the clusters apart, so the measurement going on is kept
        if [[ -z $uid || -z $old_uid ]]; then
          say "footprint: can't read $fp_cluster's UID, going on with the measurement in $old"
          fp_exit 0
        fi
        say "footprint: $old measured another cluster named $fp_cluster, stopping it and starting again"
        touch "$old/footprint/stop"
      fi
    fi
    run_kind=""
    if [[ $fp_keep == auto ]]; then
      fp_keep=$fp_cache/$fp_cloud-footprint-$(date -u +%Y%m%dT%H%M%SZ)
    fi
    # the kind of run, the run folder's name without its time, and the steps it ran, so only like runs are diffed
    run_kind=$(basename "$fp_keep" | sed -E 's/-[0-9]{8}T[0-9]{6}Z$//')${E2E_STEPS:++$(basename "${E2E_STEPS%.sh}")}
    fp_dir=$fp_keep/footprint
    mkdir -p "$fp_dir"
    rm -f "$fp_dir/stop"
    printf 'fp_context=%q\nfp_namespaces=%q\nfp_cloud=%q\nfp_cluster=%q\n' "$fp_context" "$fp_namespaces" "$fp_cloud" "$fp_cluster" >"$fp_dir/run.env"
    jq -n --arg cloud "$fp_cloud" --arg context "$fp_context" --arg cluster "$fp_cluster" --arg uid "$uid" --arg kind "$run_kind" \
      --arg commit "$(git -C "$fp_root" rev-parse --short HEAD 2>/dev/null || true)" --argjson started "$(date +%s)" \
      '{cloud: $cloud, run_kind: $kind, cluster: $cluster, cluster_uid: $uid, context: $context, commit: $commit, started: $started}' >"$fp_dir/run.json"
    say "footprint: measuring SetDrift in $fp_namespaces on $fp_context, kept in $fp_keep"
    fp_collect begin
    nohup "$0" sample --keep "$fp_keep" >/dev/null 2>&1 &
    echo $! >"$fp_dir/sampler.pid"
    # remembering the folder only now the first inventory is in and the sampler started
    if [[ $(basename "$fp_keep") == "$fp_cloud"-footprint-* ]]; then
      mkdir -p "$fp_cache"
      echo "$fp_keep" >"$fp_pointer"
    fi
    ;;
  sample)
    fp_dir=$fp_keep/footprint
    fp_load
    fp_sample
    ;;
  mark)
    [[ -n $fp_keep ]] || { say "footprint: no footprint begun for $fp_cluster, skipping mark $label"; fp_exit 0; }
    fp_dir=$fp_keep/footprint
    fp_load || { say "footprint: no footprint begun in $fp_keep, skipping mark $label"; fp_exit 0; }
    say "footprint: inventory $label"
    fp_collect "$label"
    ;;
  leftovers)
    [[ -n $fp_keep ]] || { say "footprint: no footprint begun for $fp_cluster, skipping the leftovers check"; fp_exit 0; }
    fp_dir=$fp_keep/footprint
    fp_load || { say "footprint: no footprint begun in $fp_keep, skipping the leftovers check"; fp_exit 0; }
    fp_scope=${fp_scope:-$fp_namespaces}
    say "footprint: looking for anything of SetDrift's left after uninstalling $fp_scope"
    n=$(date +%s)
    fp_leftovers "leftovers-$n" "$fp_scope"
    ;;
  end | check)
    [[ -n $fp_keep ]] || { say "footprint: no footprint begun for $fp_cluster, nothing to measure"; fp_exit 0; }
    fp_dir=$fp_keep/footprint
    fp_load || { say "footprint: no footprint begun in $fp_keep, nothing to measure"; fp_exit 0; }
    if [[ $cmd == end ]]; then
      # everything end does against the cluster and the registries, its inventory and the image size reads, stops at this deadline
      end_deadline=$(($(date +%s) + ${FOOTPRINT_END_SECONDS:-120}))
      [[ ! -f $fp_pointer ]] || [[ $(cat "$fp_pointer") != "$fp_keep" ]] || rm -f "$fp_pointer"
      fp_stop_sampler
      # checking if the API answers, if not the footprint is made from the earlier inventories, so a broken cluster never holds up its teardown
      if kubectl --context "$fp_context" --request-timeout=10s get --raw /readyz >/dev/null 2>&1; then
        fp_end_inventory "$end_deadline"
      else
        say "footprint: the API doesn't answer, measuring from the earlier inventories"
      fi
      FOOTPRINT_DEADLINE=$end_deadline python3 -I "$fp_here/footprint.py" aggregate "$fp_dir" "$fp_keep/footprint.json" || {
        say "footprint: WARNING: the footprint couldn't be put together from the inventories, it wasn't checked, the run goes on"
        fp_exit 0
      }
    fi
    rc=0
    python3 -I "$fp_here/footprint.py" check "$fp_keep/footprint.json" "$budget" "$(dirname "$fp_keep")" "$fp_keep/report.md" "$fp_keep/footprint-diff.json" || rc=$?
    case $rc in
      0) say "footprint: within budget, footprint.json in $fp_keep" ;;
      3) fp_breach=1; say "footprint: OVER BUDGET, see $fp_keep/report.md"; fp_exit 1 ;;
      4) fp_breach=1; say "footprint: the budget file $budget can't be used, see above"; fp_exit 1 ;;
      *) say "footprint: WARNING: the budget check stopped with an error (status $rc), the footprint wasn't checked, the run goes on" ;;
    esac
    fp_exit 0
    ;;
  *) fp_usage ;;
esac
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
