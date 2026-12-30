#!/usr/bin/env bash
# holds the restore steps of kind.sh, sourced by it when E2E_RESTORE=1, so every pull request proves an export restores onto a fresh cluster
# they follow the RESTORE.md of the export into a second, empty kind cluster, its own commands in order, so a regression in the playbook fails here
# then they wait for the restored workloads, check the copied Secrets match the source's by hash, and count setdrift verify against the new cluster
#
# where the playbook offers a choice, this takes one, as restore.sh does on EKS
#   - Secrets, option A, copied from the source cluster, the values go from one cluster to the other and never touch disk
#   - the source keeps its volumes, kind's local-path data cant move, so each claim gets a new, empty volume
# and it skips what kind cant do
#   - cloud resources, kind runs no ACK, and handing one over would delete the source's object
#   - option B, filling in the redacted files by hand, and option C, a kind cluster has no secret manager
#
# the caller has set name, context, work, setdrift and e2e_keep, made the target cluster restore_context, and sourced cloud-run.sh for say and check

# restore_skip takes a block of RESTORE.md and prints why its not run, or nothing when it runs
restore_skip() {
  case $1 in
    SRC=*) echo "the settings, set by kind.sh" ;;
    *'persistentVolumeReclaimPolicy'*) echo "the source keeps its volumes, local-path data cant move" ;;
    *'services.k8s.aws/'*) echo "cloud resources, kind runs no ACK" ;;
    *'# filled in by'*) ;;
    *--field-manager=setdrift-restore\ -f\ redacted/*) echo "option B, the redacted files need the real values, option A copied them" ;;
    *'apply -k external-secrets/'*) echo "option C, kind has no secret manager, option A copied the values" ;;
  esac
}

# restore_blocks takes the export's cluster folder and prints the sh blocks of its RESTORE.md, in order, each ending in a NUL
restore_blocks() {
  awk '/^```sh$/ { inblock = 1; next }
       /^```$/ && inblock { inblock = 0; printf "%c", 0; next }
       inblock { print }' "$1/RESTORE.md"
}

# restore_apply runs the playbook's apply, tried up to five times 20 seconds apart, as a webhook not serving yet refuses some objects and the apply is idempotent
restore_apply() {
  local try log
  for try in 1 2 3 4 5; do
    # kubectl's output names the cluster's objects, so it goes to a raw file the terminal only names
    log=$(e2e_raw restore-apply) || return 1
    kubectl --context "$DST" apply --server-side -k . >"$log" 2>&1 && return 0
    say "apply try $try failed, again in 20s, kubectl's output is in $log"
    sleep 20
  done
  say "the apply failed five times, kubectl's output is in $log"
  return 1
}

# restore_follow takes the export's cluster folder and runs each block of its RESTORE.md the steps dont skip, one line at a time, in that folder
# a line that fails is counted, and kept with its output in a raw file the terminal names, so one bad command doesnt hide the rest of the playbook
# a line comes from RESTORE.md, which names the cluster's objects, so the terminal shows only its command and block numbers
restore_follow() {
  local root=$1 block line why rc n=0 log what
  helm create "$work/chart" >/dev/null
  sed -i.bak 's#repository: nginx#repository: public.ecr.aws/nginx/nginx#; s#tag: ""#tag: "1.27"#' "$work/chart/values.yaml"
  restore_failed=0
  while IFS= read -r -d '' block; do
    n=$((n + 1))
    # checking if the block is skipped, if so its first line says why
    if why=$(restore_skip "$block") && [[ -n $why ]]; then
      say "skipped block $n ($why)"
      continue
    fi
    # checking if its the apply, if so its retried as a whole
    if [[ $block == *'apply --server-side -k .'* ]]; then
      say "applying the export"
      (cd "$root" && restore_apply) || { say "FAILED: the apply"; restore_failed=$((restore_failed + 1)); }
      continue
    fi
    # checking if its the check of the result, if so its left to the checks after the playbook
    [[ $block == *'setdrift verify'* ]] && continue
    while IFS= read -r line; do
      [[ -z $line || $line == \#* ]] && continue
      # the fixture's local chart has no repository, so its generated again as populate.sh made it
      line=${line//<repo>\/chart/$work/chart}
      what=$(e2e_cmd_name "$line")
      log=$(e2e_raw "restore-${what%%=*}") || { restore_failed=$((restore_failed + 1)); continue; }
      printf '$ %s\n' "$line" >"$log"
      say "block $n: $what, in $log"
      rc=0
      # TMPDIR is the work folder, so the Helm values the playbook reads from the source are removed with it
      (cd "$root" && TMPDIR=$work && eval "$line") </dev/null >/dev/null 2>>"$log" || rc=$?
      if ((rc != 0)); then
        say "FAILED: block $n's $what exited $rc, the line and its output are in $log"
        restore_failed=$((restore_failed + 1))
      fi
    done <<<"$block"
  done < <(restore_blocks "$root")
}

# restore_pending prints each Deployment and StatefulSet of the target whose rollout hasnt finished, as namespace/kind/name
# finished is what kubectl rollout status waits for, every replica updated and ready and no old Pod left
# counting ready replicas alone can pass mid rollout restart and fail a moment later, while an old Pod and its surge replacement are both ready
restore_pending() {
  local out
  out=$(kubectl --context "$DST" --request-timeout=20s get deployments,statefulsets -A -o json) || return 1
  jq -r '.items[] | .spec.replicas as $want | .status as $s |
    select(($s.observedGeneration // 0) < .metadata.generation
      or ($s.updatedReplicas // 0) < $want
      or ($s.readyReplicas // 0) < $want
      or (.kind == "Deployment" and ($s.replicas // 0) > ($s.updatedReplicas // 0))
      or (.kind == "StatefulSet" and $s.currentRevision != $s.updateRevision)) |
    "\(.metadata.namespace)/\(.kind)/\(.metadata.name)"' <<<"$out"
}

# restore_settled succeeds once every Deployment and StatefulSet of the target is ready
restore_settled() {
  local out
  out=$(restore_pending) || return 1
  [[ -z $out ]]
}

# restore_dump writes the target's Pods, a describe of each Pod not Running and Ready with its events, and the recent events, into a raw file it names
# a describe shows which Secret an env var reads, never its value, but it names the cluster's objects, so the job's log only names the file
restore_dump() {
  local k="kubectl --context $DST --request-timeout=20s" dump
  dump=$(e2e_raw restore-dump) || return 0
  {
    echo "--- the target's Pods"
    $k get pods -A -o wide || true
    echo "--- the target's Pods not Ready"
    $k get pods -A --no-headers 2>/dev/null | awk '{split($3, r, "/"); if (r[1] != r[2] || ($4 != "Running" && $4 != "Completed")) print $1, $2}' |
      while read -r ns pod; do $k -n "$ns" describe pod "$pod"; done || true
    echo "--- the target's last 40 events"
    $k get events -A --sort-by=.lastTimestamp 2>&1 | tail -40 || true
  } >"$dump" 2>&1
  say "the target's Pods, the describe of those not Ready and its last 40 events are in $dump"
}

# restore_same_secret takes a namespace and a Secret and succeeds when the target's holds the source's values, compared by hash, never printed
restore_same_secret() {
  local a b
  a=$(kubectl --context "$SRC" -n "$1" get secret "$2" -o jsonpath='{.data}' | shasum -a 256)
  b=$(kubectl --context "$DST" -n "$1" get secret "$2" -o jsonpath='{.data}' | shasum -a 256)
  [[ $a == "$b" ]]
}

# kind_restore takes the export folder, follows its RESTORE.md into the target cluster and checks the result
kind_restore() {
  local exp=$1 root
  root=$(first_of "$exp/clusters/*")
  # SRC and DST are the names RESTORE.md's commands use, exported so the helm and kubectl lines it runs see them
  export SRC=$context DST=$restore_context
  say "following RESTORE.md into $DST"
  restore_follow "$root"
  check "every RESTORE.md command that ran passed" test "$restore_failed" = 0

  say "waiting for the restored workloads"
  e2e_wait_until 300 "every restored Deployment and StatefulSet ready" restore_settled || {
    say "not ready: $(restore_pending 2>/dev/null | e2e_raw_list "workloads not ready")"
    restore_dump
  }
  check "every restored Deployment and StatefulSet is ready" restore_settled
  check "Flux applied podinfo again on the target" \
    test "$(kubectl --context "$DST" -n flux-system get kustomization/podinfo -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = True
  check "the copied Secret sd-apps/web-db holds the source's values" restore_same_secret sd-apps web-db
  check "the copied Secret sd-imperative/api-key holds the source's values" restore_same_secret sd-imperative api-key

  say "verifying the export against $DST"
  local verify=$e2e_keep/verify-restore
  check "verify passes on the restored cluster" "$setdrift" verify --context "$DST" -o "$verify" "$exp"
  check "verify knows the cluster isnt the export's" grep -q '^| Same cluster as the export | no |$' "$(first_of "$verify/*.md")"
  # the report's summary, its count of objects that would not change, is the result of the run, its rows name the cluster's objects
  say "verify's report is in $(first_of "$verify/*.md")"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
