#!/usr/bin/env bash
# runs the translation matrix, EKS, AKS and GKE up together, each exported, then every export translated and restored into every other cloud
# the target is reset between inbound restores, and all three clusters are deleted however the run ends
#
#   test/e2e/matrix.sh
#
# the clusters are nested so each script keeps its own cleanup: this script holds the EKS cluster, aks.sh runs gke.sh as its steps,
# and gke.sh runs the matrix in matrix-steps.sh with all three up, so when the matrix ends GKE goes, then AKS, then EKS
# each cloud's settings are required, AWS_PROFILE for EKS, AZURE_SUBSCRIPTION for AKS, GCP_PROJECT for GKE
# the settings of translate-steps.sh apply to every direction, like E2E_ACCEPT_UNENFORCED
# a run keeps up all three clusters for about 1½ to 2 hours, and costs about $6 to $9, mostly EKS and AKS
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# checking each cloud's settings before anything is created, so a missing one stops the run for free
: "${AWS_PROFILE:?set AWS_PROFILE to the setdrift profile}"
: "${AZURE_SUBSCRIPTION:?set AZURE_SUBSCRIPTION to the setdrift-e2e subscription id}"
: "${GCP_PROJECT:?set GCP_PROJECT to the setdrift-e2e project id}"
# sourcing cloud-run.sh for say
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"
# every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
e2e_bound_clis 120

# invoking preflight.sh for all three clouds once, so the nested runs skip their own, its defined in test/e2e/preflight.sh
"$here/preflight.sh" all
export E2E_SKIP_PREFLIGHT=1

# exporting what the nested scripts and the matrix steps read
export E2E_CLUSTER=${E2E_CLUSTER:-setdrift-e2e-matrix}
export E2E_STEPS=$here/matrix-steps.sh
MATRIX_DIR=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e}/matrix-$(date -u +%Y%m%dT%H%M%SZ)
export MATRIX_DIR
mkdir -p "$MATRIX_DIR"
started=$(date +%s)

# cleanup takes the exit status of the run, deletes the EKS cluster and exits with that status, so a failed delete warns without hiding the result
# aks.sh and gke.sh have deleted their own clusters by the time it runs
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  say "deleting EKS cluster $E2E_CLUSTER"
  "$here/cluster.sh" down >&2 || say "WARNING: deleting $E2E_CLUSTER failed, run: E2E_CLUSTER=$E2E_CLUSTER make e2e-down"
  say "the matrix ran for $(( ($(date +%s) - started) / 60 )) minutes, results in $MATRIX_DIR"
  exit "$rc"
}
# running cleanup on exit, ctrl-c or termination, which a second ctrl-c cant stop, see e2e_traps
e2e_traps cleanup
e2e_claim "matrix-$(date -u +%Y%m%d%H%M%S)-$$" aws "$E2E_CLUSTER"

say "creating EKS cluster $E2E_CLUSTER in the background"
# invoking cluster.sh up to start the EKS stack and return at once, matrix-steps.sh waits for it, its defined in test/e2e/cluster.sh
"$here/cluster.sh" up >&2
say "results go to $MATRIX_DIR"
# invoking aks.sh, whose steps run gke.sh, whose steps run the matrix, so each deletes its own cluster when the matrix ends
"$here/aks.sh"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
