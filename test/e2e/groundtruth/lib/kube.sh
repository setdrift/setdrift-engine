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
  if ! out=$("$@") || ! jq -es 'length > 0 and .[0] != null' >/dev/null 2>&1 <<<"$out"; then
    say "couldnt read $what"
    return 1
  fi
  printf '%s\n' "$out"
}

# gt_new_run prints a new run id, the time to the minute and 4 random hex digits, 12 characters,
# so two runs started in one minute share an id, and so each other's namespaces, once in 65536 times, not once in 256
gt_new_run() { echo "$(date -u +%m%d%H%M)$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')"; }

# gt_raw takes a name and prints a new file in the run folder's raw, readable by the user alone, for what kubectl or a cloud's CLI said
# that output can hold an object's values, so nothing prints it, only its path, and the file is kept after the run for debugging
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
# the label's value is quoted, since a run id of digits only, as gt_new_run gives about one run in seven, is a number to YAML, which no label may be
gt_ns_make() {
  local kubeconfig=$1 ns=$2
  [[ $ns == sd-gt-$gt_run-* ]] || { say "REFUSED: $ns isnt a namespace of run $gt_run"; return 1; }
  printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: "%s"\n  labels:\n    %s: "%s"\n' "$ns" "$gt_label" "$gt_run" |
    gt_kc "$kubeconfig" apply -f - >/dev/null
}

# gt_apply takes a kubeconfig, a namespace and a manifest file and applies it in the namespace with the run's label
# objects of the manifest name no namespace, so kubectl puts them in the one given
# the redactor learns its Secrets' values first, see gt_cap_learn, so a value the run applies is never kept in a capture, and a manifest it cant read
# isnt applied
gt_apply() {
  local kubeconfig=$1 ns=$2 file=$3
  gt_cap_learn "$file" || { say "the redactor couldnt read $file, so its Secrets' values arent known, it isnt applied"; return 1; }
  gt_ns_make "$kubeconfig" "$ns" || return 1
  gt_claims_wait "$kubeconfig" "$ns" "$file" || return 1
  gt_kc "$kubeconfig" -n "$ns" apply -f "$file" >/dev/null || return 1
  gt_kc "$kubeconfig" -n "$ns" label -f "$file" "$gt_label=$gt_run" --overwrite >/dev/null
}

