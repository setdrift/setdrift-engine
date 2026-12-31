#!/usr/bin/env bash
# holds the steps an AKS, GKE or fixture e2e run shares, sourced by aks.sh, gke.sh and fixture.sh once their cluster is up and KUBECONFIG names it
# they populate the cluster as populate.sh does for EKS, export it, and check what the export found about the platform and the cluster profile
# then they verify the export against the cluster and diff the snapshot with the live cluster
# each phase prints the time, for pricing a run
#
# the caller sets context to the kubeconfig context, cloud to azure or gcp, and distribution to aks or gke
# it also sets account to the subscription or project the profile should find, work to a scratch directory and e2e_keep to the folder of the run

# say takes a message and prints it to stderr with the UTC time, so each phase shows when it ran
say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
# fails counts the checks that failed, the run fails at the end when its above 0, checks_ok those that passed
fails=0
checks_ok=0
# check takes a description and a command, runs the command and prints ok or FAILED
# a failure is counted instead of stopping the run, so every check reports
check() { # description, then a command that must succeed
  local what=$1
  shift
  # checking if the command succeeds, if so ok is printed, otherwise FAILED is printed and counted
  if "$@"; then
    say "ok: $what"
    checks_ok=$((checks_ok + 1))
  else
    say "FAILED: $what"
    fails=$((fails + 1))
  fi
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

# the release namespaces the footprint measures, the agent step's and the Guarded install's
footprint_namespaces=${E2E_FOOTPRINT_NAMESPACES:-setdrift,setdrift-agent}
# footprint_begin starts measuring SetDrift's footprint once the cluster is ready, see footprint.sh; a failure to start warns here, and footprint_end fails on it
# the run's pid goes with it, so a run killed before its cleanup leaves no sampler polling
# only a run that installs SetDrift, see e2e_installs_setdrift, is measured: the footprint fails a run with nothing of SetDrift to measure
footprint_begin() {
  if ! e2e_installs_setdrift "$distribution"; then
    say "footprint: this run installs no SetDrift, so there's no footprint to measure"
    return 0
  fi
  "$e2e_root/test/e2e/footprint.sh" begin --context "$context" --cluster "${E2E_CLUSTER:-${name:-$context}}" --namespaces "$footprint_namespaces" \
    --keep "$e2e_keep" --cloud "$distribution" --owner "$$" ||
    say "WARNING: the footprint didn't start, the run goes on without it"
}
# footprint_mark takes a label and takes an inventory, like after-install
footprint_mark() { "$e2e_root/test/e2e/footprint.sh" mark "$1" --keep "$e2e_keep" || say "WARNING: footprint inventory $1 failed"; }
# footprint_leftovers takes a stage and the namespaces a step just uninstalled, and records what's left, see footprint.sh leftovers:
# namespace right after helm uninstall, before anything else in them is deleted, cluster once they're deleted too
# a leftover, or a check that can't run, is recorded in the footprint folder and footprint_end fails the run on it
footprint_leftovers() { "$e2e_root/test/e2e/footprint.sh" leftovers --stage "$1" --keep "$e2e_keep" --namespaces "$2" || say "WARNING: the footprint's leftovers check failed"; }
# footprint_end stops the measurement and checks the budget, called by the cleanup before the cluster goes; it fails on a breach,
# on a measurement or check that fails, and on a run that installs SetDrift with no footprint begun
footprint_end() { "$e2e_root/test/e2e/footprint.sh" end --keep "$e2e_keep" --cloud "$distribution"; }

# first_of takes a glob pattern and prints the first path it matches, or nothing, in place of ls piped to head
first_of() {
  local matches
  # shellcheck disable=SC2206
  matches=($1)
  [[ -e ${matches[0]} ]] && echo "${matches[0]}"
}

# e2e_export takes the output folder and runs setdrift export into it with the flags the cloud script set
# an API blip mid-export would read as an engine failure, so an export the API server didnt answer runs again into a cleared folder, see e2e_sd,
# and any other export error fails at once
e2e_export() {
  local out=$1
  e2e_sd e2e_fresh "$out" "$setdrift" export --context "$context" -o "$out" ${export_flags[@]+"${export_flags[@]}"} >&2
}

# e2e_hold takes the ground-truth name of the run's cluster, like AWS_AUTO_MODE, and when E2E_HOLD names a folder, holds the cluster for a ground-truth run
# it writes <folder>/<name>.env, setting GT_KUBECONFIG_<name> and GT_NAME_<name>, and <folder>/<name>.kubeconfig, a copy of the run's,
# then waits until <folder>/done exists or E2E_HOLD_MINUTES (240, at most 300) pass, and removes both, the cleanup removes them too
# a script whose reaper reads a last use, like eks-auto.sh, defines e2e_hold_tick, called every 5 minutes of the hold
# a kubeconfig holding a credential, a client key or a token, is never copied, only one whose exec plugin gets a token each time
e2e_hold() {
  [[ -n ${E2E_HOLD:-} ]] || return 0
  local gt=$1 minutes=${E2E_HOLD_MINUTES:-240} end n=0
  if [[ ! $minutes =~ ^[1-9][0-9]{0,2}$ ]] || ((minutes > 300)); then
    say "E2E_HOLD_MINUTES is a number of minutes from 1 to 300, not $minutes, so $name isnt held"
    return 1
  fi
  if grep -qE '^[[:space:]]*(client-key-data|client-key|token|password):' "$KUBECONFIG"; then
    say "the kubeconfig of $name holds a credential, so it isnt copied and $name isnt held"
    return 1
  fi
  mkdir -p "$E2E_HOLD"
  e2e_held=$E2E_HOLD/$gt
  (
    umask 077
    cp "$KUBECONFIG" "$e2e_held.kubeconfig"
    printf 'export GT_KUBECONFIG_%s=%q\nexport GT_NAME_%s=%q\n' "$gt" "$e2e_held.kubeconfig" "$gt" "$name" >"$e2e_held.env"
  )
  say "holding $name for the ground-truth run, source $e2e_held.env, and touch $E2E_HOLD/done when it ends, $minutes minutes at most"
  end=$(($(date +%s) + minutes * 60))
  while [[ ! -e $E2E_HOLD/done ]] && (($(date +%s) < end)); do
    if declare -F e2e_hold_tick >/dev/null && ((n % 10 == 0)); then e2e_hold_tick || say "WARNING: the hold's tick failed, the reaper may tear $name down early"; fi
    n=$((n + 1))
    sleep 30
  done
  [[ -e $E2E_HOLD/done ]] || say "the hold of $name passed $minutes minutes, so it ends now"
  e2e_unhold
}

# e2e_hold_ready checks an E2E_HOLD before the cluster is made, so a hold that would end at once or go unseen by the backstop costs nothing
# a done file left from an earlier hold would end this one as it starts, the run's e2e_claim keeps the backstop off the held cluster
e2e_hold_ready() {
  [[ -n ${E2E_HOLD:-} ]] || return 0
  local minutes=${E2E_HOLD_MINUTES:-240}
  if [[ ! $minutes =~ ^[1-9][0-9]{0,2}$ ]] || ((minutes > 300)); then
    say "E2E_HOLD_MINUTES is a number of minutes from 1 to 300, not $minutes, stopping before creating anything"
    return 1
  fi
  [[ ! -e $E2E_HOLD/done ]] ||
    { say "$E2E_HOLD/done is left from an earlier hold and would end this one at once, remove it or use a new folder, stopping before creating anything"; return 1; }
  return 0
}

# e2e_ttl_hours prints the hours a reaper waits before it deletes the run's cluster, the run's own default, or with a hold, the hold and 2 hours more
e2e_ttl_hours() {
  if [[ -n ${E2E_HOLD:-} ]]; then echo $(((${E2E_HOLD_MINUTES:-240} + 59) / 60 + 2)); else echo "$1"; fi
}

# e2e_unhold removes the files e2e_hold wrote, so a ground-truth run never reads a cluster that is going
e2e_unhold() {
  [[ -z ${e2e_held:-} ]] || rm -f "$e2e_held.env" "$e2e_held.kubeconfig"
  e2e_held=""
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
  if e2e_sd e2e_fresh "$keep/verify" "$setdrift" verify --context "$context" -o "$keep/verify" "$work/export" >&2; then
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
  # invoking setdrift diff on the snapshot and the live cluster, printed for a person to read and not counted
  e2e_sd "$setdrift" diff "$(first_of "$work/export/snapshots/*.pb")" "context:$context" >&2 || true

  say "the cluster profile:"
  # printing the cloud through storage sections of the cluster profile
  sed -n '/^## Cloud/,/^## Storage/p' "$(first_of "$work/export/clusters/*/cluster_profile")/README.md" >&2

  say "kept the snapshots and verify report in $keep"
  # checking if any check failed, if so the count is printed and the run fails
  [[ $fails == 0 ]] || { say "$fails checks failed"; return 1; }
  say "all checks passed, $checks_ok of $((checks_ok + fails))"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
