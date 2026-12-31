#!/usr/bin/env bash
# runs the e2e on the standing fixture cluster of a cloud, enrolled in the SetDrift fixture org, in five steps however the run ends
#   up        aws and gcp scale the fixture's node group or pool from 0 to FIXTURE_NODES (3) and wait for Ready, the Azure fixture always runs
#   test      populate, export with --cloud, verify and diff, as cloud-run.sh does, only in the run's own namespaces sd-e2e-<run>-<name>,
#             then the bad target profile values, see values-cloud.sh, and SetDrift's footprint over all of it, see footprint-watch.sh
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
# the cleanup's trap from the moment the run holds the lock, so a stop at any step after gives the lock back and removes what the run made,
# what it cleans follows how far the run got, see fx_cleanup in fixture-lib.sh
started=$(date +%s)
upped=""
up_started=""
# cleanup takes the exit status of the run and hands it to fx_cleanup in fixture-lib.sh, which cleans up, checks, turns the nodes off and exits
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  fx_cleanup "$rc"
}
e2e_traps cleanup
work=$(mktemp -d)
# a copy of the fixture's kubeconfig for the run, so nothing else the shell has is reached
export KUBECONFIG=$work/kubeconfig
# sourcing values-cloud.sh for values_cloud, the bad target profile values
# shellcheck source=values-cloud.sh
source "$here/values-cloud.sh"
# past E2E_RUN_DEADLINE seconds, 3 hours by default, the run is stopped and its cleanup runs, so a hung step never leaves the nodes billing
e2e_watchdog "${E2E_RUN_DEADLINE:-10800}"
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
# sampling SetDrift's pods from here until the cleanup, see footprint-watch.sh
fp_started=1
fp_start

# test
cloud_run
phase values values_cloud
[[ $fails == 0 ]] || { say "$fails checks failed"; exit 1; }
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
