#!/usr/bin/env bash
# runs the bad user values of test/e2e/groundtruth/values on a fixture run, sourced by fixture.sh
# first SetDrift's half, which needs no cluster: translate must refuse, ask about or warn of each value, or the case is marked as not caught yet
# then the cloud's half: each value is applied as written, in a namespace of the run, and what the cloud did is recorded in values-cloud.tsv,
# refused (by the API server or an event), accepted, public (a load balancer anyone could reach, its source ranges let nobody in) or undetermined
# a value the case says the cloud refuses that it accepted, or one it misreads that it refused, fails the run, record and undetermined never do
# everything applied carries the run's label, so the run's cleanup deletes it, with any disk or load balancer a value wrongly made
# E2E_VALUES=off skips both halves, E2E_VALUES_SECONDS bounds the wait for the cloud, 300 by default
#
# the caller sources e2e-lib.sh and fixture-lib.sh first, and sets cloud, e2e_ctx, e2e_keep, e2e_root and work

# values_outcome takes a kind, pvc or service, and the object's name, and prints refused, accepted or public with the reason, nothing while its undecided
values_outcome() {
  local kind=$1 name=$2 obj events why
  obj=$(kc -n "$values_ns" get "$kind" "$name" -o json) || return 1
  events=$(kc -n "$values_ns" get events --field-selector "involvedObject.name=$name" -o json) || return 1
  why=$(jq -r '[.items[] | select(.reason | test("ProvisioningFailed|SyncLoadBalancerFailed|FailedBuildModel|FailedDeployModel|CreatingLoadBalancerFailed|Invalid")) | .message][0] // "" | gsub("[\t\n]"; " ")' <<<"$events")
  if [[ $kind == pvc ]]; then
    if [[ $(jq -r .status.phase <<<"$obj") == Bound ]]; then
      echo "accepted bound"
    elif [[ -n $why ]]; then
      echo "refused $why"
    fi
    return 0
  fi
  local addr
  addr=$(jq -r '.status.loadBalancer.ingress[0] // {} | .ip // .hostname // ""' <<<"$obj")
  if [[ -n $addr ]]; then
    # a private address, or an internal NLB's name, is internal
    if [[ $addr =~ ^(10\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.|internal-) ]]; then echo "accepted internal $addr"; else echo "public $addr"; fi
  elif [[ -n $why ]]; then
    echo "refused $why"
  fi
}

# values_verdict takes what the case expects and what the cloud did, and fails on the two that contradict the case
values_verdict() {
  case $1:$2 in
    refuses:accepted | refuses:public | misreads:refused) return 1 ;;
  esac
}

# values_cloud applies each value the fixture's cloud has, waits for what the cloud does with it, and checks it against the case
values_cloud() {
  [[ ${E2E_VALUES:-} != off ]] || { say "NOTE: the bad user values are off (E2E_VALUES=off)"; return 0; }
  local dir=$work/values id variant expect kind name file out driver="" end got wrong=0
  values_ns=$(fx_prefix)values
  mkdir -p "$dir"
  say "checking translate catches each bad value of the target profile"
  check "translate refuses, asks about or warns of bad values, but those marked as not caught yet" \
    go test -C "$e2e_root" -count=1 -run '^(TestValueCasesLoad|TestBadUserValues)$' ./test/e2e/groundtruth
  VALUES_PLAN="$dir" VALUES_CLOUD="$cloud" VALUES_PREFIX="$(fx_prefix)" VALUES_NAMESPACE="$values_ns" \
    go test -C "$e2e_root" -count=1 -run '^TestValuesPlan$' ./test/e2e/groundtruth >/dev/null || return 1
  # EKS Auto Mode's storage driver has another name than the add-on's
  if [[ $cloud == aws ]]; then driver=$(e2e_eks_ebs_provisioner "$e2e_ctx") || return 1; fi
  kc create namespace "$values_ns" --dry-run=client -o yaml | fx_render - | kc apply -f - >/dev/null || return 1
  out=$e2e_keep/values-cloud.tsv
  : >"$out"
  : >"$dir/waiting"
  # the plan is read on fd 3, so nothing in the loop can take its lines from stdin
  while IFS=$'\t' read -r -u 3 id variant expect kind name file; do
    [[ -z $driver ]] || sed "s|^provisioner: ebs\.csi\.aws\.com\$|provisioner: $driver|" "$file" >"$file.tmp"
    [[ -z $driver ]] || mv "$file.tmp" "$file"
    if got=$(fx_apply "$file" 2>&1); then
      printf '%s\t%s\t%s\t%s\t%s\n' "$id" "$variant" "$expect" "$kind" "$name" >>"$dir/waiting"
    elif grep -qE 'is invalid|Invalid value|cannot unmarshal|admission webhook .* denied|Unsupported value|error validating|BadRequest' <<<"$got"; then
      printf '%s\t%s\t%s\trefused\t%s\n' "$id" "$variant" "$expect" "$(tr '\t\n' '  ' <<<"$got")" >>"$out"
    else
      # not the cloud's answer to the value, like a blip, so nothing is concluded from it
      printf '%s\t%s\t%s\tundetermined\t%s\n' "$id" "$variant" "$expect" "$(tr '\t\n' '  ' <<<"$got")" >>"$out"
    fi
  done 3<"$dir/plan.tsv"
  say "waiting for the cloud to answer $(wc -l <"$dir/waiting" | tr -d ' ') values"
  end=$(( $(date +%s) + ${E2E_VALUES_SECONDS:-300} ))
  while [[ -s $dir/waiting ]]; do
    : >"$dir/still"
    while IFS=$'\t' read -r id variant expect kind name; do
      got=$(values_outcome "$kind" "$name") || got=""
      if [[ -n $got ]]; then
        printf '%s\t%s\t%s\t%s\t%s\n' "$id" "$variant" "$expect" "${got%% *}" "${got#* }" >>"$out"
      else
        printf '%s\t%s\t%s\t%s\t%s\n' "$id" "$variant" "$expect" "$kind" "$name" >>"$dir/still"
      fi
    done <"$dir/waiting"
    mv "$dir/still" "$dir/waiting"
    (( $(date +%s) < end )) || break
    [[ ! -s $dir/waiting ]] || sleep "${E2E_VALUES_POLL:-10}"
  done
  while IFS=$'\t' read -r id variant expect kind name; do
    printf '%s\t%s\t%s\tundetermined\tno answer in time\n' "$id" "$variant" "$expect" >>"$out"
  done <"$dir/waiting"
  while IFS=$'\t' read -r id variant expect got _; do
    if values_verdict "$expect" "$got"; then
      say "    $id $variant: the case says $expect, the cloud: $got"
    else
      say "    WRONG: $id $variant: the case says $expect, the cloud: $got"
      wrong=$((wrong + 1))
    fi
  done <"$out"
  say "what the cloud did with each value, with its words, is in $out"
  check "the cloud did with each bad value what its case says" test "$wrong" = 0
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
