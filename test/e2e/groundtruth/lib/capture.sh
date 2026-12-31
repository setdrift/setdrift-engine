#!/usr/bin/env bash
# holds the ground-truth run's capture, everything that could explain a failure, written before any delete, sourced by run.sh
# a failed case is captured in gt_case_end before its namespaces go, and the run in its cleanup before any namespace is deleted or a cloud swept,
# so no failure is ever diagnosed from what was left after the teardown
# it all goes in the run folder's capture/, its manifest.json lists every item, what was read and what couldnt be, with the reason
#
# no secret value is ever written, and no raw read is ever on disk: each kubectl, cloud CLI or log read is piped straight into capture-redact send,
# which streams it to the run's one redactor, capture-redact serve, see test/e2e/redactor/serve.go, started by run.sh and holding what the run
# knows in memory only, and only the redactor writes, only what it redacted, into a new file renamed into place, so a read killed midway, by
# SIGKILL too, leaves nothing: its body never reached its end, so the redactor drops it
# a Secret is read as its name, type and key names only, never its data, env values are never read, only names, and what cant be parsed or
# judged is kept only as a placeholder saying why
# the values of the run's own Secrets are never read back from a cluster: the run learns them from what it applies, gt_cap_learn, and from what
# it planted, handed to the redactor over an inherited descriptor, held as HMACs under a key made for the run, and the redactor hides every
# value a rule took out of any read in every later read too, and in every file it wrote once the run ends
# every capture function runs its reads in a shell whose trap stops what it started however that shell ends, so no read goes on unwatched
# each read has a deadline, and the whole capture GT_CAPTURE_SECONDS, 600 by default, past it the rest is listed as not read, with why
# it runs on the bash 3.2 macOS ships, so no associative arrays or mapfile
#
# the caller sets gt_work, gt_run, gt_redact (the capture-redact binary), gt_cap_sock (its server's socket, gt_cap_serve), here, root
# and sources e2e-lib.sh and kube.sh first

gt_cap_dir() { echo "$gt_work/capture"; }

# gt_cap_begin takes the capture's deadline in seconds and sets it, making the capture folder, private to the owner
gt_cap_begin() {
  local d
  d=$(gt_cap_dir)
  mkdir -p "$d"
  chmod 700 "$d"
  gt_cap_end_at=$(($(date +%s) + ${1:-${GT_CAPTURE_SECONDS:-600}}))
}

