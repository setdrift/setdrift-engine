#!/usr/bin/env bash
# holds the cluster side of the ground-truth runner, sourced by run.sh, applying, waiting for probes and cleaning up by the run's label and namespaces
# every object it applies carries setdrift.io/e2e-run=<run> and sits in a namespace starting sd-gt-<run>-, so cleanup and the sweep find only the run's
# it runs on the bash 3.2 macOS ships, so no associative arrays or mapfile
#
# the caller sets gt (the comparer binary), gt_run (the run's id), gt_work (the run folder) and gt_lib (this folder), and sources ../e2e-lib.sh first for say and retry

gt_label=setdrift.io/e2e-run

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
  kubectl kustomize "$dir" | "$gt" renamespace --from "$from" --to "$to" --run "$gt_run" >"$rendered" || return 1
  gt_ns_make "$kubeconfig" "$to" || return 1
  gt_kc "$kubeconfig" apply --server-side -f "$rendered" >/dev/null
}

# gt_versions takes a kubeconfig and prints the cluster's version and its load balancer controller's image tag as a JSON object, recorded with every fact
gt_versions() {
  local kubeconfig=$1 kv lbc
  kv=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s version -o json 2>/dev/null | jq -r '.serverVersion.gitVersion // "unknown"') || kv=unknown
  lbc=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get deploy -A -o json 2>/dev/null |
    jq -r '[.items[].spec.template.spec.containers[].image | select(test("aws-load-balancer-controller:"))][0] // "" | split(":")[1] // "none"') || lbc=none
  jq -cn --arg kv "$kv" --arg lbc "${lbc:-none}" '{kubernetes: $kv, "aws-load-balancer-controller": $lbc}'
}

# gt_probe takes the cloud, probe, kubeconfig, namespace, object, deadline in seconds, out file, case, side, run key and the case's manifest
# it calls probe_<probe>, from lib/probe-<cloud>.sh or this file, every 15 seconds until it prints a fact or the deadline passes
# a deadline that passes writes a fact with the error and the namespace's events in the run folder, never a blind retry
gt_probe() {
  local cloud=$1 probe=$2 kubeconfig=$3 ns=$4 object=$5 deadline=$6 out=$7 id=$8 side=$9 key=${10} manifest=${11}
  local fn=probe_${probe//-/_} start raw versions
  start=$(date +%s)
  versions=$(gt_versions "$kubeconfig")
  while :; do
    # invoking the cloud's probe, it prints the raw answers as one JSON object when what it reads is ready, and fails while it isnt
    # the cloud's probes come in a subshell, so the three clouds' probe_ functions of one name never meet
    if raw=$(
      # shellcheck source=/dev/null
      source "$gt_lib/probe-$cloud.sh" && "$fn" "$kubeconfig" "$ns" "$object" "$manifest"
    ) 2>>"$gt_work/probes.log"; then
      jq -cn --arg case "$id" --arg side "$side" --arg run "$key" --arg cloud "$cloud" --arg probe "$probe" --argjson raw "$raw" --argjson v "$versions" \
        '{case: $case, side: $side, run: $run, cloud: $cloud, probe: $probe, raw: $raw, versions: $v}' >"$out"
      return 0
    fi
    if (($(date +%s) - start >= deadline)); then
      say "the $probe probe of $id ($side) passed its deadline of $deadline seconds"
      kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get events -o wide >"$out.events" 2>&1 || true
      jq -cn --arg case "$id" --arg side "$side" --arg run "$key" --arg cloud "$cloud" --arg probe "$probe" --argjson v "$versions" --arg e "deadline of $deadline seconds passed, events in $out.events" \
        '{case: $case, side: $side, run: $run, cloud: $cloud, probe: $probe, raw: {}, versions: $v, error: $e}' >"$out"
      return 1
    fi
    sleep 15
  done
}

# gt_object_json takes a kubeconfig, a namespace and kind/name and prints the object as JSON, failing when it isnt there
gt_object_json() { kubectl --kubeconfig "$1" --request-timeout=60s -n "$2" get "$3" -o json; }

# gt_lb_ready takes a Service or Ingress as JSON and succeeds when its status has an address
gt_lb_ready() { jq -e '(.status.loadBalancer.ingress // []) | length > 0' >/dev/null <<<"$1"; }

# probe_kind_served takes a kubeconfig, namespace, object and the case's manifest and dry-runs the manifest server-side
# the manifest is the source's, so on a target it shows whether the target's API serves the kind at all
probe_kind_served() {
  local kubeconfig=$1 ns=$2 manifest=$4 out rc=0
  out=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" apply --dry-run=server -f "$manifest" 2>&1) || rc=$?
  jq -cn --argjson rc "$rc" --arg out "$out" '{dry_run_exit: $rc, dry_run_output: $out}'
}

# probe_finalizer takes a kubeconfig, namespace and object, deletes the object, waits 30 seconds and says whether it stayed
# it then takes the finalizers off, so cleanup never waits on an object the probe left terminating
probe_finalizer() {
  local kubeconfig=$1 ns=$2 object=$3 present=false
  kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get "$object" >/dev/null || return 1
  kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" delete "$object" --wait=false >/dev/null || return 1
  sleep 30
  if kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get "$object" >/dev/null 2>&1; then
    present=true
    kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" patch "$object" --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null || true
  fi
  jq -cn --argjson p "$present" '{present_after_delete: $p}'
}

# probe_ingress_class takes a kubeconfig, namespace and an Ingress and prints the Ingress and the cluster's IngressClasses
probe_ingress_class() {
  local kubeconfig=$1 ns=$2 object=$3 ing classes
  ing=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  classes=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get ingressclass -o json) || return 1
  jq -cn --argjson ingress "$ing" --argjson c "$classes" '{ingress: $ingress, ingressclasses: $c}'
}

# probe_components takes a kubeconfig and prints the cluster's Deployments, which hold the controllers' images
probe_components() {
  local deps
  deps=$(kubectl --kubeconfig "$1" --request-timeout=60s get deploy -A -o json) || return 1
  jq -c '{deployments: {items: [.items[] | {spec: {template: {spec: {containers: [.spec.template.spec.containers[] | {image}]}}}}]}}' <<<"$deps"
}

# gt_cleanup_cluster takes a kubeconfig and deletes the run's namespaces on that cluster, never another
# the namespaces go by the run's label, each checked against the run's prefix first
gt_cleanup_cluster() {
  local kubeconfig=$1 ns fails=0
  for ns in $(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get ns -l "$gt_label=$gt_run" -o jsonpath='{.items[*].metadata.name}' 2>/dev/null); do
    [[ $ns == sd-gt-$gt_run-* ]] || { say "REFUSED: $ns carries the run's label but isnt its namespace"; fails=$((fails + 1)); continue; }
    # clearing finalizers the cases put on their own objects, which would hold the namespace terminating
    kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get configmap -o name 2>/dev/null | while read -r o; do
      kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" patch "$o" --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null 2>&1 || true
    done
    kubectl --kubeconfig "$kubeconfig" --request-timeout=300s delete ns "$ns" --wait=true >/dev/null || fails=$((fails + 1))
  done
  ((fails == 0))
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
