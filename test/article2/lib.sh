#!/usr/bin/env bash
# the names this file reads are set by run.sh, which sources it
# shellcheck disable=SC2154
# holds the steps every article 2 configuration shares, sourced by run.sh once the cloud script has set its names
# x runs a cloud command, or in print-only mode prints it, so a run can be read before anything is created
# the measures write into keep, a folder under ~/.cache/setdrift-e2e that never goes into Git
#
# the caller sets config, context, keep, work, apply (1 or 0) and the cloud functions run.sh lists

# redact copies stdin to stdout with the subscription id of each Azure resource id replaced, so no terminal or log of a run shows it
# the id the cloud script read into account is replaced wherever it shows too, az names the subscription bare in some errors
# it writes each line as it reads it, so a line never waits in a buffer behind the cleanup of a run that is ending
redact() {
  local acct=""
  # checking if account holds a real id yet, print-only mode and a run before cloud_check hold a placeholder
  [[ ${account:-} =~ ^[0-9A-Za-z-]+$ ]] && acct=$account
  A2_REDACT_ACCOUNT=$acct perl -pe 'BEGIN { $| = 1; $a = $ENV{A2_REDACT_ACCOUNT} } s#/subscriptions/[^/\s\x27"]+#/subscriptions/<subscription-id>#g; s#\Q$a\E#<account-id>#g if length $a'
}

# say takes a message and prints it to stderr with the UTC time, so each phase shows when it ran
# redact and then mask from e2e-lib.sh take out the subscription, any other id, account number or address a message names, as a backstop,
# since what the CLIs said never reaches it, only the raw file that keeps it
say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" | redact | mask >&2; }

# sourcing e2e-lib.sh, shared with the engine e2e, for the readiness gate, e2e_wait_until, diag_dump and the cleanup steps
# its say yields to the one above, so its messages are redacted too
# shellcheck source=../e2e/e2e-lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")/../e2e" && pwd)/e2e-lib.sh"

# gate_ready gates the fresh cluster before any load, the API steady, the nodes Ready, kube-system available and in-cluster DNS working
# the Standard modes are pinned to 3 nodes at create, the automatic modes get theirs from the pool and placeholder put on before the gate
# so every configuration expects 3, Autopilot and EKS Auto Mode with its pools off make no node for kube-system alone
# the cluster shows ready once the gate passes, the 15-minute minimum uptime counts from here or from settling
gate_ready() {
  local want=3
  note "readiness gate: API name resolves, /readyz 12 times in a row, $want nodes Ready, kube-system available, in-cluster DNS and egress"
  [[ $apply == 1 ]] || return 0
  e2e_ctx=$context e2e_keep=$keep
  gate_cluster_ready "$context" "$want"
  ready_at=$e2e_ready_at
}

# api_steady waits for the API to answer /readyz 12 times in a row, for an apply that has to come before the gate
api_steady() {
  [[ $apply == 1 ]] || return 0
  e2e_ctx=$context e2e_keep=$keep
  e2e_api_steady "$context" 12 600
}

# quote takes the words of a command and prints them as one line a person can paste, quoting only the words that need it
quote() {
  local out="" w
  for w in "$@"; do
    # checking if the word has only characters a shell reads as is, if not its single-quoted
    if [[ $w =~ ^[A-Za-z0-9_./:=,@%+-]+$ ]]; then out+="$w "; else out+="'${w//\'/\'\\\'\'}' "; fi
  done
  printf '%s\n' "${out% }"
}

# x takes a command and runs it with --apply, otherwise prints it to fd 3, the stdout of the run, so command substitutions dont swallow it
# with --apply what the command prints goes to a raw file of the run, see quiet, since it holds the cluster's and the cloud's values
x() {
  if [[ $apply == 1 ]]; then quiet "$@"; else quote "$@" >&3; fi
}

