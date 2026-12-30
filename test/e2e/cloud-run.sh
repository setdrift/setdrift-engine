#!/usr/bin/env bash
# holds the steps an AKS, GKE or fixture e2e run shares, sourced by aks.sh, gke.sh and fixture.sh once their cluster is up and KUBECONFIG names it
# they populate the cluster as populate.sh does for EKS, export it, and check what the export found about the platform and the cluster profile
# then they verify the export against the cluster and diff the snapshot with the live cluster
# each phase prints the time, for pricing a run
#
# the caller sets context to the kubeconfig context, cloud to azure or gcp, and distribution to aks or gke
# it also sets account to the subscription or project the profile should find, work to a scratch directory and e2e_keep to the folder of the run

# say takes a message and prints it to stderr with the UTC time, so each phase shows when it ran
# a cloud id in it loses its account on the way, see e2e_redact_ids in e2e-lib.sh
say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" | e2e_redact_ids >&2; }
# fails counts the checks that failed, the run fails at the end when its above 0, checks_ok those that passed
fails=0
checks_ok=0
# check takes a description and a command, runs the command and prints ok or FAILED
# a failure is counted instead of stopping the run, so every check reports
check() { # description, then a command that must succeed
  local what=$1 out
  shift
  # the command's output, like verify's or diff's, names the cluster's objects, so it goes to a raw file the message names, kept when not empty
  out=$(e2e_raw "check-${1##*/}") || out=/dev/null
  # checking if the command succeeds, if so ok is printed, otherwise FAILED is printed and counted
  if "$@" >"$out" 2>&1; then
    say "ok: $what"
    checks_ok=$((checks_ok + 1))
  else
    say "FAILED: $what, ${1##*/}'s output is in $out"
    fails=$((fails + 1))
  fi
  [[ $out == /dev/null || -s $out ]] || rm -f "$out"
}

# finding the root of the repository and the setdrift binary it builds
e2e_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
setdrift=$e2e_root/bin/setdrift
# sourcing e2e-lib.sh for retry, the gates, phase and the teardown steps
# shellcheck source=e2e-lib.sh
source "$e2e_root/test/e2e/e2e-lib.sh"

# e2e_build builds setdrift from this checkout and checks it names the commit, called before any cluster exists so a broken build costs nothing
e2e_build() {
  local head
  say "building setdrift"
  # invoking make to build setdrift from this checkout, the target is defined in the Makefile
  make -C "$e2e_root" build >/dev/null
  head=$(git -C "$e2e_root" rev-parse --short HEAD)
  # checking if the binary names this commit, if not a stale build would be tested
  "$setdrift" version 2>/dev/null | grep -q "$head" || { say "bin/setdrift doesnt name commit $head"; return 1; }
}

# first_of takes a glob pattern and prints the first path it matches, or nothing, in place of ls piped to head
first_of() {
  local matches
  # shellcheck disable=SC2206
  matches=($1)
  [[ -e ${matches[0]} ]] && echo "${matches[0]}"
}

# e2e_export takes the output folder and runs setdrift export into it with the flags the cloud script set
# an API blip mid-export would read as an engine failure, so a failed export is run once more after the API gate, into a cleared folder
e2e_export() {
  local out=$1
  rm -rf "$out"
  # checking if the export worked, if so its done, its output names the cluster's objects, so it goes to a raw file
  e2e_quiet export "$setdrift" export --context "$context" -o "$out" ${export_flags[@]+"${export_flags[@]}"} && return 0
  say "export failed, gating the API and running it once more"
  gate_api "$context"
  rm -rf "$out"
  e2e_quiet export "$setdrift" export --context "$context" -o "$out" ${export_flags[@]+"${export_flags[@]}"}
}

