#!/usr/bin/env bash
# runs the e2e on the standing fixture cluster of a cloud, enrolled in the SetDrift fixture org, in five steps however the run ends
#   up        aws and gcp scale the fixture's node group or pool from 0 to FIXTURE_NODES (3) and wait for Ready, the Azure fixture always runs
#   test      populate, export with --cloud, verify and diff, as cloud-run.sh does, only in the run's own namespaces sd-e2e-<run>-<name>
#   clean up  delete what the run made in the cluster, then each cloud resource the cluster made for it, by the run's label, namespaces and Services
#             on Azure only what is new since the list of the fixture's node resource group made before the run, and tied to the run
#   verify    list both again and fail loudly when anything of the run is left, on Azure also when that group doesnt match its start list,
#             then wait for the fixture's agent to send a snapshot and
#             check no finding of the run is open in the fixture org, see fx_findings_check in fixture-lib.sh
#   down      aws and gcp scale the node group or pool to 0 at once, then the backstop runs, the Azure fixture stays on
# clean up, verify and down run from the trap, so a failed, stopped or crashed run still leaves nothing of it and no node billing
#
#   fixture.sh azure|aws|gcp             the run on the fixture
#   fixture.sh azure|gcp --per-run       the old run on a cluster made and deleted for it, aks.sh or gke.sh, also E2E_PER_RUN=1
#
# the fixtures are made by OpenTofu in SetDrift's infrastructure repo, their names are the FIXTURE_ variables of fixture-lib.sh
# Azure signs in with AZURE_CONFIG_DIR, ~/.azure-mfs by default, to setdrift-mfs-sub, and makes its test identity in setdrift-e2e-testing-rg,
# its deletes all go through guard_delete in azure-guard.sh, which also allows what AKS made for this run in the fixture's own node resource group
# AWS uses FIXTURE_AWS_PROFILE, setdrift by default, an empty one uses the AWS CLI's own chain, GCP needs FIXTURE_GCP_PROJECT
# the findings check needs SETDRIFT_TOKEN, a findings API token of the fixture org, and FIXTURE_ORG_CLUSTER on aws and gcp, E2E_FINDINGS=off skips it
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
cloud=${1:-}
per_run=${E2E_PER_RUN:-}
[[ ${2:-} == --per-run ]] && per_run=1
if [[ -n $per_run ]]; then
  case $cloud in
    azure) exec "$here/aks.sh" ;;
    gcp) exec "$here/gke.sh" ;;
    aws) echo "the per-run EKS cluster is cluster.sh's, run: make e2e-populate, see test/e2e/README.md" >&2; exit 2 ;;
  esac
fi
# sourcing cloud-run.sh for say, check, field, e2e_build and cloud_run, with e2e-lib.sh, fixture-lib.sh and fixture-cloud.sh for the fixture's steps
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"
# shellcheck source=fixture-lib.sh
source "$here/fixture-lib.sh"
# shellcheck source=fixture-cloud.sh
source "$here/fixture-cloud.sh"
fx_config "$cloud" || { sed -n '11,12p' "$0" | sed 's/^# //' >&2; exit 2; }
export AZURE_CONFIG_DIR=${AZURE_CONFIG_DIR:-$HOME/.azure-mfs}

fx_new_run
run=$E2E_FIXTURE_RUN
name=$fx_cluster
context=$fx_cluster
e2e_ctx=$context
case $cloud in
  azure) distribution=aks ;;
  aws) distribution=eks ;;
  gcp) distribution=gke ;;
esac
work=$(mktemp -d)
# a copy of the fixture's kubeconfig for the run, so nothing else the shell has is reached
export KUBECONFIG=$work/kubeconfig
# the namespace of the DNS probe, one of the run's
export E2E_PROBE_NS
E2E_PROBE_NS=$(fx_prefix)probe
# sourcing the cloud's steps, before_export, cloud_checks, export_flags, fixture_login and fixture_cleanup
# shellcheck source=fixture-azure.sh
# shellcheck source=fixture-aws.sh
# shellcheck source=fixture-gcp.sh
source "$here/fixture-$cloud.sh"

e2e_studio_only "a fixture run on $cloud" || exit 1
# every program the run and its cleanup call, so a host missing one stops here, before anything is made, a cleanup without one leaves what it should delete
case $cloud in
  azure) cli=az ;;
  aws) cli=aws ;;
  gcp) cli=gcloud ;;
esac
e2e_tools_ready "$cli" jq kubectl helm curl pgrep python3 perl git make shasum || exit 1
# every az, aws and gcloud call of the run and its cleanup has a deadline, 120 seconds unless the call sets a longer one, see e2e_bound_clis
e2e_bound_clis 120
e2e_lock "testcluster-$cloud-fixture"
e2e_stay_awake
e2e_keep_dir "fixture-$cloud"
rec=$e2e_keep/made.txt
: >"$rec"
# the time the run starts, before it makes anything, so a volume from before it is never taken for one of its own, see fx_pv_mine
fx_record_start "$rec"
export E2E_FIXTURE_RECORD=$rec
say "run $run on $fx_cluster, its namespaces start with $(fx_prefix), its folder is $e2e_keep"