# quiet takes a command and runs it with its stdout and stderr in a raw file of the run, readable by the user alone, see e2e_raw in e2e-lib.sh
# the terminal sees only the command's name, its exit code and the file's path when it fails, the file of one that worked is kept when it said anything
quiet() {
  local f rc=0 what=${1##*/}
  f=$(e2e_raw "$what") || { say "FAILED: $what, the raw folder for its output couldnt be made"; return 1; }
  "$@" >"$f" 2>&1 || rc=$?
  if ((rc != 0)); then say "$what exited $rc, its output is in $f"; elif [[ ! -s $f ]]; then rm -f "$f"; fi
  return "$rc"
}

# xo takes a placeholder name and a command, runs the command and prints its output with --apply
# in print-only mode it prints the command and gives <name> back, so later commands print with the placeholder
xo() {
  local name=$1 f rc=0 log
  shift
  if [[ $apply != 1 ]]; then quote "$@" >&3; echo "<$name>"; return 0; fi
  # the output is a value later commands use, what the command prints to stderr goes to a raw file the terminal only names
  f=$(e2e_raw "$name") || { say "FAILED: $name, the raw folder for its output couldnt be made"; return 1; }
  "$@" 2>"$f" || rc=$?
  if ((rc != 0)); then
    say "${1##*/} reading $name exited $rc, its stderr is in $f"
  else
    if [[ -s $f ]]; then log=$(e2e_raw_log) && cat "$f" >>"$log"; fi
    rm -f "$f"
  fi
  return "$rc"
}

# note takes a line and prints it as a comment in print-only mode, and through say with --apply, for steps that only read
note() {
  if [[ $apply == 1 ]]; then say "$*"; else printf '# %s\n' "$*" >&3; fi
}

# k takes kubectl arguments and runs kubectl on the context of the run, reads use it directly since they change nothing
k() { kubectl --context "$context" "$@"; }

# render takes a manifest and prints it with each ${A2_...} replaced by the exported variable of that name, others left as they are
render() { perl -pe 's/\$\{(A2_\w+)\}/exists $ENV{$1} ? $ENV{$1} : $&/ge' "$1"; }

# kapply takes a manifest, renders it and applies it, in print-only mode it prints the rendered manifest as a heredoc
# an apply refused because an Azure RBAC grant hasn't reached the API yet is tried again every 15 seconds for up to 5 minutes, apply is idempotent
kapply() {
  local err i
  if [[ $apply == 1 ]]; then
    # what kubectl says goes to a raw file of the run, which a failure names, since it holds the cluster's values
    err=$(e2e_raw kapply) || { say "FAILED: the raw folder for the apply of $(basename "$1") couldnt be made"; return 1; }
    for i in $(seq 20); do
      render "$1" | k apply -f - >"$err" 2>&1 && { rm -f "$err"; return 0; }
      if ! grep -q 'does not have access to the resource in Azure' "$err" || ((i == 20)); then break; fi
      note "apply of $(basename "$1") refused by Azure RBAC, trying again in 15 seconds"
      sleep 15
    done
    say "FAILED: the apply of $(basename "$1") after $i tries, kubectl's output is in $err"
    return 1
  else
    printf '%s <<EOF\n%s\nEOF\n' "$(quote kubectl --context "$context" apply -f -)" "$(render "$1" | grep -v -e '^# Copyright' -e '^# SPDX')" >&3
  fi
}

# render_to takes a manifest and a path, and writes the rendered manifest there, in print-only mode it prints it as a heredoc
render_to() {
  if [[ $apply == 1 ]]; then
    render "$1" >"$2"
  else
    printf 'cat > %s <<EOF\n%s\nEOF\n' "$2" "$(render "$1" | grep -v -e '^# Copyright' -e '^# SPDX')" >&3
  fi
}

# settle waits until every pod is Running and Ready, then until two counts taken 5 minutes apart match, for at most 30 minutes
# the counts are the nodes and every object by kind, events left out since they never stop changing
# a cluster that doesnt settle is recorded as unsettled with its last two counts, and the run goes on so the record is complete
settle() {
  local stage=$1 deadline prev="" now
  note "settle check ($stage): all pods Running and Ready, then nodes and objects by kind unchanged over 5 minutes, 30-minute cap"
  [[ $apply == 1 ]] || return 0
  deadline=$((SECONDS + 1800))
  while ((SECONDS < deadline)); do
    # checking if any pod that isnt done is not Ready, if so the counts wait
    if [[ -z $(k get pods -A -o json | jq -r '.items[] | select(.status.phase != "Succeeded" and .status.phase != "Failed")
        | select([.status.conditions[]? | select(.type == "Ready" and .status == "True")] | length == 0) | .metadata.name') ]]; then
      now=$(counts)
      # checking if the count matches the one 5 minutes ago, if so the cluster has settled
      if [[ -n $prev && $now == "$prev" ]]; then
        echo "$now" >"$keep/settle-$stage.txt"
        say "settled ($stage)"
        return 0
      fi
      prev=$now
    else
      prev=""
    fi
    sleep 300
  done
  { echo "UNSETTLED after 30 minutes, last two counts"; echo "$prev"; echo ---; counts; } >"$keep/settle-$stage.txt"
  say "WARNING: $config did not settle ($stage), recorded in $keep/settle-$stage.txt"
}

# counts prints the number of nodes and of each kind of object the cluster lists, one line each
counts() {
  echo "nodes $(k get nodes --no-headers | wc -l | tr -d ' ')"
  local r
  for r in $(k api-resources --verbs=list -o name | grep -v -e '^events' | sort); do
    echo "$r $(k get "$r" -A --no-headers --ignore-not-found 2>/dev/null | wc -l | tr -d ' ')"
  done
}

# versions records the control plane version and every node's kubelet version at a stage, and compares them with those at create
# a version that changed mid-run means the results of this cluster are discarded, so the run stops and says to run it again once
versions() {
  local stage=$1
  note "version parity ($stage): control plane and every kubelet must still be the version recorded at create"
  [[ $apply == 1 ]] || return 0
  { k version -o json | jq -r '.serverVersion.gitVersion'
    k get nodes -o json | jq -r '.items[] | "\(.metadata.name) \(.status.nodeInfo.kubeletVersion)"' | sort; } >"$keep/versions-$stage.txt"
  # checking if this is the first record, if not the server and kubelet versions must equal it, node names aside, since nodes may be replaced
  if [[ $stage != create ]] && ! diff <(awk '{print $NF}' "$keep/versions-create.txt" | sort -u) <(awk '{print $NF}' "$keep/versions-$stage.txt" | sort -u) >"$keep/versions-$stage.diff"; then
    say "the Kubernetes version changed during the run, so these results are discarded, run $config again once, the change is in $keep/versions-$stage.diff"
    return 1
  fi
}

# export_as takes A or B and exports the cluster into keep with setdrift export, so the diff of the two is what the features added
export_as() {
  note "export $1"
  x "$setdrift" export --context "$context" -o "$keep/export-$1" --cloud >&2
}

# record writes what the measures read from the cluster, the node and pod JSON, the CNI and autoscaler setup, and the node table
record() {
  note "record nodes, pods, CNI and autoscaler setup, and measure reserved and requested CPU and memory"
  [[ $apply == 1 ]] || return 0
  k get nodes -o json >"$keep/nodes.json"
  k get pods -A -o json >"$keep/pods.json"
  # the CNI shows in the DaemonSets kube-system runs and their images, and the node OS, kernel and runtime are in the node table below
  k -n kube-system get daemonsets -o json | jq -r '.items[] | "\(.metadata.name) \([.spec.template.spec.containers[].image] | join(","))"' >"$keep/daemonsets.txt"
  # each mode's autoscaler setup, the node pool kinds that exist on this cluster and the cloud side of it from the cloud script
  local kind
  for kind in nodepools.karpenter.sh nodeclasses.eks.amazonaws.com aksnodeclasses.karpenter.azure.com computeclasses.cloud.google.com; do
    k get "$kind" -o yaml >"$keep/autoscaler-${kind%%.*}.yaml" 2>/dev/null || rm -f "$keep/autoscaler-${kind%%.*}.yaml"
  done
  autoscaler_setup >"$keep/autoscaler-cloud.json" 2>&1 || true
  "$tally" nodes -nodes "$keep/nodes.json" -pods "$keep/pods.json" -placeholder a2-placeholder >"$keep/reserved.txt"
  say "reserved and requested CPU and memory are in $keep/reserved.txt"
}

# defaults records measure 3, the defaults that change behavior, read from the cluster, plus what a LoadBalancer Service with no annotations gets
defaults() {
  note "measure 3: defaults (StorageClasses, NetworkPolicies, taints, max pods, a LoadBalancer Service with no annotations)"
  kapply "$here/manifests/defaults-lb.yaml"
  [[ $apply == 1 ]] || { x kubectl --context "$context" -n a2-defaults delete service plain-lb --wait; return 0; }
  mkdir -p "$keep/defaults"
  k get storageclasses -o yaml >"$keep/defaults/storageclasses.yaml"
  k get networkpolicies -A -o yaml >"$keep/defaults/networkpolicies.yaml"
  k get nodes -o json | jq '[.items[] | {name: .metadata.name, taints: .spec.taints, maxPods: .status.capacity.pods}]' >"$keep/defaults/nodes.json"
  # waiting up to 5 minutes for the load balancer to get an address, then keeping the Service as the platform left it
  for _ in $(seq 30); do
    [[ -n $(k -n a2-defaults get service plain-lb -o jsonpath='{.status.loadBalancer.ingress}') ]] && break
    sleep 10
  done
  k -n a2-defaults get service plain-lb -o yaml >"$keep/defaults/plain-lb.yaml"
  quiet kubectl --context "$context" -n a2-defaults delete service plain-lb --wait
}

# admission applies each fixed manifest of measure 4a unchanged and records accepted, changed with what changed, or rejected with the message
admission() {
  local m case out
  local all=("$here"/manifests/admission/*.yaml)
  note "measure 4a: the ${#all[@]} admission manifests, each applied unchanged"
  # print-only mode writes nothing, so the folder is made only for a real run
  [[ $apply == 1 ]] && mkdir -p "$keep/admission"
  for m in "$here"/manifests/admission/*.yaml; do
    case=$(basename "$m" .yaml)
    # checking if the run is print-only, if so the apply is printed and the next manifest follows
    if [[ $apply != 1 ]]; then kapply "$m"; continue; fi
    # checking if the apply is refused, if so the message is the result
    if ! out=$(k apply -f "$m" 2>&1); then
      printf 'rejected\n%s\n' "$out" >"$keep/admission/$case.txt"
      continue
    fi
    sleep 20
    # comparing each object as sent with the object the cluster kept, and the first pod of a workload with its template
    {
      echo accepted
      k create --dry-run=client -f "$m" -o json | jq -c 'if .kind == "List" then .items[] else . end' | while read -r sent; do
        echo "$sent" >"$work/sent.json"
        k get -f "$work/sent.json" -o json >"$work/live.json" 2>/dev/null || continue
        local pod=()
        # checking if the object makes pods, if so its first pod is compared too
        if jq -e '.spec.template.spec' "$work/live.json" >/dev/null; then
          k get pods -n "$(jq -r .metadata.namespace "$work/live.json")" -l "$(jq -r '.spec.selector.matchLabels | to_entries | map("\(.key)=\(.value)") | join(",")' "$work/live.json")" -o json |
            jq '.items[0] // empty' >"$work/pod.json"
          [[ -s $work/pod.json ]] && pod=(-pod "$work/pod.json")
        fi
        "$tally" admission -sent "$work/sent.json" -live "$work/live.json" ${pod[@]+"${pod[@]}"}
      done
    } >"$keep/admission/$case.txt"
  done
  # a node label goes through admission without changing the node, as a server-side dry run
  note "measure 4a: labeling a customer node, server-side dry run"
  local node
  # a running placeholder pod, a pending one has no node, AKS Standard's istiod preempts two of them
  node=$(xo node kubectl --context "$context" get pods -n a2-placeholder --field-selector=status.phase=Running -o 'jsonpath={.items[0].spec.nodeName}')
  if [[ $apply == 1 ]]; then
    k label node "$node" article2/test=label --dry-run=server >"$keep/admission/12-node-label.txt" 2>&1 && echo accepted >>"$keep/admission/12-node-label.txt" ||
      echo rejected >>"$keep/admission/12-node-label.txt"
  else
    x kubectl --context "$context" label node "$node" article2/test=label --dry-run=server
  fi
  # checking if the delete is refused (GKE Autopilot refuses deletes in kube-system), if so the cluster's own deletion removes the rest
  x kubectl --context "$context" delete -f "$here/manifests/admission" --ignore-not-found --wait=false >&2 ||
    note "measure 4a: some admission objects couldn't be deleted, they go with the cluster"
}

# probe takes a pod in a2-runtime and a shell command, runs it in the pod and prints reachable or blocked by its exit status
probe() {
  if [[ $apply != 1 ]]; then x kubectl --context "$context" -n a2-runtime exec "$1" -- sh -c "$2"; return 0; fi
  # checking if the command succeeds in the pod, if so the target is reachable
  # what the pod prints goes to the raw folder's stderr.log, it holds the cluster's names and addresses
  if k -n a2-runtime exec "$1" -- sh -c "$2" >>"$(e2e_raw_log)" 2>&1; then echo reachable; else echo blocked; fi
}

# kwait takes seconds, a namespace, an object and a condition, and polls until the condition is True, in print-only mode it prints the kubectl wait it stands for
# a poll counts an API blip as not yet, where kubectl wait drops its watch, and on a timeout the object's describe and its namespace's events are kept
kwait() {
  local secs=$1 ns=$2 obj=$3 cond=$4
  if [[ $apply != 1 ]]; then
    x kubectl --context "$context" -n "$ns" wait --for=condition="$cond" "$obj" --timeout="${secs}s"
    return 0
  fi
  kwait_true() { [[ $(k -n "$ns" get "$obj" --request-timeout=20s -o jsonpath="{.status.conditions[?(@.type==\"$cond\")].status}") == True ]]; }
  e2e_wait_until "$secs" "$obj $cond in $ns" kwait_true && return 0
  mkdir -p "$keep/diag"
  { k -n "$ns" describe "$obj"; k -n "$ns" get pods -o wide; k -n "$ns" get events --sort-by=.lastTimestamp; } >"$keep/diag/wait-${obj//\//-}.txt" 2>&1
  say "the describe and events are in $keep/diag/wait-${obj//\//-}.txt"
  return 1
}

# runtime_ready succeeds when every pod in a2-runtime is Ready
runtime_ready() {
  local out
  out=$(k -n a2-runtime get pods --request-timeout=20s -o jsonpath='{range .items[*]}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}') || return 1
  [[ -n $out ]] && ! grep -qv '^True$' <<<"$out"
}

# runtime runs the 3 tests of measure 4b, admitted everywhere but behaving differently, and records each result
runtime() {
  note "measure 4b: NetworkPolicy enforcement, metadata server without hostNetwork, kube-dns lookup"
  kapply "$here/manifests/runtime/pods.yaml"
  # polling the pods for up to 10 minutes, kubectl wait drops its watch on a slow API, and a pod preempted by a platform pod comes back slower
  note "wait up to 10 minutes for the a2-runtime pods to be Ready"
  [[ $apply == 1 ]] && e2e_wait_until 600 "the a2-runtime pods Ready" runtime_ready
  local get='curl -s -m 5 http://server.a2-runtime.svc:8080/hostname' before after rdir=$keep/runtime
  # print-only mode writes its results into the scratch folder, which goes at the end, so it leaves nothing behind
  [[ $apply == 1 ]] || rdir=$work/runtime
  mkdir -p "$rdir"
  before=$(probe client "$get")
  kapply "$here/manifests/runtime/deny.yaml"
  [[ $apply == 1 ]] && sleep 30
  after=$(probe client "$get")
  echo "before the default-deny policy: $before, after: $after (blocked after means enforced)" >"$rdir/networkpolicy.txt"
  # the metadata server of each cloud answers a different request, so the probe tries all three and any answer counts as reachable
  probe client 'curl -s -m 5 -f -X PUT -H "X-aws-ec2-metadata-token-ttl-seconds: 60" http://169.254.169.254/latest/api/token >/dev/null ||
    curl -s -m 5 -f -H Metadata:true "http://169.254.169.254/metadata/instance?api-version=2021-02-01" >/dev/null ||
    curl -s -m 5 -f -H "Metadata-Flavor: Google" http://169.254.169.254/computeMetadata/v1/instance/zone >/dev/null' >"$rdir/metadata.txt"
  probe client 'nslookup kube-dns.kube-system.svc.cluster.local' >"$rdir/kube-dns.txt"
  x kubectl --context "$context" delete namespace a2-runtime --wait=false >&2
}

# snapshot_before_teardown is the first step of every teardown, keeping what the cluster held before anything is deleted
# it exports every object with setdrift export, falling back to kubectl get when the export fails, plus the nodes, pods and events
# the fallback leaves Secrets out, the harness never keeps a secret value
snapshot_before_teardown() {
  note "teardown snapshot: setdrift export, nodes, pods and events into the run's folder, before anything is deleted"
  [[ $apply == 1 ]] || return 0
  mkdir -p "$keep/teardown"
  # checking if the cluster answers, if not theres nothing to keep and the teardown goes on
  k get --raw /readyz >/dev/null 2>&1 || { say "the cluster doesn't answer, no teardown snapshot"; return 0; }
  "$setdrift" export --context "$context" -o "$keep/teardown/export" >"$keep/teardown/export.log" 2>&1 ||
    k get "$(k api-resources --verbs=list -o name | grep -v -e '^events' -e '^secrets$' | paste -sd, -)" -A -o yaml >"$keep/teardown/objects.yaml" 2>/dev/null || true
  k get nodes -o json >"$keep/teardown/nodes.json" 2>/dev/null || true
  k get pods -A -o json >"$keep/teardown/pods.json" 2>/dev/null || true
  k get events -A -o json >"$keep/teardown/events.json" 2>/dev/null || true
}

# hold_up keeps a cluster up until 15 minutes after it showed ready, or after the settle check passed when thats later
# it applies to every teardown, a run that fails early still waits, and a cluster that never showed ready has nothing to wait for
hold_up() {
  local from=${settled_at:-${ready_at:-}} left
  note "minimum uptime: the cluster stays up until 15 minutes after it showed ready or settled, whichever is later"
  # checking if the run was stopped with ctrl-c, if so theres no wait, a person stopping it wants it gone
  [[ $apply == 1 && -n $from && -z ${e2e_signal:-} ]] || return 0
  left=$((from + 900 - $(date +%s)))
  # checking if the 15 minutes havent passed, if so the teardown waits them out
  if ((left > 0)); then
    say "keeping $config up $((left / 60 + 1)) more minutes, the 15-minute minimum after ready"
    sleep "$left"
  fi
}

# diff_ab compares export A and export B, measure 5, what the features turned on after create installed
diff_ab() {
  note "measure 5: export B minus export A"
  [[ $apply == 1 ]] || return 0
  local a=("$keep"/export-A/snapshots/*.json) b=("$keep"/export-B/snapshots/*.json)
  "$tally" diff -a "${a[0]}" -b "${b[0]}" >"$keep/features.txt"
  say "what the features added is in $keep/features.txt"
}

# translate_sibling runs measure 6 on the automatic configuration of a cloud, translating the Standard sibling's export B with this cluster's target profile
# it needs the sibling's run first, the lanes run Standard then automatic, and a missing sibling is only noted
translate_sibling() {
  [[ -n ${sibling:-} ]] || return 0
  local src
  local runs=("$root"/"$sibling"-*/export-B)
  # the last match is the newest run, the folders sort by their time, and an unmatched glob means none
  src=${runs[${#runs[@]}-1]}
  [[ -d $src ]] || src=""
  note "measure 6: translate $sibling's export B with the target profile of $config"
  [[ $apply == 1 && -z $src ]] && { say "no export B of $sibling in $root, measure 6 skipped"; return 0; }
  # copying the sibling's export first, so the translation is written beside this run and the sibling's record stays as it was
  x cp -R "${src:-<$sibling export-B>}" "$keep/$sibling-export-B"
  x "$setdrift" target-profile "$keep/export-B" -o "$keep/target-profile.yaml" >&2
  x "$setdrift" translate "$keep/$sibling-export-B" --target-profile "$keep/target-profile.yaml" --unmatched leave-out >&2
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