# gt_cap_old_raw takes the e2e cache folder and removes what the capture of an earlier harness left raw in each run folder there, its capture-raw/
# and any .raw file, only in a folder that holds .setdrift-e2e-run, a run's marker, so no earlier run leaves a raw read behind
gt_cap_old_raw() {
  local r
  for r in "$1"/*/; do
    r=${r%/}
    [[ -f $r/.setdrift-e2e-run && ! -L $r/.setdrift-e2e-run && ! -L $r ]] || continue
    rm -rf "${r:?}/capture-raw" || return 1
    find "$r" -type f -name '*.raw' -exec rm -f {} + || return 1
  done
}

# gt_cap_serve takes the socket and starts the run's redactor, its stdin the lifeline held open on descriptor 9, so it ends with the run however
# the run ends, and the values the run planted, when GT_KNOWN_FD names an open descriptor, read from it, never from env or an argument
# it fails when the redactor isnt listening within 10 seconds, so no read of the run is ever tried without it
gt_cap_serve() {
  local known=() n=0
  gt_cap_sock=$1
  [[ -z ${GT_KNOWN_FD:-} ]] || known=(-known-fd "$GT_KNOWN_FD")
  exec 9> >(exec "$gt_redact" serve ${known[@]+"${known[@]}"} "$gt_cap_sock" "$gt_work" 2>>"$gt_work/redactor.log")
  [[ -z ${GT_KNOWN_FD:-} ]] || eval "exec $GT_KNOWN_FD<&-"
  while ((n++ < 100)); do
    [[ ! -S $gt_cap_sock ]] || return 0
    sleep 0.1
  done
  return 1
}

# gt_cap_unserve hides every file the redactor wrote again, with every value the run saw, ends it, and closes its lifeline
gt_cap_unserve() {
  local rc=0
  [[ -n ${gt_cap_sock:-} ]] || return 0
  "$gt_redact" stop "$gt_cap_sock" 2>>"$gt_work/redactor.log" || rc=1
  exec 9>&-
  gt_cap_sock=""
  return "$rc"
}

# gt_cap_learn takes a manifest the run applies and hands it to the redactor, which learns its Secrets' values, never written
gt_cap_learn() {
  [[ -n ${gt_cap_sock:-} ]] || return 0
  "$gt_redact" learn "$gt_cap_sock" <"$1" 2>/dev/null
}

# gt_cap_send takes a file of the run and writes stdin to it redacted, by the redactor, giving back 0 when it was judged, 3 when it couldnt be,
# its place held by a placeholder saying why, and 1 when nothing could be written
gt_cap_send() {
  "$gt_redact" send "${gt_cap_sock:-}" "$1" 2>/dev/null
}

# gt_cap_guard is the first line of each shell a capture reads in: its trap stops every process it started, however it ends, so a read the
# capture gave up on never goes on, and the redactor drops the body it never finished
gt_cap_guard() {
  trap 'gt_cap_stop_children' EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  umask 077
}

# gt_cap_stop_children stops every process the shell it runs in started
gt_cap_stop_children() {
  local me
  me=$(exec sh -c 'echo $PPID')
  pkill -TERM -P "$me" 2>/dev/null || true
}

# gt_cap_item takes a field of the manifest, a path in the capture or the run folder, ok, missing or failed, and why, and records it
gt_cap_item() {
  jq -cn --arg f "$1" --arg p "$2" --arg s "$3" --arg w "${4:-}" '{field: $f, path: $p, status: $s, why: $w}' >>"$(gt_cap_dir)/items.jsonl"
}

# gt_cap_left succeeds while the capture has time left, and records the item it skips when it hasnt
gt_cap_left() {
  (($(date +%s) < ${gt_cap_end_at:-0})) && return 0
  gt_cap_item "$1" "$2" missing "the capture's deadline of ${GT_CAPTURE_SECONDS:-600} seconds passed first"
  return 1
}

# gt_cap_write takes the file to write and a command, and pipes the command's output straight to the redactor, which writes it redacted,
# giving back gt_cap_send's code, and 1 when the command failed, its file removed then
gt_cap_write() {
  local out=$1 res
  shift
  res=$(
    gt_cap_guard
    "$@" 2>/dev/null | gt_cap_send "$out"
    s=("${PIPESTATUS[@]}")
    echo "${s[0]} ${s[1]}"
  ) || res="1 1"
  if [[ ${res%% *} != 0 ]]; then
    rm -f "${out:?}"
    return 1
  fi
  return "${res##* }"
}

# gt_cap_kept takes a field, a path in the capture and gt_cap_redact's code, and records an item that wasnt kept as read, giving back 1 for it
gt_cap_kept() {
  case $3 in
    0) return 0 ;;
    3) gt_cap_item "$1" "$2" failed "it couldnt be parsed or judged, so a placeholder stands in for it" ;;
    *) gt_cap_item "$1" "$2" failed "couldnt copy or redact it, so it isnt kept" ;;
  esac
  return 1
}

# gt_cap_cmd takes a field, the file to write in the capture, relative, and a command, runs it with a deadline, and pipes its output straight to
# the redactor, its stdout to the file and its stderr to <file>.stderr, so no read is ever on disk raw, its exit code and seconds go to
# commands.tsv, and the item to the manifest
gt_cap_cmd() {
  local field=$1 rel=$2 d out rc=0 start kept=0 res
  shift 2
  d=$(gt_cap_dir)
  out=$d/$rel
  gt_cap_left "$field" "$rel" || return 1
  mkdir -p "$(dirname "$out")"
  start=$(date +%s)
  res=$(
    gt_cap_guard
    exec 5>&1
    {
      {
        # a program runs with a deadline of its own, a function of the run, like gt_sweep_list, bounds each cloud call it makes itself
        if [[ $(type -t "$1") == function ]]; then
          "$@" 2>&3 3>&- 5>&-
        else
          E2E_CLI_DEADLINE=60 e2e_deadline "$@" 2>&3 3>&- 5>&-
        fi
        echo "c $?" >&5
      } | gt_cap_send "$out" 3>&- 5>&-
      echo "k ${PIPESTATUS[1]}" >&5
    } 3>&1 | gt_cap_send "$out.stderr" 5>&-
  ) || true
  rc=$(sed -n 's/^c //p' <<<"$res") kept=$(sed -n 's/^k //p' <<<"$res")
  rc=${rc:-1} kept=${kept:-1}
  [[ -s $out.stderr ]] || rm -f "${out:?}.stderr"
  printf '%s\t%s\t%s\t%s\n' "$rel" "$rc" "$(($(date +%s) - start))" "$(printf '%s ' "$@" | cut -c1-200)" >>"$d/commands.tsv"
  gt_cap_kept "$field" "$rel" "$kept" || return 1
  if ((rc != 0)); then
    gt_cap_item "$field" "$rel" failed "exit $rc: $(head -c 300 "$out.stderr" 2>/dev/null | tr '\n' ' ')"
    return 1
  fi
  gt_cap_item "$field" "$rel" ok ""
}

# gt_cap_file takes a field, a file of the run and its name in the capture, and copies it in redacted, recording a file that isnt there
gt_cap_file() {
  local d
  d=$(gt_cap_dir)
  if [[ ! -e $2 ]]; then
    gt_cap_item "$1" "$3" missing "$2 isnt there"
    return 0
  fi
  mkdir -p "$d/$(dirname "$3")"
  local kept
  if [[ -d $2 ]]; then
    local f
    while IFS= read -r f; do
      [[ -n $f ]] || continue
      mkdir -p "$d/$3/$(dirname "$f")"
      kept=0
      gt_cap_write "$d/$3/$f" cat "$2/$f" || kept=$?
      gt_cap_kept "$1" "$3/$f" "$kept" || true
    done < <(cd "$2" && find . -type f ! -name '*.pb' | sed 's|^\./||')
  else
    kept=0
    gt_cap_write "$d/$3" cat "$2" || kept=$?
    gt_cap_kept "$1" "$3" "$kept" || return 0
  fi
  gt_cap_item "$1" "$3" ok ""
}

# gt_cap_ns takes a cloud, a kubeconfig, a namespace of the run and the folder for it, relative, and reads all of it:
# every object of every namespaced kind but Secrets, the Secrets as name, type and key names, the events, describe and every container's logs
gt_cap_ns() {
  local cloud=$1 kc=$2 ns=$3 rel=$4 kinds pods p cs c n
  [[ $ns == sd-gt-$gt_run-* ]] || { gt_cap_item namespaces "$rel" failed "REFUSED: $ns isnt a namespace of run $gt_run"; return 1; }
  kinds=$(gt_cap_kinds "$kc" "$rel")
  if [[ -z $kinds ]]; then
    gt_cap_item namespaces "$rel/objects.json" failed "couldnt list the cluster's namespaced kinds"
  else
    gt_cap_cmd namespaces "$rel/objects.json" kubectl --kubeconfig "$kc" --request-timeout=30s -n "$ns" get "$kinds" -o json --ignore-not-found || true
  fi
  # a Secret's name, type and key names, its values are dropped by jq before anything is written
  gt_cap_keys "$kc" "$ns" "$rel/secret-keys.txt"
  gt_cap_cmd events "$rel/events.txt" kubectl --kubeconfig "$kc" --request-timeout=30s -n "$ns" get events --sort-by=.lastTimestamp -o wide || true
  gt_cap_cmd events "$rel/events.json" kubectl --kubeconfig "$kc" --request-timeout=30s -n "$ns" get events -o json || true
  gt_cap_cmd describe "$rel/describe.txt" kubectl --kubeconfig "$kc" --request-timeout=30s -n "$ns" describe all,ingresses,persistentvolumeclaims,configmaps,serviceaccounts || true
  pods=$(kubectl --kubeconfig "$kc" --request-timeout=30s -n "$ns" get pods -o jsonpath='{.items[*].metadata.name}' 2>/dev/null) || pods=""
  [[ -n $pods ]] || gt_cap_item logs "$rel/logs" ok "no Pod in $ns"
  for p in $pods; do
    # each container's name and restart count, ? when the Pod doesnt say, only a count of 0 says there are no previous logs to read
    cs=$(kubectl --kubeconfig "$kc" --request-timeout=30s -n "$ns" get pod "$p" -o json 2>/dev/null | jq -r '
      ((.status.initContainerStatuses // []) + (.status.containerStatuses // [])) as $st
      | ((.spec.initContainers // []) + (.spec.containers // []))[].name as $n
      | "\($n) \([$st[] | select(.name == $n) | .restartCount][0] // "?")"') || cs=""
    while read -r c n; do
      [[ -n $c ]] || continue
      gt_cap_cmd logs "$rel/logs/$p.$c.log" kubectl --kubeconfig "$kc" --request-timeout=30s -n "$ns" logs "$p" -c "$c" --tail=5000 --timestamps || true
      if [[ $n != 0 ]]; then
        gt_cap_cmd logs "$rel/logs/$p.$c.previous.log" kubectl --kubeconfig "$kc" --request-timeout=30s -n "$ns" logs "$p" -c "$c" --previous --tail=5000 --timestamps || true
      else
        gt_cap_item logs "$rel/logs/$p.$c.previous.log" ok "not read, the container never restarted, so it has no previous logs"
      fi
    done <<<"$cs"
  done
  : "$cloud"
}

# gt_cap_kinds takes a kubeconfig and a namespace's folder in the capture, and prints the namespaced kinds the cluster serves, comma-separated,
# but Secrets, events and the kinds that cant be listed
# api-resources fails when one group isnt served, like a stale APIService, yet still lists every group that is, so those are kept,
# and the failure is recorded with its first lines, its stderr piped straight to the redactor, never read as no kinds at all
gt_cap_kinds() {
  local kc=$1 rel=$2 res rc d
  d=$(gt_cap_dir)
  mkdir -p "$d/$rel"
  res=$(
    gt_cap_guard
    exec 5>&1
    { kubectl --kubeconfig "$kc" --request-timeout=30s api-resources --namespaced --verbs=list -o name 2>&1 1>&5 5>&-; echo "#rc $?" >&5; } |
      gt_cap_send "$d/$rel/api-resources.stderr" 5>&-
  ) || true
  rc=$(sed -n 's/^#rc //p' <<<"$res")
  if [[ ${rc:-1} != 0 ]]; then
    gt_cap_item namespaces "$rel/api-resources.stderr" failed "api-resources exit ${rc:-1}, the kinds it listed are captured: $(head -c 300 "$d/$rel/api-resources.stderr" 2>/dev/null | tr '\n' ' ')"
  else
    rm -f "${d:?}/${rel:?}/api-resources.stderr"
  fi
  { grep -v '^#rc ' <<<"$res" | grep -vxE 'secrets|events|events\.events\.k8s\.io|bindings|localsubjectaccessreviews\.authorization\.k8s\.io' || true; } | awk 'NF' | sort | tr '\n' ',' | sed 's/,$//'
}

# gt_cap_keys takes a kubeconfig, a namespace and the file, and writes each Secret's name, type and key names, never a value,
# piped from kubectl through jq, which drops the values, straight to the redactor
gt_cap_keys() {
  local d kept=0
  d=$(gt_cap_dir)
  gt_cap_left secrets "$3" || return 0
  mkdir -p "$d/$(dirname "$3")"
  gt_cap_write "$d/$3" gt_cap_key_names "$1" "$2" || kept=$?
  if ((kept == 1)); then
    gt_cap_item secrets "$3" failed "couldnt read the Secrets' names"
    return 0
  fi
  gt_cap_kept secrets "$3" "$kept" && gt_cap_item secrets "$3" ok "names, types and key names only"
}

# gt_cap_key_names takes a kubeconfig and a namespace and prints each Secret's name, type and key names, failing when either read failed
gt_cap_key_names() {
  set -o pipefail
  kubectl --kubeconfig "$1" --request-timeout=30s -n "$2" get secrets -o json 2>/dev/null | jq -r '.items[] | "\(.metadata.name) \(.type) \((.data // {}) | keys | join(","))"'
}

# gt_cap_cluster takes a cloud, a kubeconfig and the folder, relative, and reads the cluster: its version, nodes and their conditions,
# and the logs of the controllers that build what a case reads, the load balancer controller, CSI drivers, cloud controllers, since the run began
gt_cap_cluster() {
  local cloud=$1 kc=$2 rel=$3 since pods p ns
  since=${gt_started:-$(date +%s)}
  since=$(( $(date +%s) - since + 300 ))
  gt_cap_cmd versions "$rel/version.json" kubectl --kubeconfig "$kc" --request-timeout=30s version -o json || true
  gt_cap_cmd nodes "$rel/nodes.json" kubectl --kubeconfig "$kc" --request-timeout=30s get nodes -o json || true
  gt_cap_cmd nodes "$rel/node-conditions.txt" kubectl --kubeconfig "$kc" --request-timeout=30s get nodes \
    -o 'custom-columns=NAME:.metadata.name,READY:.status.conditions[?(@.type=="Ready")].status,PRESSURE:.status.conditions[?(@.status=="True")].type,VERSION:.status.nodeInfo.kubeletVersion,PROVIDER:.spec.providerID' || true
  gt_cap_cmd controllers "$rel/system-pods.txt" kubectl --kubeconfig "$kc" --request-timeout=30s get pods -A -o wide || true
  pods=$(kubectl --kubeconfig "$kc" --request-timeout=30s get pods -A -o json 2>/dev/null | jq -r '.items[]
    | select(.metadata.name | test("aws-load-balancer-controller|ebs-csi|efs-csi|csi-azure|csi-gce|pdcsi|cloud-controller-manager|cloud-node-manager|ingress-gce|l7-default|setdrift-agent"))
    | "\(.metadata.namespace) \(.metadata.name)"') || pods=""
  [[ -n $pods ]] || gt_cap_item controllers "$rel/controllers" ok "no load balancer, CSI or cloud controller Pod is readable on this cluster"
  while read -r ns p; do
    [[ -n $p ]] || continue
    gt_cap_cmd controllers "$rel/controllers/$ns.$p.log" kubectl --kubeconfig "$kc" --request-timeout=30s -n "$ns" logs "$p" --all-containers --since="${since}s" --tail=20000 --timestamps || true
  done <<<"$pods"
  : "$cloud"
}

# gt_cap_cloud takes a cloud and the folder, relative, and reads what the run made there, by the sweep's own listing, with tags,
# and the cloud's activity log of the run's time, all read-only
gt_cap_cloud() {
  local cloud=$1 rel=$2 start iso
  start=${gt_started:-$(date +%s)}
  iso=$(date -u -d "@$start" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -r "$start" +%Y-%m-%dT%H:%M:%SZ)
  gt_cap_cmd cloud "$rel/run-resources.txt" gt_sweep_list "$cloud" || true
  case $cloud in
    aws)
      gt_cap_cmd cloud "$rel/tags.json" gt_aws resourcegroupstaggingapi get-resources --tag-filters "Key=service.k8s.aws/stack" || true
      gt_cap_cmd activity "$rel/activity.json" gt_aws cloudtrail lookup-events --start-time "$iso" --max-results 200 \
        --lookup-attributes AttributeKey=EventSource,AttributeValue=elasticloadbalancing.amazonaws.com || true
      ;;
    azure)
      local g
      if g=$(gt_az_node_rg 2>/dev/null); then
        gt_cap_cmd cloud "$rel/resources.json" gt_az resource list -g "$g" || true
        gt_cap_cmd cloud "$rel/lbs.json" gt_az network lb list -g "$g" || true
        gt_cap_cmd activity "$rel/activity.json" gt_az monitor activity-log list -g "$g" --start-time "$iso" || true
      else
        gt_cap_item cloud "$rel/resources.json" failed "couldnt read the fixture's node resource group"
        gt_cap_item activity "$rel/activity.json" failed "couldnt read the fixture's node resource group"
      fi
      ;;
    gcp)
      gt_cap_cmd cloud "$rel/forwarding-rules.json" gt_gcloud compute forwarding-rules list || true
      gt_cap_cmd activity "$rel/activity.json" gt_gcloud logging read \
        "timestamp>=\"$iso\" AND protoPayload.serviceName=\"compute.googleapis.com\"" --limit 500 || true
      ;;
  esac
}

# takes a function of the run and its arguments and runs it in a bash with the run's functions, so e2e_deadline can bound it
gt_cap_shell() { "$@"; }

# gt_cap_inputs_json prints what the run was given: env names with no value, its flags, the commit and if its tree was dirty
gt_cap_inputs_json() {
  local n v
  printf '{"flags": %s, "env": [' "$(printf '%s\n' ${gt_args[@]+"${gt_args[@]}"} | jq -R . | jq -cs .)"
  n=0
  while IFS= read -r v; do
    ((n++ == 0)) || printf ','
    jq -cn --arg n "$v" '{name: $n, value: "redacted"}'
  done < <(env | sed -n 's/^\(\(GT\|FIXTURE\|E2E\|SETDRIFT\|AWS\|AZURE\|CLOUDSDK\|KUBECONFIG\|XDG\|TESTCLUSTERS\)[A-Za-z0-9_]*\)=.*/\1/p' | sort -u)
  printf '], "commit": %s, "dirty": %s}\n' "$(git -C "$root" rev-parse HEAD 2>/dev/null | jq -R . || echo null)" \
    "$(git -C "$root" status --porcelain 2>/dev/null | jq -R . | jq -cs . || echo null)"
}