# signing in and building before anything changes, so a broken login or build costs nothing
phase login fixture_login
# on Azure, the file the start inventory of the node resource group is kept in, which the guard reads, see below
[[ $cloud != azure ]] || fixture_start=$(fx_start_file "$rec")
e2e_build
e2e_fetch_inputs

started=$(date +%s)
upped=""
# cleanup takes the exit status of the run, cleans up what the run made, checks nothing of it is left, then turns the nodes off
# the cluster and the cloud are cleaned and checked even when the test failed, and the nodes go even when the check failed
cleanup() {
  local rc=$? left cleaned crc
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  if ((rc != 0)) && [[ -n ${e2e_phase:-} ]]; then diag_dump "$e2e_phase"; fi
  if [[ -n $upped ]]; then
    e2e_snapshot
    say "cleaning up run $run on $fx_cluster"
    crc=0
    fx_clean_cluster "$rec" || crc=$?
    # 2 is a cleanup that deleted nothing, or no namespace, without a record of what the run made, which fails the run
    case $crc in
      0) ;;
      2) rc=1 ;;
      *) say "WARNING: some namespaces of run $run are still going" ;;
    esac
    fx_record "$rec" 2>/dev/null || true
    # the cloud's own resources of the test, like its identity, which fixture-<cloud>.sh made
    fixture_cleanup || { say "WARNING: the cloud side of the test wasn't all removed"; rc=1; }
    # the cloud deletes a Service's load balancer within minutes of the Service, so the sweep waits for that before deleting any itself
    fixture_uids=$(fx_uids "$rec" | tr '\n' ' ')
    fixture_ips=$(fx_ips "$rec" | tr '\n' ' ')
    fixture_disks=$(fx_disks "$rec" | tr '\n' ' ')
    e2e_wait_until 300 "the cloud resources of run $run gone" fx_cloud_clean "$rec" || fx_cloud_sweep "$rec" || true
    # verifying, both lists again, each failing the run when anything of it is left
    if ! e2e_wait_until 600 "nothing of run $run left in $fx_cluster" fx_cluster_clean "$rec"; then
      left=$(fx_cluster_left "$rec" 2>&1 || true)
      say "FAILED: LEFT in $fx_cluster by run $run:"
      printf '%s\n' "$left" | sed 's/^/    /' >&2
      rc=1
    fi
    if ! e2e_wait_until 600 "no cloud resource of run $run left" fx_cloud_clean "$rec"; then
      left=$(fx_cloud_left "$rec" 2>&1 || true)
      say "FAILED: LEFT in $cloud by run $run, still billing:"
      printf '%s\n' "$left" | sed 's/^/    /' >&2
      rc=1
    fi
    # on Azure the fixture's node resource group must match what the run found, nothing of it gone or changed, nothing new left
    if [[ $cloud == azure ]]; then fx_azure_verify "$rec" || rc=1; fi
    cleaned=$(date +%s)
    # the findings need the agent, which on aws and gcp runs on the nodes, so they come before down
    fx_findings_check "$rec" "$cleaned" || rc=1
  fi
  # down, at once on aws and gcp, however the steps above went
  if [[ $cloud != azure && -n ${up_started:-} ]]; then
    "$here/testclusters.sh" down "$cloud" fixture || { say "FAILED: scaling $fx_cluster to 0, it may still be billing: test/e2e/testclusters.sh down $cloud fixture"; rc=1; }
  fi
  e2e_unlock
  # the backstop downs any other test cluster of this cloud left idle, like the one of a run that crashed before its own trap
  "$here/testclusters.sh" backstop "$cloud" || say "WARNING: the backstop failed, run: test/e2e/testclusters.sh status"
  ((rc == 0)) && say "run $run passed and left nothing" || say "run $run FAILED"
  say "the run took $(( ($(date +%s) - started) / 60 )) minutes, its folder is $e2e_keep, what it made is in $rec"
  rm -rf "$work"
  exit "$rc"
}
e2e_traps cleanup
# past E2E_RUN_DEADLINE seconds, 3 hours by default, the run is stopped and its cleanup runs, so a hung step never leaves the nodes billing
e2e_watchdog "${E2E_RUN_DEADLINE:-10800}"

# up
up_started=1
phase up "$here/testclusters.sh" up "$cloud" fixture
cp "$(fixture_kubefile)" "$KUBECONFIG"
chmod 600 "$KUBECONFIG"
# on Azure, listing the fixture's node resource group before the run makes anything, so the run leaves it as it found it,
# once the cluster is up, since its Services tell a leftover load balancer part from a live one
[[ $cloud != azure ]] || phase inventory fx_azure_start "$rec"
# on AWS, listing the security groups of the fixture's VPC and their rules, so a rule or group the run's load balancers add to what it shares is found
[[ $cloud != aws ]] || phase inventory fx_aws_start "$rec"
upped=1
phase ready fx_gate

# test
cloud_run
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
