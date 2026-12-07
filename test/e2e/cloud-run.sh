#!/usr/bin/env bash
# holds the steps an AKS or GKE e2e run shares, sourced by aks.sh and gke.sh once their cluster is up and KUBECONFIG names it
# they populate the cluster as populate.sh does for EKS, export it, and check what the export found about the platform and the cluster profile
# then they verify the export against the cluster and diff the snapshot with the live cluster
# each phase prints the time, for pricing a run
#
# the caller sets context to the kubeconfig context, cloud to azure or gcp, and distribution to aks or gke
# it also sets account to the subscription or project the profile should find, and work to a scratch directory

# say takes a message and prints it to stderr with the UTC time, so each phase shows when it ran
say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
# fails counts the checks that failed, the run fails at the end when its above 0
fails=0
# check takes a description and a command, runs the command and prints ok or FAILED
# a failure is counted instead of stopping the run, so every check reports
check() { # description, then a command that must succeed
  local what=$1
  shift
  # checking if the command succeeds, if so ok is printed, otherwise FAILED is printed and counted
  if "$@"; then
    say "ok: $what"
  else
    say "FAILED: $what"
    fails=$((fails + 1))
  fi
}

# finding the root of the repository and the setdrift binary it builds
e2e_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
setdrift=$e2e_root/bin/setdrift

# cloud_run takes the settings above and runs the shared phases, returning 1 when a check failed so the run fails
cloud_run() {
  say "building setdrift"
  # invoking make to build setdrift from this checkout, the target is defined in the Makefile
  make -C "$e2e_root" build >/dev/null

  say "populating $context"
  # invoking populate.sh to fill the cluster, with E2E_NO_TOUCH since this cluster has no EKS reaper to tell, its defined in test/e2e/populate.sh
  E2E_CONTEXT=$context E2E_NO_TOUCH=1 E2E_PLATFORM=$distribution "$e2e_root/test/e2e/populate.sh" >&2

  # checking if the script of the cloud has setup for --cloud, like the test identity in aks.sh, if so its run before the export
  if declare -F before_export >/dev/null; then
    before_export
  fi

  say "exporting${export_flags:+ with ${export_flags[*]}}"
  # invoking setdrift export with the flags the cloud script set, like --cloud, then picking the json snapshot it wrote
  "$setdrift" export --context "$context" -o "$work/export" ${export_flags[@]+"${export_flags[@]}"} >&2
  local snap
  snap=$(ls "$work"/export/snapshots/*.json | head -1)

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
  check "the export wrote cluster_profile/" test -s "$(ls -d "$work"/export/clusters/*/cluster_profile)/README.md"
  # checking if the script of the cloud checks what --cloud read, if so its checks run
  if declare -F cloud_checks >/dev/null; then
    cloud_checks
  fi

  # keeping the snapshots and verify report of the run outside the repository, the platform rule packs are built from them
  # they hold no secret values but do name the cloud account, so they never go into Git
  keep=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e}/$distribution-$(date -u +%Y%m%dT%H%M%SZ)
  mkdir -p "$keep"
  cp "$work"/export/snapshots/* "$keep"/
  # copying the export too, it holds no secret values, so translate.sh can translate it once the cluster is gone
  cp -R "$work/export" "$keep/export"

  say "verifying"
  # verify is reported but not counted until the rule pack of the platform exists
  # without it the objects of the platform itself, refused by the platform or not patchable, count against the export
  # checking if verify passes, if so ok is printed, otherwise a note says where the report is
  if "$setdrift" verify --context "$context" -o "$keep/verify" "$work/export" >&2; then
    say "ok: verify passes"
  else
    say "NOTE: verify did not pass, not counted until the $distribution platform rule pack exists (report in $keep/verify)"
  fi
  # checking if the Cilium policy fixture was applied, if so verify must have found Cilium enforcing it, counted
  if kubectl --context "$context" -n sd-apps get ciliumnetworkpolicy allow-dns >/dev/null 2>&1; then
    check "verify finds Cilium enforcing the CiliumNetworkPolicy" \
      grep -q "CiliumNetworkPolicy.cilium.io object enforced here by Cilium" "$(ls "$keep"/verify/*.md | head -1)"
  fi

  say "diffing the snapshot with the live cluster"
  # invoking setdrift diff on the snapshot and the live cluster, printed for a person to read and not counted
  "$setdrift" diff "$(ls "$work"/export/snapshots/*.pb | head -1)" "context:$context" >&2 || true

  say "the cluster profile:"
  # printing the cloud through storage sections of the cluster profile
  sed -n '/^## Cloud/,/^## Storage/p' "$(ls -d "$work"/export/clusters/*/cluster_profile)/README.md" >&2

  say "kept the snapshots and verify report in $keep"
  # checking if any check failed, if so the count is printed and the run fails
  [[ $fails == 0 ]] || { say "$fails checks failed"; return 1; }
  say "all checks passed"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
