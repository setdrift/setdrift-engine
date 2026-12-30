#!/usr/bin/env bash
# holds the cluster side of the ground-truth runner, sourced by run.sh, applying, waiting for probes and cleaning up by the run's label and namespaces
# every object it applies carries setdrift.io/e2e-run=<run> and sits in a namespace starting sd-gt-<run>-, so cleanup and the sweep find only the run's
# it runs on the bash 3.2 macOS ships, so no associative arrays or mapfile
#
# the caller sets gt (the comparer binary), gt_run (the run's id), gt_work (the run folder) and gt_lib (this folder), and sources ../e2e-lib.sh first for say and retry

gt_label=setdrift.io/e2e-run

# gt_read takes words for what is read and a command, and prints the command's JSON, failing and saying what it couldnt read
# when the command fails or answers nothing that is JSON, so a read that failed is never taken as a value
gt_read() {
  local what=$1 out
  shift
  if ! out=$(gt_cli "$@") || ! jq -es 'length > 0 and .[0] != null' >/dev/null 2>&1 <<<"$out"; then
    say "couldnt read $what"
    return 1
  fi
  printf '%s\n' "$out"
}

# gt_cli takes a command, like kubectl or a cloud's CLI, and runs it with its stderr appended to a raw log under a line naming it and its exit code
# the log is raw/cli.log, or the raw file gt_cli_log names, which a caller like gt_probe sets so a probe's raw file holds what its CLIs said
# what a CLI says can hold a cluster's or a cloud's values, so a failure says on stderr only the command's name, its exit code and the log's path
# that holds wherever stderr goes, a terminal, a pipe or a file such as a run's whole log under nohup or CI, the CLI's words reach the log alone
# its stdout is the caller's, and a call cut by e2e_deadline still says it was stopped
gt_cli() {
  local what=${1##*/} tmp rc=0 log=${gt_cli_log:-$gt_work/raw/cli.log} limit
  local -a ps
  [[ $what == e2e_deadline ]] && what=${2##*/}
  tmp=$(gt_raw "$what") || { say "FAILED: $what, the raw folder for its output couldnt be made"; return 1; }
  # the command's stderr reaches the file through the redactor, see e2e_redact_stream in e2e-lib.sh, its stdout stays the caller's
  { { set +e; "$@"; } 2>&1 >&3 3>&- | e2e_redact_stream >"$tmp"; ps=("${PIPESTATUS[@]}"); } 3>&1 || true
  rc=${ps[0]:-1}
  (umask 077 && { echo "--- $what exited $rc"; cat "$tmp"; } >>"$log")
  if ((rc == 124 || rc == 137)); then
    # e2e_deadline's own message names the limit it gave the call
    limit=$(sed -n 's/.*took over \([0-9][0-9]*\)s and was stopped.*/\1/p' "$tmp" | tail -1)
    if [[ -n $limit ]]; then limit="${limit}s"; else limit="its deadline"; fi
    say "FAILED: $what took over $limit and was stopped, its output is in $log"
  elif ((rc != 0)); then
    say "$what exited $rc, its output is in $log"
  fi
  rm -f "$tmp"
  return "$rc"
}

# gt_ref takes a cloud resource's id, adds it to raw/ids.log and prints words naming it there, for a message that cant show the id
# an id like an ARN or an Azure resource id names the account or subscription
gt_ref() {
  local log=$gt_work/raw/ids.log n
  (umask 077 && mkdir -p "$gt_work/raw" && chmod 700 "$gt_work/raw" && printf '%s\n' "$1" >>"$log") || { echo "an id the raw folder couldnt keep"; return 0; }
  n=$(wc -l <"$log" | tr -d ' ')
  echo "line $n of $log"
}

# gt_new_run prints a new run id, the time to the minute and 4 random hex digits, 12 characters,
# so two runs started in one minute share an id, and so each other's namespaces, once in 65536 times, not once in 256
gt_new_run() { echo "$(date -u +%m%d%H%M)$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')"; }

# gt_raw takes a name and prints a new file in the run folder's raw, readable by the user alone, for what kubectl or a cloud's CLI said
# that output can hold an object's values, so nothing prints it, only its path, see e2e_raw_tidy in e2e-lib.sh for how long the file stays
gt_raw() {
  (umask 077 && mkdir -p "$gt_work/raw") || return 1
  chmod 700 "$gt_work/raw" || return 1
  mktemp "$gt_work/raw/${1//[^a-z0-9-]/-}.XXXXXX"
}

# gt_kc takes a kubeconfig file and kubectl arguments and runs kubectl on that cluster, with retries on the transient errors e2e-lib.sh knows
gt_kc() {
  local kubeconfig=$1
  shift
  retry kube "${E2E_RETRY_SECONDS:-300}" -- kubectl --kubeconfig "$kubeconfig" --request-timeout=60s "$@"
}

# gt_ns_make takes a kubeconfig and a namespace and makes the namespace with the run's label, refusing one outside the run
gt_ns_make() {
  local kubeconfig=$1 ns=$2
  [[ $ns == sd-gt-$gt_run-* ]] || { say "REFUSED: $ns isnt a namespace of run $gt_run"; return 1; }
  printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels:\n    %s: %s\n' "$ns" "$gt_label" "$gt_run" |
    gt_kc "$kubeconfig" apply -f - >/dev/null
}

# gt_apply takes a kubeconfig, a namespace and a manifest file and applies it in the namespace with the run's label
# objects of the manifest name no namespace, so kubectl puts them in the one given
gt_apply() {
  local kubeconfig=$1 ns=$2 file=$3
  gt_ns_make "$kubeconfig" "$ns" || return 1
  gt_kc "$kubeconfig" -n "$ns" apply -f "$file" >/dev/null || return 1
  gt_kc "$kubeconfig" -n "$ns" label -f "$file" "$gt_label=$gt_run" --overwrite >/dev/null
}

# gt_apply_overlay takes a kubeconfig, a translation directory, the source namespace and the run's namespace on the target
# it renders the overlay with kubectl kustomize, moves it into the run's namespace with gt renamespace, and applies it server-side as translate's README says
gt_apply_overlay() {
  local kubeconfig=$1 dir=$2 from=$3 to=$4 rendered
  rendered=$gt_work/$(basename "$to").overlay.yaml
  kubectl kustomize "$dir" | "$gt" renamespace --from "$from" --to "$to" --run "$gt_run" --of "$dir" >"$rendered" || return 1
  gt_ns_make "$kubeconfig" "$to" || return 1
  gt_kc "$kubeconfig" apply --server-side -f "$rendered" >/dev/null
}

# gt_versions takes a kubeconfig and prints the cluster's version and its load balancer controller's image tag as a JSON object, recorded with every fact
gt_versions() {
  local kubeconfig=$1 v deps kv lbc
  v=$(gt_read "the cluster's version" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s version -o json) || return 1
  kv=$(jq -er '.serverVersion.gitVersion' <<<"$v") || { say "couldnt read the cluster's version, the answer names none"; return 1; }
  deps=$(gt_read "the cluster's Deployments, for the load balancer controller's version" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get deploy -A -o json) || return 1
  lbc=$(jq -er '[.items | .[] | .spec.template.spec.containers[].image | select(test("aws-load-balancer-controller(:|@|$)"))][0] // ""
    | split("@")[0] | . as $r | (rindex(":") // -1) as $c | (rindex("/") // -1) as $s | if $c > $s then $r[$c + 1:] else "none" end' <<<"$deps") ||
    { say "couldnt read the cluster's Deployments, the answer lists none"; return 1; }
  jq -cn --arg kv "$kv" --arg lbc "$lbc" '{kubernetes: $kv, "aws-load-balancer-controller": $lbc}'
}

# gt_probe takes the cloud, probe, kubeconfig, namespace, object, deadline in seconds, out file, case, side, run key and the case's manifest
# it calls probe_<probe>, from lib/probe-<cloud>.sh or this file, every 15 seconds until it prints a fact or the deadline passes
# a deadline that passes writes a fact with the error and the namespace's events in the run folder, never a blind retry
# what the probe and kubectl said goes to raw/probes.log, and the last try's to a raw file the fact names, never into the fact's words
gt_probe() {
  local cloud=$1 probe=$2 kubeconfig=$3 ns=$4 object=$5 deadline=$6 out=$7 id=$8 side=$9 key=${10} manifest=${11}
  local fn=probe_${probe//-/_} start raw versions='{}' err log
  start=$(date +%s)
  err=$(gt_raw "probe-$probe") || return 1
  log=$gt_work/raw/probes.log
  while :; do
    # invoking the cloud's probe, it prints the raw answers as one JSON object when what it reads is ready, and fails while it isnt
    # the cloud's probes come in a subshell, so the three clouds' probe_ functions of one name never meet
    : >"$err"
    # the redirect sits inside, on an assignment bash applies it only after the substitution ran
    # gt_cli_log sends what the probe's CLIs say to the probe's raw file too, see gt_cli
    if versions=$(exec 2>>"$err"; gt_cli_log=$err; gt_versions "$kubeconfig") && raw=$(
      exec 2>>"$err"
      gt_cli_log=$err
      # shellcheck source=/dev/null
      source "$gt_lib/probe-$cloud.sh" && "$fn" "$kubeconfig" "$ns" "$object" "$manifest"
    ) && { jq -es 'length == 1 and (.[0] | type == "object" and length > 0)' >/dev/null 2>&1 <<<"$raw" || { say "the $probe probe printed no answer" 2>>"$err"; false; }; }; then
      (umask 077 && cat "$err" >>"$log")
      rm -f "$err"
      (umask 077 && jq -cn --arg case "$id" --arg side "$side" --arg run "$key" --arg cloud "$cloud" --arg probe "$probe" --argjson raw "$raw" --argjson v "$versions" \
        '{case: $case, side: $side, run: $run, cloud: $cloud, probe: $probe, raw: $raw, versions: $v}' >"$out")
      return 0
    fi
    (umask 077 && cat "$err" >>"$log")
    if (($(date +%s) - start >= deadline)); then
      # the last try's own words say what it couldnt read or what wasnt there yet, kept in its raw file, which the fact and the terminal only name
      say "the $probe probe of $id ($side) passed its deadline of $deadline seconds, its last try's output is in $err"
      (umask 077 && kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get events -o wide >"$out.events" 2>&1) || true
      (umask 077 && jq -cn --arg case "$id" --arg side "$side" --arg run "$key" --arg cloud "$cloud" --arg probe "$probe" --argjson v "${versions:-null}" \
        --arg e "deadline of $deadline seconds passed, the last try's output is in $err, events in $out.events" \
        '{case: $case, side: $side, run: $run, cloud: $cloud, probe: $probe, raw: {}, versions: $v, error: $e}' >"$out")
      return 1
    fi
    sleep 15
  done
}

# gt_object_json takes a kubeconfig, a namespace and kind/name and prints the object as JSON, failing when it isnt there
gt_object_json() { gt_read "$3 in $2" kubectl --kubeconfig "$1" --request-timeout=60s -n "$2" get "$3" -o json; }

# gt_lb_ready takes a Service or Ingress as JSON and succeeds when its status has an address
gt_lb_ready() { jq -e '(.status.loadBalancer.ingress // []) | length > 0' >/dev/null <<<"$1" || { say "it has no load balancer address yet"; return 1; }; }

# probe_kind_served takes a kubeconfig, namespace, object and the case's manifest and dry-runs the manifest server-side
# the manifest is the source's, so on a target it shows whether the target's API serves the kind at all
# a dry-run that didnt run keeps kubectl's output in a raw file and names it, since that output can hold the object's values
probe_kind_served() {
  local kubeconfig=$1 ns=$2 manifest=$4 out rc=0 keep
  out=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" apply --dry-run=server -f "$manifest" 2>&1) || rc=$?
  # a failure is an answer only when it says the kind isnt served or a webhook refused the object, any other is a dry-run that didnt run
  ((rc == 0)) || [[ $out == *"no matches for kind"* || $out == *"ensure CRDs are installed first"* || ($out == *"admission webhook"* && $out == *"denied the request"*) ]] || {
    keep=$(gt_raw dry-run) && printf '%s\n' "$out" >"$keep"
    say "couldnt dry-run the manifest on the cluster, kubectl exited $rc, its output is in ${keep:-no file}"
    return 1
  }
  jq -cn --argjson rc "$rc" --arg out "$out" '{dry_run_exit: $rc, dry_run_output: $out}'
}

# probe_finalizer takes a kubeconfig, namespace and object, deletes the object, waits 30 seconds and says whether it stayed
# it then takes the finalizers off, so cleanup never waits on an object the probe left terminating
probe_finalizer() {
  local kubeconfig=$1 ns=$2 object=$3 present=false left
  kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get "$object" >/dev/null || { say "couldnt read $object in $ns"; return 1; }
  kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" delete "$object" --wait=false >/dev/null || { say "couldnt delete $object in $ns"; return 1; }
  sleep 30
  # only a read that succeeds says it went
  left=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get "$object" --ignore-not-found -o name) ||
    { say "couldnt read whether $object in $ns is still there after its delete"; return 1; }
  if [[ -n $left ]]; then
    present=true
    kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" patch "$object" --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null ||
      say "couldnt take the finalizers off $object, the cleanup tries again"
  fi
  jq -cn --argjson p "$present" '{present_after_delete: $p}'
}

# probe_ingress_class takes a kubeconfig, namespace and an Ingress and prints the Ingress and the cluster's IngressClasses
probe_ingress_class() {
  local kubeconfig=$1 ns=$2 object=$3 ing classes
  ing=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  classes=$(gt_read "the cluster's IngressClasses" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get ingressclass -o json) || return 1
  jq -cn --argjson ingress "$ing" --argjson c "$classes" '{ingress: $ingress, ingressclasses: $c}'
}

# probe_components takes a kubeconfig and prints the cluster's Deployments, which hold the controllers' images
probe_components() {
  local deps
  deps=$(gt_read "the cluster's Deployments" kubectl --kubeconfig "$1" --request-timeout=60s get deploy -A -o json) || return 1
  jq -c '{deployments: {items: [.items | .[] | {spec: {template: {spec: {containers: [.spec.template.spec.containers[] | {image}]}}}}]}}' <<<"$deps" ||
    { say "couldnt read the cluster's Deployments, the answer lists none"; return 1; }
}

# gt_ns_delete takes a kubeconfig and a namespace of the run and deletes it, waiting until its gone, refusing any other namespace
# what kubectl says goes to a raw file a failure names, kept, and removed when the delete went well
gt_ns_delete() {
  local kubeconfig=$1 ns=$2 out err
  [[ $ns == sd-gt-$gt_run-* ]] || { say "REFUSED: $ns isnt a namespace of run $gt_run"; return 1; }
  err=$(gt_raw "delete-$ns") || return 1
  # clearing finalizers the cases put on their own ConfigMaps, which would hold the namespace terminating, a failed read fails the delete
  out=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get configmap -o name 2>>"$err") || {
    say "FAILED: couldnt read the ConfigMaps of $ns, kubectl's output is in $err"
    return 1
  }
  local o
  for o in $out; do
    kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" patch "$o" --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null 2>>"$err" || {
      say "FAILED: couldnt clear the finalizers of $o in $ns, kubectl's output is in $err"
      return 1
    }
  done
  kubectl --kubeconfig "$kubeconfig" --request-timeout=60s delete ns "$ns" --ignore-not-found --wait=false >/dev/null 2>>"$err" ||
    { say "FAILED: couldnt delete $ns, kubectl's output is in $err"; return 1; }
  kubectl --kubeconfig "$kubeconfig" --request-timeout=60s wait --for=delete "ns/$ns" --timeout="$("$gt" deadline --delete load-balancer)s" >/dev/null 2>&1 || true
  # checking its gone with a read that must succeed, an error, like a lost connection, is never read as gone
  out=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get ns "$ns" --ignore-not-found -o name 2>>"$err") || {
    say "FAILED: couldnt read whether $ns is gone, kubectl's output is in $err"
    return 1
  }
  rm -f "$err"
  [[ -z $out ]] || { say "FAILED: $ns is still there after its delete deadline"; return 1; }
}

# gt_record takes a kubeconfig, a namespace of the run and the record file, and adds what the sweep needs once the namespace is gone
# the uid and addresses of each load balancer Service, which Azure and GKE name its parts and security rules by,
# and the names GKE wrote on each Ingress by kind, like its url map, never its static ip, which can be an address the user reserved
# it fails when the namespace cant be read, so a failed read never leaves the sweep blind
gt_record() {
  local kubeconfig=$1 ns=$2 record=$3 out err
  err=$(gt_raw "record-$ns") || return 1
  out=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get services,ingresses -o json 2>"$err") || {
    say "FAILED: couldnt read the Services and Ingresses of $ns to record them, kubectl's output is in $err"
    return 1
  }
  rm -f "$err"
  jq -r '.items[] | if .kind == "Service" then select(.spec.type == "LoadBalancer")
      | "uid \(.metadata.uid)", ((.status.loadBalancer.ingress // [])[] | select(.ip) | "ip \(.ip)")
    else (.metadata.annotations // {}) | to_entries[]
      | select(.key | test("^ingress\\.kubernetes\\.io/(https-)?(url-map|target-proxy|forwarding-rule)$"))
      | "name \(.key | sub("^ingress\\.kubernetes\\.io/(https-)?"; "")) \(.value)" end' <<<"$out" >>"$record"
}

# gt_cleanup_cluster takes a kubeconfig and deletes the run's namespaces left on that cluster, never another
# the namespaces go by the run's label, each checked against the run's prefix first, and a list that cant be read fails, never counts as clean
gt_cleanup_cluster() {
  local kubeconfig=$1 record=$2 ns list fails=0 err
  err=$(gt_raw cleanup) || return 1
  list=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get ns -l "$gt_label=$gt_run" -o jsonpath='{.items[*].metadata.name}' 2>>"$err") || {
    say "FAILED: couldnt list the namespaces of run $gt_run on $kubeconfig, kubectl's output is in $err"
    return 1
  }
  for ns in $list; do
    [[ $ns == sd-gt-$gt_run-* ]] || { say "REFUSED: $ns carries the run's label but isnt its namespace"; fails=$((fails + 1)); continue; }
    # a namespace is deleted only once what it holds is recorded, the sweep finds the cloud's resources by that record
    gt_record "$kubeconfig" "$ns" "$record" || { say "FAILED: couldnt record namespace $ns, so it isnt deleted"; fails=$((fails + 1)); continue; }
    gt_ns_delete "$kubeconfig" "$ns" || { say "FAILED: namespace $ns didnt go"; fails=$((fails + 1)); }
  done
  # listing the run's namespaces again, so one the run made while this ran, or one that didnt go, isnt missed
  list=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get ns -l "$gt_label=$gt_run" -o name 2>>"$err") || {
    say "FAILED: couldnt list the namespaces of run $gt_run on $kubeconfig again, kubectl's output is in $err"
    return 1
  }
  rm -f "$err"
  [[ -z $list ]] || { say "FAILED: run $gt_run still has $(tr '\n' ' ' <<<"$list")on $kubeconfig"; fails=$((fails + 1)); }
  ((fails == 0))
}

# gt_locked takes a lock folder and a command, and runs the command only while it holds the lock, giving back 2 when another holds it
# the command runs in a subshell, so however it ends, a failed read or an arithmetic error included, the lock is given back
gt_locked() {
  local lock=$1 rc=0
  shift
  mkdir "$lock" 2>/dev/null || return 2
  ("$@") || rc=$?
  rmdir "$lock" 2>/dev/null || { say "FAILED: couldnt give the lock $lock back"; return 1; }
  return "$rc"
}

# gt_count takes a folder and prints how many files it holds, one a slot or a vCPU, failing when the folder isnt there
# it reads no file, so one given back while it counts is just not counted
gt_count() {
  local f n=0
  [[ -d $1 ]] || { say "FAILED: $1 isnt there to count"; return 1; }
  for f in "$1"/*; do [[ -f $f ]] && n=$((n + 1)); done
  echo "$n"
}

# gt_take takes a lock folder, a wait in seconds, the case's key, what it waits for, and a command that takes it under the lock,
# the command giving back 0 taken, 3 no room yet, anything else failed
# it tries every 5 seconds until the command takes it, and fails at once when the command fails, or once the wait is over
gt_take() {
  local lock=$1 wait=$2 key=$3 what=$4 rc end
  shift 4
  end=$(($(date +%s) + wait))
  while :; do
    rc=0
    gt_locked "$lock" "$@" || rc=$?
    case $rc in
      0) return 0 ;;
      2 | 3) ;;
      *) return 1 ;;
    esac
    (($(date +%s) < end)) || { say "FAILED: $key waited $wait seconds for $what"; return 1; }
    sleep 5
  done
}

# gt_slots_take takes the case's key and the clouds of each load balancer it builds, one word each, and waits until each cloud has room
# a cloud has room for GT_MAX_LB_<CLOUD> load balancers of the run at once, 10 by default, the design's GCP cap, and the slots are taken all at once under a lock
# it waits GT_SLOT_WAIT seconds at most, an hour by default, then fails, so a slot never given back never hangs the run
gt_slots_take() {
  local key=$1 c n cap w
  shift
  mkdir -p "$gt_work/slots" || return 1
  for c in aws azure gcp; do
    n=0
    for w in "$@"; do [[ $w == "$c" ]] && n=$((n + 1)); done
    ((n == 0)) && continue
    cap=$(gt_slot_cap "$c") || return 1
    ((n > cap)) && { say "FAILED: $key builds $n load balancers on $c, over its cap of $cap"; return 1; }
    mkdir -p "$gt_work/slots/$c" || return 1
  done
  gt_take "$gt_work/slots/.lock" "${GT_SLOT_WAIT:-3600}" "$key" "load balancer slots" gt_slots_try "$key" "$@"
}

# gt_slots_try takes the case's key and its clouds, and takes the slots if every cloud has room, run under the lock by gt_slots_take
gt_slots_try() {
  local key=$1 c n w used
  shift
  for c in aws azure gcp; do
    n=0
    for w in "$@"; do [[ $w == "$c" ]] && n=$((n + 1)); done
    ((n == 0)) && continue
    used=$(gt_count "$gt_work/slots/$c") || return 1
    ((used + n <= $(gt_slot_cap "$c"))) || return 3
  done
  n=0
  for w in "$@"; do n=$((n + 1)); : >"$gt_work/slots/$w/${key//[^a-z0-9]/-}.$n" || return 1; done
}

# the GCP trial runs at most 8 vCPUs at once
gt_gcp_vcpu_cap=8

# gt_vcpu_take takes the case's key, the vCPUs it adds on GCP and the vCPUs free under the trial's cap, and waits until they fit,
# so GCP work that would go over the cap runs one at a time, across every lane, it fails at once when the case cant fit even alone
# each vCPU is a file, taken under the lock and given back by deleting it, as the slots are, so no count is ever read back from a file
# it waits GT_SLOT_WAIT seconds at most, as gt_slots_take does
gt_vcpu_take() {
  local key=$1 n=$2 free=$3
  ((n <= free)) || { say "FAILED: $key needs $n vCPUs on GCP, and only $free are free under the trial's cap of $gt_gcp_vcpu_cap"; return 1; }
  mkdir -p "$gt_work/vcpu" || return 1
  gt_take "$gt_work/vcpu/.lock" "${GT_SLOT_WAIT:-3600}" "$key" "$n vCPUs on GCP" gt_vcpu_try "$key" "$n" "$free"
}

# gt_vcpu_try takes the case's key, its vCPUs and the free vCPUs, and takes them if they fit, run under the lock by gt_vcpu_take
gt_vcpu_try() {
  local key=$1 n=$2 free=$3 used i
  used=$(gt_count "$gt_work/vcpu") || return 1
  ((used + n <= free)) || return 3
  for ((i = 1; i <= n; i++)); do : >"$gt_work/vcpu/${key//[^a-z0-9]/-}.$i" || return 1; done
}

# gt_vcpu_give takes the case's key and gives its vCPUs back
gt_vcpu_give() { find "$gt_work/vcpu" -type f -name "${1//[^a-z0-9]/-}.*" -delete 2>/dev/null || true; }

# gt_slot_cap takes a cloud and prints how many load balancers of the run it may hold at once, failing on a cap that isnt a positive whole number
gt_slot_cap() {
  local var cap
  var=GT_MAX_LB_$(tr '[:lower:]' '[:upper:]' <<<"$1")
  cap=${!var:-10}
  [[ $cap =~ ^[1-9][0-9]*$ ]] || { say "REFUSED: $var is $cap, it must be a positive whole number"; return 1; }
  echo "$cap"
}

# gt_slots_reset clears the slots, at the start of a run, so a run id used again never starts with an ended runs slots
gt_slots_reset() { rm -rf "$gt_work/slots" "$gt_work/vcpu"; }

# gt_slots_give takes the case's key and gives its slots back
gt_slots_give() { find "$gt_work/slots" -type f -name "${1//[^a-z0-9]/-}.*" -delete 2>/dev/null || true; }

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
