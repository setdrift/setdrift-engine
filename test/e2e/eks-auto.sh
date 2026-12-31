#!/usr/bin/env bash
# runs the EKS Auto Mode e2e, creating the cluster of eks-cluster.yaml with cluster.sh and running the shared checks in cloud-run.sh
# the cluster is setdrift-e2e-auto-<run>, its own stack with its own VPC, one NAT gateway, roles and access entries, made and deleted for the run
# its name keeps the setdrift-e2e- prefix, since the reaper of reaper.yaml finds the stacks it backstops by it
# it deletes the cluster when the run ends, however it ends, passed, failed, or stopped with ctrl-c, through the reaper, which also deletes
# the load balancers, volumes and test secrets the cluster made, then the claims' unattached volumes, see cluster.sh down
# the reaper's idle teardown, E2E_IDLE_MINUTES after the last use, is only a backstop for a run that crashed before it could clean up
#
#   eks-auto.sh       create, test, delete
#
# AWS_PROFILE picks the AWS profile, as for cluster.sh, and the reaper must be deployed in the region, make e2e-setup
# E2E_VERSION defaults to 1.37, E2E_REGION to AWS_REGION, else us-east-2, E2E_SKIP_PREFLIGHT=1 skips preflight.sh
# E2E_STEPS names a file of steps to run instead of the shared checks, see translate.sh
# Auto Mode starts with no nodes, its built-in general-purpose pool makes them for the pods, so the gate expects none
set -euo pipefail

# reading the settings and naming the cluster and its kubeconfig context for this run
# the cluster name holds the run's id, so a run never meets, or deletes, the cluster of another
here=$(cd "$(dirname "$0")" && pwd)
version=${E2E_VERSION:-1.37}
region=${E2E_REGION:-${AWS_REGION:-us-east-2}}
run=$(date -u +%m%d%H%M%S)$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')
name=setdrift-e2e-auto-$run
context=$name-admin
cloud=aws
distribution=eks
# cluster.sh reads these, so every call of it below works on this run's cluster only
export E2E_CLUSTER=$name E2E_VERSION=$version E2E_REGION=$region AWS_REGION=$region
# sourcing cloud-run.sh for say, check, field and cloud_run, with e2e-lib.sh for retry, the gates and teardown
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"
e2e_ctx=$context

# invoking preflight.sh, which checks tools, the build, the login, the reaper, VPC and address limits and leftovers for free
[[ -n ${E2E_SKIP_PREFLIGHT:-} ]] || "$here/preflight.sh" eks
# what the run and its cleanup call, checked even when the preflight is skipped, then a deadline on every cloud call, an hour at most
e2e_tools_ready aws jq kubectl helm || exit 1
e2e_bound_clis 3600
e2e_hold_ready
e2e_lock eks-auto-mode
# claiming the cluster for the backstop with a heartbeat, so a held one isnt reported while the run lives, and a crashed run's is
e2e_claim "$run" aws "$name"
e2e_stay_awake
e2e_keep_dir eks-auto-mode
say "run $run, its folder is $e2e_keep"

# reading the account the profile must find, never printed
account=$(retry aws 120 -- aws sts get-caller-identity --query Account --output text)
[[ $account =~ ^[0-9]{12}$ ]] || { say "the AWS login gave no account"; exit 1; }

# invoking e2e_build and e2e_fetch_inputs before the cluster exists, so a broken build or a failed download costs nothing
e2e_build
e2e_fetch_inputs

# stack_gone succeeds when CloudFormation says the run's stack doesnt exist, a failed read isnt gone
stack_gone() { [[ $("$here/cluster.sh" status 2>/dev/null | sed -n 's/^stack [^:]*: //p') == NONE ]]; }

# diag_cloud prints the EKS view of the cluster and the stack's last events, for diag_dump
diag_cloud() {
  aws eks describe-cluster --region "$region" --name "$name" \
    --query 'cluster.{status:status,version:version,platform:platformVersion,compute:computeConfig,storage:storageConfig,lb:kubernetesNetworkConfig.elasticLoadBalancing}' --output json
  aws cloudformation describe-stack-events --region "$region" --stack-name "$name" --max-items 30 \
    --query 'StackEvents[].[Timestamp,LogicalResourceId,ResourceStatus,ResourceStatusReason]' --output table
}

# e2e_hold_tick records a use of the cluster while e2e_hold holds it, so the reaper's idle teardown, E2E_IDLE_MINUTES, doesnt take it meanwhile
e2e_hold_tick() { "$here/cluster.sh" touch; }

started=$(date +%s)
created=""
# cleanup takes the exit status of the run, deletes the cluster's stack through the reaper, then exits with that status
# it writes diagnostics when a phase failed, keeps a cluster that showed ready up 15 minutes, snapshots it and drains its claims and load balancers before deleting
# it runs however the run ends, so a failure or ctrl-c still leaves no cluster billing
cleanup() {
  local rc=$? left=""
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  e2e_unhold
  # checking if a phase failed on a live cluster, if so its diagnostics are written before anything changes
  if ((rc != 0)) && [[ -n ${e2e_phase:-} ]]; then diag_dump "$e2e_phase"; fi
  # checking if the cluster was asked for, if so it gets its minimum uptime, snapshot and drain, then is deleted
  if [[ -n $created ]]; then
    e2e_min_uptime
    e2e_snapshot
    [[ -n ${e2e_ready_at:-} ]] && e2e_drain "$context"
    say "deleting cluster $name"
    "$here/cluster.sh" down || left="$left"$'\n'"stack $name, or volumes it left, see: E2E_CLUSTER=$name $here/cluster.sh status"
    stack_gone || left="$left"$'\n'"stack $name"
  fi
  # checking if anything of the run is left, if so the run warns with it and fails
  if [[ -n ${left//[[:space:]]/} ]]; then
    say "WARNING: still left from run $run, delete it:"
    printf '%s\n' "$left" | sed '/^$/d; s/^/    /' >&2
    ((rc != 0)) || rc=1
  else
    say "deleted; nothing of run $run is left"
  fi
  say "the run took $(( ($(date +%s) - started) / 60 )) minutes, its folder is $e2e_keep"
  e2e_unclaim
  e2e_unlock
  rm -rf "$work"
  exit "$rc"
}
# running cleanup on exit, ctrl-c or termination
e2e_traps cleanup
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig

say "creating EKS Auto Mode cluster $name: Kubernetes $version in $region, nodes by Auto Mode's general-purpose pool"
# a failed create isnt retried, quota and stockout dont pass on a second try, and cleanup deletes the half-made stack through the reaper
# cluster.sh ensure creates the stack, waits for it, writes the kubeconfig of KUBECONFIG and gates the cluster ready with no nodes expected
created=1
phase create "$here/cluster.sh" ensure
e2e_ready_at=$(date +%s)

# running export with --cloud, which reads with the same AWS login
# export_flags is read by cloud_run in cloud-run.sh
# shellcheck disable=SC2034
export_flags=(--cloud)

# checking if steps were given in place of the shared checks, if so theyre run, the cleanup above deletes the cluster either way
if [[ -n ${E2E_STEPS:-} ]]; then
  # shellcheck source=/dev/null
  source "$E2E_STEPS"
  steps_run
else
  # cloud_run runs as a plain command, so set -e stays on inside it and a failed phase ends the run, and a failed run is never held
  cloud_run
  e2e_hold AWS_AUTO_MODE
fi
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