# gt_capture_inputs writes what the run was given, gt_cap_inputs_json, and every tool's version
gt_capture_inputs() {
  local d
  d=$(gt_cap_dir)
  local kept=0
  gt_cap_write "$d/inputs.json" gt_cap_inputs_json || kept=$?
  gt_cap_kept inputs inputs.json "$kept" && gt_cap_item inputs inputs.json ok "env names only, every value redacted"
  gt_cap_cmd versions versions/gt.txt go version -m "$gt" || true
  gt_cap_cmd versions versions/setdrift.txt "$setdrift" version || true
  gt_cap_cmd versions versions/kubectl.json kubectl version --client -o json || true
  local t
  for t in az aws gcloud helm; do
    if type -P "$t" >/dev/null; then
      case $t in
        az) gt_cap_cmd versions versions/az.json az version -o json || true ;;
        aws) gt_cap_cmd versions versions/aws.txt aws --version || true ;;
        gcloud) gt_cap_cmd versions versions/gcloud.json gcloud version --format=json || true ;;
        helm) gt_cap_cmd versions versions/helm.txt helm version || true ;;
      esac
    else
      gt_cap_item versions "versions/$t" missing "$t isnt installed on this host"
    fi
  done
}

# gt_capture_case takes a case's id and folder, and maybe its deadline in seconds, and captures the case before its namespaces go: its source manifest,
# export, translations, overlays, logs and step timings, and all of each of its namespaces on each cluster
gt_capture_case() {
  local id=$1 dir=$2 rel c kc ns m
  rel=cases/$(tr '/' '-' <<<"$id")
  gt_cap_begin "${3:-${GT_CAPTURE_CASE_SECONDS:-180}}"
  m=$(jq -r 'select(.case == "'"$id"'") | .manifest' "$gt_work/plan.jsonl" 2>/dev/null | head -1)
  [[ -z $m || $m == /* ]] || m=$here/$m
  gt_cap_file source "${m:-$here/cases/$id/source.yaml}" "$rel/source.yaml"
  gt_cap_file source "$here/cases/$id/case.yaml" "$rel/case.yaml"
  gt_cap_file export "$dir/export" "$rel/export"
  # a source-only case has no runs, and a probe writes events only when its deadline passed, so those are captured only when made
  [[ ! -d $dir/runs ]] || gt_cap_file translations "$dir/runs" "$rel/runs"
  local o
  for o in "$gt_work"/"$(jq -r 'select(.case == "'"$id"'") | .namespace' "$gt_work/plan.jsonl" 2>/dev/null | head -1)"-*.overlay.yaml; do
    [[ -f $o ]] && gt_cap_file overlays "$o" "$rel/overlays/$(basename "$o")"
  done
  for o in apply.log export.log steps.tsv results.jsonl source.json; do gt_cap_file logs "$dir/$o" "$rel/$o"; done
  [[ ! -f $dir/source.json.events ]] || gt_cap_file logs "$dir/source.json.events" "$rel/source.json.events"
  for o in "$dir"/target-*.json "$dir"/target-*.json.events; do [[ -f $o ]] && gt_cap_file facts "$o" "$rel/$(basename "$o")"; done
  gt_cap_item timings "$rel/steps.tsv" "$([[ -f $dir/steps.tsv ]] && echo ok || echo missing)" ""
  while read -r c kc ns; do
    [[ -n $ns ]] || continue
    gt_cap_ns "$c" "$kc" "$ns" "$rel/namespaces/$c-$ns"
  done < <(sort -u "$dir/namespaces")
}

# gt_capture_run captures the run as a whole, in the cleanup before any delete: its inputs and versions, the plan, what is left in every namespace
# of the run on every cluster, each cluster's nodes and controllers, each cloud's run resources and activity, and writes manifest.json
gt_capture_run() {
  local u c kc ns list
  gt_cap_begin "${GT_CAPTURE_SECONDS:-600}"
  gt_capture_inputs
  for f in plan.jsonl caps.json gate.log probes.log results.jsonl lane-aws.log lane-azure.log lane-gcp.log azure-start.jsonl record-aws record-azure record-gcp; do
    gt_cap_file plan "$gt_work/$f" "run/$f"
  done
  gt_capture_stopped
  for u in ${used[@]+"${used[@]}"}; do
    c=${u%%|*} kc=${u#*|}
    gt_cap_cluster "$c" "$kc" "clusters/$c"
    list=$(kubectl --kubeconfig "$kc" --request-timeout=30s get ns -l "$gt_label=$gt_run" -o jsonpath='{.items[*].metadata.name}' 2>/dev/null) ||
      { gt_cap_item namespaces "clusters/$c/namespaces" failed "couldnt list the run's namespaces"; continue; }
    for ns in $list; do gt_cap_ns "$c" "$kc" "$ns" "clusters/$c/namespaces/$ns"; done
  done
  for c in ${clouds:-}; do gt_cap_cloud "$c" "clouds/$c"; done
  gt_capture_manifest
}

# gt_capture_stopped captures each case a lane was running when gt_lanes_stop stopped it, which never reached its own capture in gt_case,
# each within what is left of the run's deadline and its own, whichever ends first
# a case folder is captured unless it is known to need none: judged, which gt_case marks only once a failed case's capture finished,
# or never started, no steps and no namespace, so one stopped mid-capture is captured again
gt_capture_stopped() {
  local id dir rel end left
  end=${gt_cap_end_at:-0}
  while IFS= read -r id; do
    [[ -n $id ]] || continue
    rel=cases/$(tr '/' '-' <<<"$id")
    dir=$gt_work/$rel
    [[ -d $dir ]] || continue
    if [[ -f $dir/steps.tsv ]]; then
      ! grep -qx judged < <(cut -f2 "$dir/steps.tsv") || continue
    else
      [[ -s $dir/namespaces ]] || continue
    fi
    left=$((end - $(date +%s)))
    if ((left <= 0)); then
      gt_cap_item timings "$rel/steps.tsv" missing "the case was stopped before it was judged, and the capture's deadline passed before it was read"
      continue
    fi
    ((left < ${GT_CAPTURE_CASE_SECONDS:-180})) || left=${GT_CAPTURE_CASE_SECONDS:-180}
    gt_capture_case "$id" "$dir" "$left" || true
    gt_cap_item timings "$rel/steps.tsv" failed "the case was stopped before it was judged, it was captured in the run's cleanup"
  done < <(jq -r '.case // empty' "$gt_work/plan.jsonl" 2>/dev/null | sort -u)
  gt_cap_end_at=$end
}

# gt_capture_manifest writes manifest.json, every field the capture has, and each item read or not with the reason, from items.jsonl
gt_capture_manifest() {
  local d
  d=$(gt_cap_dir)
  [[ -f $d/items.jsonl ]] || : >"$d/items.jsonl"
  jq -s --arg run "$gt_run" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson fields "$gt_cap_fields" '
    . as $items
    | {run: $run, written: $at,
       fields: ($fields | map(. as $f | {key: $f, value: {ok: ([$items[] | select(.field == $f and .status == "ok")] | length),
         not_read: ([$items[] | select(.field == $f and .status != "ok")] | length)}}) | from_entries),
       items: $items, unreadable: [$items[] | select(.status != "ok")]}' "$d/items.jsonl" >"$d/manifest.json"
  chmod -R go-rwx "$d"
}

# gt_cap_fields are the manifest's fields, each present in every manifest.json, a test checks them all
gt_cap_fields='["inputs","versions","plan","source","export","translations","overlays","logs","facts","timings","namespaces","secrets","events","describe","nodes","controllers","cloud","activity"]'

# gt_mark takes a case's folder and a step's name and its exit code, and adds the time to the case's steps.tsv, its timings
gt_mark() { printf '%s\t%s\t%s\n' "$(date +%s)" "$2" "${3:-0}" >>"$1/steps.tsv"; }

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