# cloud_run takes the settings above and runs the shared phases, returning 1 when a check failed so the run fails
# the cloud script has built setdrift before creating its cluster, gated the cluster ready and made e2e_keep, the folder of the run
cloud_run() {
  # checking if the script of the cloud has setup for --cloud, like the test identity in aks.sh, if so its made before populate
  # the identity is made while the API server is fresh and has the populate time to show to the cloud's reads
  if declare -F before_export >/dev/null; then
    phase identity before_export
  fi

  # invoking populate.sh to fill the cluster, with E2E_NO_TOUCH since this cluster has no EKS reaper to tell, its defined in test/e2e/populate.sh
  phase populate env E2E_CONTEXT="$context" E2E_NO_TOUCH=1 E2E_PLATFORM="$distribution" E2E_RUN_DIR="$e2e_keep" "$e2e_root/test/e2e/populate.sh" >&2

  # checking the API and webhooks right before the export, so the export reads a steady cluster
  phase gate-before-export gate_api "$context"
  say "exporting${export_flags:+ with ${export_flags[*]}}"
  phase export e2e_export "$work/export"
  local snap
  snap=$(first_of "$work/export/snapshots/*.json")

  # field takes a python expression over the snapshot, named d, and prints its value, for the checks below
  field() { python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); print(eval(sys.argv[2], {}, {"d": d}))' "$snap" "$1"; }
  check "the platform is $distribution, high confidence" \
    test "$(field 'd["cluster"]["classification"].get("distribution","")+"/"+d["cluster"]["classification"].get("confidence","")')" = "$distribution/high"
  profile='d["inventory"]["profile"]'
  check "the profile's cloud is $cloud" test "$(field "$profile[\"cloud\"].get(\"provider\",\"\")")" = "$cloud"
  check "the profile found the account" test "$(field "$profile[\"cloud\"].get(\"account\",\"\")")" = "$account"
  check "the profile found the network plugin" test -n "$(field "$profile[\"network\"].get(\"cni\",\"\")")"
  check "the profile found the pod network" test -n "$(field "\",\".join($profile[\"network\"].get(\"podCidrs\",[]))")"
  check "the profile found the service network" test -n "$(field "\",\".join($profile[\"network\"].get(\"serviceCidrs\",[]))")"
  check "the profile found components" test "$(field "len($profile.get(\"components\",[]))")" -gt 0
  check "the export wrote cluster_profile/" test -s "$(first_of "$work/export/clusters/*/cluster_profile")/README.md"
  # checking if the script of the cloud checks what --cloud read, if so its checks run
  if declare -F cloud_checks >/dev/null; then
    cloud_checks
  fi

  # keeping the snapshots and verify report of the run outside the repository, in the folder the run made at its start
  # they hold no secret values but do name the cloud account, so they never go into Git
  keep=$e2e_keep
  cp "$work"/export/snapshots/* "$keep"/
  # copying the export too, it holds no secret values, so translate.sh can translate it once the cluster is gone
  cp -R "$work/export" "$keep/export"

  say "verifying"
  # verify is reported but not counted until the rule pack of the platform exists
  # without it the objects of the platform itself, refused by the platform or not patchable, count against the export
  # checking if verify passes, if so ok is printed, otherwise a note says where the report is
  if e2e_quiet verify "$setdrift" verify --context "$context" -o "$keep/verify" "$work/export"; then
    say "ok: verify passes"
  else
    say "NOTE: verify did not pass, not counted until the $distribution platform rule pack exists (report in $keep/verify)"
  fi
  # checking if the Cilium policy fixture was applied, if so verify must have found Cilium enforcing it, counted
  if kubectl --context "$context" -n "$(e2e_ns sd-apps)" get ciliumnetworkpolicy allow-dns >/dev/null 2>&1; then
    check "verify finds Cilium enforcing the CiliumNetworkPolicy" \
      grep -q "CiliumNetworkPolicy.cilium.io object enforced here by Cilium" "$(first_of "$keep/verify/*.md")"
  fi

  say "diffing the snapshot with the live cluster"
  # invoking setdrift diff on the snapshot and the live cluster, kept for a person to read and not counted, it names the cluster's objects
  e2e_quiet diff "$setdrift" diff "$(first_of "$work/export/snapshots/*.pb")" "context:$context" || true

  # the cloud through storage sections of the cluster profile name the account and network, so the terminal only names the file
  say "the cluster profile is in $(first_of "$work/export/clusters/*/cluster_profile")/README.md"

  say "kept the snapshots and verify report in $keep"
  # checking if any check failed, if so the count is printed and the run fails
  [[ $fails == 0 ]] || { say "$fails checks failed"; return 1; }
  say "all checks passed, $checks_ok of $((checks_ok + fails))"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
