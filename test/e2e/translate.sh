#!/usr/bin/env bash
# runs a translation e2e in one line, creating a fresh cluster of the target platform and translating the export for it
# then it follows the RESTORE.md of the translation, verifies it and diffs through the translation, the steps are in translate-steps.sh
# the cluster is deleted however the run ends
#
#   test/e2e/translate.sh <path-to-export> --to <eks|aks|gke>
#
# the export can come from a cluster thats gone, like the one aks.sh or gke.sh keeps in ~/.cache/setdrift-e2e/<platform>-<time>/export
# the diff is against the snapshot of the export, so the source cluster isnt needed
# each target has its own settings, AWS_PROFILE for EKS, AZURE_SUBSCRIPTION and AKS_NETWORK_POLICY for AKS, GCP_PROJECT for GKE
# the settings of translate-steps.sh apply too, like E2E_ACCEPT_UNENFORCED
# Azure costs the user money, so an AKS target is deleted the moment the run ends
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# usage prints how to call the script and exits with 2
usage() { echo "usage: $0 <path-to-export> --to <eks|aks|gke>" >&2; exit 2; }
# checking if the arguments are an export, --to and a target, if not usage stops the run
[[ $# == 3 && $2 == --to ]] || usage
# exporting the settings the cloud scripts and translate-steps.sh read
export E2E_EXPORT E2E_TO E2E_STEPS
# resolving the export to an absolute path, the run stops if it doesnt exist
E2E_EXPORT=$(cd "$1" 2>/dev/null && pwd) || { echo "$1 doesn't exist" >&2; exit 2; }
E2E_TO=$3
E2E_STEPS=$here/translate-steps.sh
# checking if the folder has a .gitignore or a clusters folder like an export does, if not the run stops
[[ -f $E2E_EXPORT/.gitignore || -d $E2E_EXPORT/clusters ]] || { echo "$1 isn't an export (no clusters/ in it)" >&2; exit 2; }

# handing the run to the script of the target, aks.sh and gke.sh create, test and delete their own cluster and run E2E_STEPS
case $E2E_TO in
  aks) exec "$here/aks.sh" ;;
  gke) exec "$here/gke.sh" ;;
  eks)
    # for EKS cluster.sh only creates and deletes, so the run is wrapped here and the cluster deleted however it ends
    # shellcheck source=cloud-run.sh
    source "$here/cloud-run.sh"
    # every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
    e2e_bound_clis 120
    export E2E_CLUSTER=setdrift-e2e-translate
    started=$(date +%s)
    # cleanup takes the exit status of the run, deletes the cluster and exits with that status, so a failed delete warns without hiding the result
    cleanup() {
      local rc=$?
      rc=$(e2e_rc "$rc")
      e2e_cleanup_begins
      say "deleting cluster $E2E_CLUSTER"
      "$here/cluster.sh" down >&2 || say "WARNING: deleting $E2E_CLUSTER failed, run: E2E_CLUSTER=$E2E_CLUSTER make e2e-down"
      say "the cluster existed for $(( ($(date +%s) - started) / 60 )) minutes"
      exit "$rc"
    }
    # running cleanup on exit, ctrl-c or termination, which a second ctrl-c cant stop, see e2e_traps
    e2e_traps cleanup
    say "creating EKS cluster $E2E_CLUSTER"
    # invoking cluster.sh to create the cluster and wait until its ready, then to give its kubeconfig context, its defined in test/e2e/cluster.sh
    "$here/cluster.sh" ensure >&2
    context=$("$here/cluster.sh" context)
    # shellcheck source=translate-steps.sh
    source "$E2E_STEPS"
    # invoking steps_run to run the translation steps on the cluster, its defined in translate-steps.sh
    steps_run
    ;;
  *) usage ;;
esac
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
