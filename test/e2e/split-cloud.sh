#!/usr/bin/env bash
# runs the Guarded install (topology=split) e2e in one line on a fresh cloud cluster with an enforcing CNI, the steps are in split-steps.sh
# the cluster starts one minor behind and its control plane is upgraded during the run, so the API server's addresses are checked through an upgrade
# the cluster is deleted however the run ends
#
#   test/e2e/split-cloud.sh <eks|aks|gke>
#
# each cloud has its own settings, AWS_PROFILE for EKS, AZURE_SUBSCRIPTION for AKS, GCP_PROJECT for GKE
# AKS runs Cilium (AKS_NETWORK_POLICY, cilium by default), GKE Dataplane V2, EKS Auto Mode's network policy controller, which the steps turn on
# SPLIT_FROM and SPLIT_UPGRADE_TO default to 1.36 and 1.37
# the agent and gatekeeper are this checkout's, built here and pushed to a registry of the run's own, see split-images.sh; the build needs docker with buildx, or SPLIT_BUILDX
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
usage() { echo "usage: $0 <eks|aks|gke>" >&2; exit 2; }
[[ $# == 1 ]] || usage
export E2E_STEPS=$here/split-steps.sh
export SPLIT_UPGRADE_TO=${SPLIT_UPGRADE_TO:-1.37}
from=${SPLIT_FROM:-1.36}

# the run installs the agent and gatekeeper of this checkout, built here before any cluster is made, so a broken build costs nothing
e2e_root=$(cd "$here/../.." && pwd)
declare -F say >/dev/null || say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
# shellcheck source=split-images.sh
source "$here/split-images.sh"
split_images_build

case $1 in
  aks)
    export AKS_NETWORK_POLICY=${AKS_NETWORK_POLICY:-cilium} AKS_VERSION=$from
    exec "$here/aks.sh"
    ;;
  gke)
    export GKE_DATAPLANE_V2=1 GKE_VERSION=$from
    exec "$here/gke.sh"
    ;;
  eks)
    # for EKS cluster.sh only creates and deletes, so the run is wrapped here and the cluster deleted however it ends
    # shellcheck source=cloud-run.sh
    source "$here/cloud-run.sh"
    # every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
    e2e_bound_clis 120
    export E2E_CLUSTER=setdrift-e2e-split E2E_VERSION=$from
    # the run's id, which names its registry
    run=$(date -u +%m%d%H%M%S)$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')
    # shellcheck disable=SC2034 # read by split-steps.sh
    distribution=eks
    # the folder of the run for its teardown snapshot
    e2e_keep_dir eks-split
    started=$(date +%s)
    # cleanup takes the exit status of the run, keeps a cluster that showed ready up 15 minutes and snapshots it, then deletes it and exits with that status
    cleanup() {
      local rc=$?
      rc=$(e2e_rc "$rc")
      e2e_cleanup_begins
      # checking if the footprint began, if so its measured before teardown, and a budget breach fails a run that passed
      if [[ -n ${footprint_ready:-} ]]; then footprint_end || { ((rc != 0)) || rc=1; }; fi
      # checking if the cluster showed ready, if so it gets its minimum uptime and teardown snapshot
      if [[ -n ${e2e_ready_at:-} ]]; then
        e2e_min_uptime
        e2e_snapshot
      fi
      # checking if the steps made something of their own, the run's registry, if so it goes before the cluster
      if declare -F steps_cleanup >/dev/null; then steps_cleanup || rc=1; fi
      say "deleting cluster $E2E_CLUSTER"
      "$here/cluster.sh" down >&2 || say "WARNING: deleting $E2E_CLUSTER failed, run: E2E_CLUSTER=$E2E_CLUSTER make e2e-down"
      say "the cluster existed for $(( ($(date +%s) - started) / 60 )) minutes, its folder is $e2e_keep"
      exit "$rc"
    }
    # running cleanup on exit, ctrl-c or termination, ctrl-c skips the minimum uptime
    e2e_traps cleanup
    say "creating EKS cluster $E2E_CLUSTER, Kubernetes $from"
    "$here/cluster.sh" ensure >&2
    context=$("$here/cluster.sh" context)
    # shellcheck disable=SC2034 # read by kc in e2e-lib.sh
    e2e_ctx=$context
    # the cluster showed ready once cluster.sh ensure gated it, its 15-minute minimum counts from here
    e2e_ready_at=$(date +%s)
    # measuring SetDrift's footprint from here to the end of the run, see footprint.sh
    # set first, so a begin stopped partway still gets its end, which passes with no footprint and stops any sampler it started
    footprint_ready=1
    footprint_begin
    # shellcheck source=split-steps.sh
    source "$E2E_STEPS"
    steps_run
    ;;
  *) usage ;;
esac
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