# gt_claims_wait takes a kubeconfig, a namespace and a manifest, and refuses it when a claim of it would get a class that makes its disk at once
# a server-side dry-run gives each claim the class the cluster would, the default one for a claim naming none, and each such class of the cluster
# must wait for a consumer, which no case's manifest has, so a claim makes a disk only for the storage-provision probe's own Pod, a class of the run, sd-gt-<run>-, gt renamespace checked already,
# and a class the cluster hasnt leaves the claim Pending
gt_claims_wait() {
  local kubeconfig=$1 ns=$2 file=$3 out classes names n mode
  grep -q 'PersistentVolumeClaim' "$file" || return 0
  out=$(gt_read "the classes the manifest's claims would get, by a server-side dry-run" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" \
    apply --dry-run=server -o json -f "$file") || return 1
  names=$(jq -r '(if .kind == "List" then .items[] else . end) | select(.kind == "PersistentVolumeClaim") | .spec.storageClassName // ""' <<<"$out") ||
    { say "couldnt read the claims of the dry-run's answer"; return 1; }
  classes=$(gt_read "the cluster's StorageClasses" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get storageclass -o json) || return 1
  for n in $names; do
    [[ $n == sd-gt-$gt_run-* ]] && continue
    mode=$(jq -r --arg n "$n" '[.items[] | select(.metadata.name == $n)][0] | if . == null then "absent" else .volumeBindingMode // "Immediate" end' <<<"$classes") ||
      { say "couldnt read the class $n"; return 1; }
    [[ $mode == WaitForFirstConsumer || $mode == absent ]] ||
      { say "REFUSED: a claim of $file would get the class $n, which binds $mode, so it would make a disk, a case's claims only ever get a class that waits for a Pod"; return 1; }
  done
}

# gt_apply_overlay takes a kubeconfig, a translation directory, the source namespace, the run's namespace on the target and the target's probe
# it renders the overlay with kubectl kustomize, moves it into the run's namespace with gt renamespace, and applies it server-side as translate's README says
# an overlay with nothing left in it, a translation that left every object out, makes the namespace and applies nothing, kubectl refuses an empty apply
# for the kind-served probe, a kind the target's discovery doesnt serve is the answer the case reads, so its objects are left out of the apply and said so,
# the probe reads the same discovery, an overlay holds no CustomResourceDefinition, gt renamespace refuses one, so no kind of it comes to be served later
gt_apply_overlay() {
  local kubeconfig=$1 dir=$2 from=$3 to=$4 probe=${5:-} rendered gv kind served drop kinds
  rendered=$gt_work/$(basename "$to").overlay.yaml
  kubectl kustomize "$dir" | "$gt" renamespace --from "$from" --to "$to" --run "$gt_run" >"$rendered" || return 1
  gt_ns_make "$kubeconfig" "$to" || return 1
  if [[ $probe == kind-served ]]; then
    drop=$rendered.unserved
    : >"$drop"
    kinds=$("$gt" kinds <"$rendered") || { say "couldnt read the kinds of the overlay $rendered"; return 1; }
    while IFS=$'\t' read -r gv kind; do
      [[ -n $kind ]] || continue
      served=$(gt_served "$kubeconfig" "$gv" "$kind") || return 1
      [[ $served == true ]] && continue
      say "the target doesnt serve $kind of $gv, by its discovery, so the translation's $kind objects arent applied, the kind-served probe reads that"
      printf '%s\t%s\n' "$gv" "$kind" >>"$drop"
    done <<<"$kinds"
    if [[ -s $drop ]]; then
      { "$gt" drop-kinds --kinds "$drop" <"$rendered" >"$rendered.served" && mv "$rendered.served" "$rendered"; } || return 1
    fi
  fi
  # checking if the overlay holds any object, if not theres nothing to apply
  grep -q '[^[:space:]]' "$rendered" || { say "the translation holds no object for $to, nothing is applied"; return 0; }
  gt_cap_learn "$rendered" || { say "the redactor couldnt read $rendered, so its Secrets' values arent known, it isnt applied"; return 1; }
  gt_claims_wait "$kubeconfig" "$to" "$rendered" || return 1
  gt_kc "$kubeconfig" apply --server-side -f "$rendered" >/dev/null
}

# gt_served takes a kubeconfig, an apiVersion and a kind, and prints true when the cluster's discovery serves the kind, false when it doesnt
# it reads the API server's own lists, /api or /apis for the versions it serves, then the version's resources, the lists kubectl's own mapping comes from,
# and a read that fails, or an answer that isnt one of those lists, is never taken as not served
gt_served() {
  local kubeconfig=$1 gv=$2 kind=$3 root list found
  case $gv in
    */*) root=/apis ;;
    *) root=/api ;;
  esac
  list=$(gt_read "the API versions the cluster serves, by discovery" gt_kc "$kubeconfig" get --raw "$root") || return 1
  # checking if the cluster serves the version at all, if not the kind isnt served, a group's list is an APIGroupList, the core's APIVersions
  found=$(jq -r --arg gv "$gv" '(if .kind == "APIGroupList" then [.groups[]?.versions[]?.groupVersion] elif .kind == "APIVersions" then .versions
    else error("not discovery") end) | index($gv) != null' <<<"$list" 2>/dev/null) || found=""
  case $found in
    true) ;;
    false) echo false; return 0 ;;
    *) say "couldnt read the cluster's discovery at $root, the answer isnt a list of versions"; return 1 ;;
  esac
  list=$(gt_read "the resources of $gv, by discovery" gt_kc "$kubeconfig" get --raw "$root/$gv") || return 1
  # a subresource's name has a slash, like deployments/scale, and names its parent's kind or another, so only the resources themselves count
  found=$(jq -r --arg k "$kind" 'if .kind == "APIResourceList" then [.resources[]? | select((.name // "") | contains("/") | not) | .kind] | index($k) != null
    else error("not discovery") end' <<<"$list" 2>/dev/null) || found=""
  case $found in
    true | false) echo "$found" ;;
    *) say "couldnt read the resources of $gv, the answer isnt a list of resources"; return 1 ;;
  esac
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
    if versions=$(exec 2>>"$err"; gt_versions "$kubeconfig") && raw=$(
      exec 2>>"$err"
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

# probe_kind_served takes a kubeconfig, namespace, object and the case's manifest, and reads whether the cluster serves each kind of the manifest
# the manifest is the source's, so on a target it shows whether the target's API serves the kind at all
# the answer is the cluster's discovery, see gt_served, never an apply's error text, and a kind it serves is then dry-run server-side,
# whose run, or a webhook's refusal, says the API server took the kind, any other failure is a dry-run that didnt run
# a dry-run that didnt run keeps kubectl's output in a raw file and names it, since that output can hold the object's values
probe_kind_served() {
  local kubeconfig=$1 ns=$2 manifest=$4 kinds gv kind served disc='[]' out rc=0 keep
  kinds=$("$gt" kinds <"$manifest") && [[ -n $kinds ]] || { say "couldnt read the kinds of $manifest"; return 1; }
  while IFS=$'\t' read -r gv kind; do
    served=$(gt_served "$kubeconfig" "$gv" "$kind") || return 1
    disc=$(jq -c --arg gv "$gv" --arg k "$kind" --argjson s "$served" '. + [{apiVersion: $gv, kind: $k, served: $s}]' <<<"$disc") || return 1
  done <<<"$kinds"
  # checking if discovery left a kind out, if so thats the answer, and theres nothing for a dry-run to say
  if ! jq -e 'all(.served)' >/dev/null <<<"$disc"; then
    jq -cn --argjson d "$disc" '{discovery: $d}'
    return 0
  fi
  out=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" apply --dry-run=server -f "$manifest" 2>&1) || rc=$?
  ((rc == 0)) || [[ $out == *"admission webhook"* && $out == *"denied the request"* ]] || {
    keep=$(gt_raw dry-run) && printf '%s\n' "$out" >"$keep"
    say "couldnt dry-run the manifest on the cluster, kubectl exited $rc, its output is in ${keep:-no file}"
    return 1
  }
  jq -cn --argjson d "$disc" --argjson rc "$rc" --arg out "$out" '{discovery: $d, dry_run_exit: $rc, dry_run_output: $out}'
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

# probe_storage_class takes a kubeconfig, namespace and a claim, and prints the claim, the cluster's StorageClasses, the claim's events, and a claim naming no class
# as a server-side dry-run gives it back, with the class the DefaultStorageClass admission named, nothing of the dry-run is stored
# the claim is one nothing mounts, so its class never makes a disk, and a server-side dry-run of a class checks its schema only, never its parameters,
# so its fact says dry-run, not built live, the storage-provision probe on setdrift-fixture is the one that has the driver build a disk
# the claim's events are how the cluster binds it, the PV controller's WaitForFirstConsumer for a claim it holds for a Pod, a provisioning event for one it doesnt,
# so a claim of a class that exists, with neither yet, isnt read, and gt_probe reads it again
probe_storage_class() {
  local kubeconfig=$1 ns=$2 object=$3 claim uid classes admitted events
  claim=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  uid=$(jq -r '.metadata.uid // ""' <<<"$claim") || uid=""
  [[ $uid =~ ^[A-Za-z0-9-]+$ ]] || { say "couldnt read the uid of $object"; return 1; }
  classes=$(gt_read "the cluster's StorageClasses" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get storageclass -o json) || return 1
  # the events about this claim only, by its uid, so an event about another object, or a claim of the same name before, never says how this one binds
  events=$(gt_read "the events of $object" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get events \
    --field-selector "involvedObject.kind=PersistentVolumeClaim,involvedObject.name=${object#persistentvolumeclaim/},involvedObject.uid=$uid" -o json) || return 1
  jq -e '.items | type == "array"' >/dev/null 2>&1 <<<"$events" || { say "couldnt read the events of $object, the answer lists none"; return 1; }
  if jq -e --argjson classes "$classes" '(.spec.storageClassName // "") as $c | $c != "" and ((.spec.volumeName // "") == "")
    and ([$classes.items[]? | select(.metadata.name == $c)] | length > 0)' >/dev/null 2>&1 <<<"$claim" &&
    ! jq -e --arg uid "$uid" '[.items[] | select((.involvedObject.uid // "") == $uid) | .reason // "" | select(test("^(WaitForFirstConsumer|WaitForPodScheduled|Provisioning|ExternalProvisioning|ProvisioningSucceeded)$"))] | length > 0' >/dev/null 2>&1 <<<"$events"; then
    say "how the cluster binds $object isnt seen yet, it has no binding or provisioning event"
    return 1
  fi
  admitted=$(gt_read "the class a claim naming none is given, by a server-side dry-run" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" \
    create --dry-run=server -o json -f - <<<'{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": {"name": "sd-gt-default-class"},
      "spec": {"accessModes": ["ReadWriteOnce"], "resources": {"requests": {"storage": "1Gi"}}}}') || return 1
  jq -cn --argjson claim "$claim" --argjson classes "$classes" --argjson admitted "$admitted" --argjson events "$events" \
    '{claim: $claim, storageclasses: $classes, admitted: $admitted, events: {items: [$events.items[] | {reason, type, count, uid: (.involvedObject.uid // "")}]}}' ||
    { say "couldnt read the claim, the classes, the events or the dry-run's answer"; return 1; }
}

# gt_classes_delete takes a kubeconfig and a namespace of the run, or none for the whole run, and deletes the StorageClasses the run applied for it,
# found by the run's label and the case's namespace label, each one named for a namespace of the run, sd-gt-<run>-, refusing any other,
# a class is cluster-scoped, so the namespace's delete never takes it, and the claims of the case are gone first, a class holds no disk of its own
gt_classes_delete() {
  local kubeconfig=$1 ns=${2:-} sel out n err
  sel="$gt_label=$gt_run"
  if [[ -n $ns ]]; then
    [[ $ns == sd-gt-$gt_run-* ]] || { say "REFUSED: $ns isnt a namespace of run $gt_run"; return 1; }
    sel+=",setdrift.io/e2e-namespace=$ns"
  fi
  err=$(gt_raw "classes-$gt_run") || return 1
  out=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get storageclass -l "$sel" -o name 2>"$err") || {
    say "FAILED: couldnt list the StorageClasses of run $gt_run, kubectl's output is in $err"
    return 1
  }
  rm -f "$err"
  for n in $out; do
    [[ $n == storageclass.storage.k8s.io/sd-gt-$gt_run-* ]] || { say "REFUSED: $n carries the run's label but isnt named for its namespace"; return 1; }
    kubectl --kubeconfig "$kubeconfig" --request-timeout=60s delete "$n" --ignore-not-found >/dev/null || { say "FAILED: couldnt delete $n"; return 1; }
  done
}

# gt_ns_delete takes a kubeconfig and a namespace of the run and deletes it, waiting until its gone, refusing any other namespace
# what kubectl says goes to a raw file a failure names, kept, and removed when the delete went well
gt_ns_delete() {
  local kubeconfig=$1 ns=$2 out err secs
  [[ $ns == sd-gt-$gt_run-* ]] || { say "REFUSED: $ns isnt a namespace of run $gt_run"; return 1; }
  err=$(gt_raw "delete-$ns") || return 1
  # clearing finalizers the cases put on their own ConfigMaps, which would hold the namespace terminating, a failed read fails the delete
  # only a ConfigMap that has finalizers is patched, and every call is retried on a transient error, like a TLS handshake timeout,
  # so a blip of the API server never leaves a namespace behind
  out=$(gt_kc "$kubeconfig" -n "$ns" get configmap -o json 2>>"$err") || {
    say "FAILED: couldnt read the ConfigMaps of $ns, kubectl's output is in $err"
    return 1
  }
  out=$(jq -r '.items[] | select((.metadata.finalizers // []) | length > 0) | "configmap/\(.metadata.name)"' <<<"$out") || {
    say "FAILED: couldnt read the ConfigMaps of $ns, the answer lists none"
    return 1
  }
  local o
  for o in $out; do
    gt_kc "$kubeconfig" -n "$ns" patch "$o" --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null 2>>"$err" || {
      say "FAILED: couldnt clear the finalizers of $o in $ns, kubectl's output is in $err"
      return 1
    }
  done
  gt_kc "$kubeconfig" delete ns "$ns" --ignore-not-found --wait=false >/dev/null 2>>"$err" ||
    { say "FAILED: couldnt delete $ns, kubectl's output is in $err"; return 1; }
  secs=$("$gt" deadline --delete load-balancer) || return 1
  # the call's deadline is past the wait's own, so a slow delete is never cut and read as still there
  E2E_CLI_DEADLINE=$((secs + 60)) kubectl --kubeconfig "$kubeconfig" --request-timeout=60s wait --for=delete "ns/$ns" --timeout="${secs}s" >/dev/null 2>&1 || true
  # checking its gone with a read that must succeed, an error, like a lost connection, is never read as gone
  out=$(gt_kc "$kubeconfig" get ns "$ns" --ignore-not-found -o name 2>>"$err") || {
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
  out=$(gt_kc "$kubeconfig" -n "$ns" get services,ingresses -o json 2>"$err") || {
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
  list=$(gt_kc "$kubeconfig" get ns -l "$gt_label=$gt_run" -o jsonpath='{.items[*].metadata.name}' 2>>"$err") || {
    say "FAILED: couldnt list the namespaces of run $gt_run on $kubeconfig, kubectl's output is in $err"
    return 1
  }
  for ns in $list; do
    [[ $ns == sd-gt-$gt_run-* ]] || { say "REFUSED: $ns carries the run's label but isnt its namespace"; fails=$((fails + 1)); continue; }
    # a namespace is deleted only once what it holds is recorded, the sweep finds the cloud's resources by that record
    gt_record "$kubeconfig" "$ns" "$record" || { say "FAILED: couldnt record namespace $ns, so it isnt deleted"; fails=$((fails + 1)); continue; }
    gt_ns_delete "$kubeconfig" "$ns" || { say "FAILED: namespace $ns didnt go"; fails=$((fails + 1)); }
  done
  gt_classes_delete "$kubeconfig" || fails=$((fails + 1))
  # listing the run's namespaces again, so one the run made while this ran, or one that didnt go, isnt missed
  list=$(gt_kc "$kubeconfig" get ns -l "$gt_label=$gt_run" -o name 2>>"$err") || {
    say "FAILED: couldnt list the namespaces of run $gt_run on $kubeconfig again, kubectl's output is in $err"
    return 1
  }
  rm -f "$err"
  [[ -z $list ]] || { say "FAILED: run $gt_run still has $(tr '\n' ' ' <<<"$list")on $kubeconfig"; fails=$((fails + 1)); }
  ((fails == 0))
}

# gt_locked takes a lock folder and a command, and runs the command only while it holds the lock, giving back 2 when another holds it
# the lock is taken with e2e_mkdir_once, since the mkdir of uutils coreutils, which Ubuntu 26.04 ships, can let two racers both take it
# it is held in a subshell whose EXIT trap gives it back, so however that ends, a failed read, an arithmetic error, an exit, a ctrl-c, a TERM or a HUP, it is given back
# a ctrl-c, TERM or HUP that comes while the lock is taken is kept until the trap is set, and the take itself ignores them,
# so a take is never cut between the mkdir and the trap, which would leave the lock made and held by no one
# the command runs in a subshell of its own, so a trap it sets never replaces the one that gives the lock back
gt_locked() {
  local lock=$1
  shift
  (
    sig=0
    trap 'sig=130' INT
    trap 'sig=143' TERM
    trap 'sig=129' HUP
    (trap '' INT TERM HUP && e2e_mkdir_once "$lock") || exit "$((sig ? sig : 2))"
    # the trap reads a global of the subshell, since bash drops the function's locals before an EXIT trap runs
    gt_lock_held=$lock
    trap 'rmdir "$gt_lock_held" 2>/dev/null || { say "FAILED: couldnt give the lock $gt_lock_held back"; exit 1; }' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    trap 'exit 129' HUP
    ((sig == 0)) || exit "$sig"
    rc=0
    ("$@") || rc=$?
    exit "$rc"
  )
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

# the GCP trial runs at most 8 vCPUs at once, GT_GCP_VCPU_CAP sets another cap for a project whose CPUS_ALL_REGIONS quota is higher,
# never above it, like the GCP fixture's 12, so a 6-way run's Autopilot work fits beside the fixture's nodes
gt_gcp_vcpu_cap=${GT_GCP_VCPU_CAP:-8}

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
