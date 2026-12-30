#!/usr/bin/env bash
# runs one configuration of the article 2 measurement, automatic clusters against remeasured Standard ones
# it creates the cluster, pins 3 nodes, exports it as created, turns on the shared features in a fixed order, exports it again and measures it
# by default it only prints the cloud commands it would run, nothing is created until --apply is given
# with --apply it deletes everything it made when the run ends, however it ends, passed, failed, or stopped with ctrl-c
# every teardown first keeps a snapshot of the cluster, then holds it up until 15 minutes after it showed ready or settled
#
#   run.sh <configuration>            print the commands of a run
#   run.sh <configuration> --apply    create, measure, delete
#
# the configurations are eks-standard, eks-auto, aks-standard, aks-automatic, gke-standard and gke-autopilot
# A2_MINOR is the Kubernetes minor on all six, default 1.36, checked against what each cloud offers before anything is created
# A2_KEEP_DIR defaults to ~/.cache/setdrift-e2e/article2, each run keeps its exports and measures in a folder of its own there
# each cloud has its own settings, AWS_PROFILE for EKS, AZURE_SUBSCRIPTION for AKS (login in AZURE_CONFIG_DIR=~/.azure-mfs), GCP_PROJECT for GKE, read only with --apply
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
# usage prints how to call the script and exits with 2
usage() { sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }
config=${1:-}
apply=0
# checking if --apply follows the configuration, if so the run creates for real
case ${2:-} in
  --apply) apply=1 ;;
  "") ;;
  *) usage ;;
esac
# picking the cloud script and the mode of the configuration, and the Standard sibling an automatic run translates from
sibling=""
# mode is read by the cloud script
# shellcheck disable=SC2034
case $config in
  eks-standard) cloud=eks mode=standard ;;
  eks-auto) cloud=eks mode=auto sibling=eks-standard ;;
  aks-standard) cloud=aks mode=standard ;;
  aks-automatic) cloud=aks mode=auto sibling=aks-standard ;;
  gke-standard) cloud=gke mode=standard ;;
  gke-autopilot) cloud=gke mode=auto sibling=gke-standard ;;
  *) usage ;;
esac

# the settings every configuration shares, exported so the manifests can name them
export A2_MINOR=${A2_MINOR:-1.36} A2_NODE_SELECTOR="" A2_GATEWAY_CLASS=""
root=${A2_KEEP_DIR:-$HOME/.cache/setdrift-e2e/article2}
stamp=$(date -u +%Y%m%dT%H%M%SZ)
keep=$root/$config-$stamp
work=$(mktemp -d)
# the raw folder of e2e-lib.sh, where what kubectl and the clouds' CLIs said is kept, is raw/ in keep, or in work for a print-only run, which keeps nothing
if [[ $apply == 1 ]]; then e2e_keep=$keep; else e2e_keep=$work; fi
# this run made the folder, so its cleanup tidies its raw/, see e2e_raw_tidy in e2e-lib.sh
# shellcheck disable=SC2034 # read by e2e-lib.sh
e2e_keep_owner=$$
setdrift=$repo/bin/setdrift
tally=$work/tally
export KUBECONFIG=$work/kubeconfig
# fd 3 is the stdout of the run, where print-only mode writes the commands
exec 3>&1
# sourcing lib.sh for x, settle, the measures and the tests
# shellcheck source=lib.sh
source "$here/lib.sh"
# sourcing the cloud script for the create, feature and cleanup functions of this configuration
# shellcheck source=/dev/null
source "$here/$cloud.sh"

# estimate prints the time and cost of a run, the plan's 1 to 1.5 hours a cluster up to its 2.5-hour cap, at the plan's hourly cost
# the 15-minute minimum uptime after ready is inside a full run, and is what a run that fails early still costs
estimate() {
  local hourly
  case $config in
    eks-standard) hourly=0.58 ;; eks-auto) hourly=0.60 ;; aks-standard) hourly=0.55 ;;
    aks-automatic) hourly=0.75 ;; gke-standard) hourly=0.35 ;; gke-autopilot) hourly=0.38 ;;
  esac
  printf '# estimate: 1 to 1.5 hours, at most 2.5, about $%s an hour, so $%s to $%s, $%s at the cap\n' "$hourly" \
    "$(echo "$hourly" | awk '{printf "%.2f", $1}')" "$(echo "$hourly" | awk '{printf "%.2f", $1 * 1.5}')" "$(echo "$hourly" | awk '{printf "%.2f", $1 * 2.5}')" >&3
  printf '# a run that fails early still keeps the cluster up 15 minutes after ready, about $%s\n' "$(echo "$hourly" | awk '{printf "%.2f", $1 / 4}')" >&3
}

# checking if the run is real, if so the setdrift and tally binaries are built and the cloud credentials checked before anything is created
if [[ $apply == 1 ]]; then
  # readable by the user alone, since it holds what the cluster and the cloud said
  (umask 077 && mkdir -p "$keep") && chmod 700 "$keep"
  make -C "$repo" build >/dev/null
  (cd "$repo" && go build -o "$tally" ./test/article2/tally)
  cloud_check
else
  printf '# %s, print-only: these are the commands --apply runs, read-only checks and waits shown as comments\n' "$config" >&3
  estimate
fi
# invoking preflight to check the cloud offers A2_MINOR for this configuration, its defined in the cloud script
preflight

# taking the lock of this configuration before the trap, since its cluster name is fixed, a second run of it would otherwise delete the first run's cluster
# a second run stops here, before the trap, so it deletes nothing, e2e_lock is defined in test/e2e/e2e-lib.sh
[[ $apply == 1 ]] && e2e_lock "a2-$config"
started=$(date +%s)
# cleanup takes the exit status of the run, deletes what the cloud script made, then exits with that status
# it runs however the run ends, so a failure or ctrl-c still leaves nothing billing
cleanup() {
  local rc=$?
  # ignoring ctrl-c from here, a second one during the 15-minute hold would otherwise stop the run before it deletes anything
  # set -e goes off too, one failed step of a cleanup must never stop the deletes after it
  e2e_cleanup_begins
  note "cleanup, deleting everything the run made"
  # checking if a real run failed, if so its diagnostics are written before anything changes, never a Secret or Helm values
  if [[ $apply == 1 ]] && ((rc != 0)); then
    e2e_ctx=$context e2e_keep=$keep
    diag_dump run || true
  fi
  # invoking the teardown snapshot first and the minimum uptime second, both in lib.sh, so nothing is deleted before either
  snapshot_before_teardown || true
  hold_up || true
  # checking if the cleanup left anything, if so a run that passed still exits 1, so a leak never reads as a clean run
  cleanup_cloud || { say "WARNING: the cleanup left something of the run, see above"; [[ $rc != 0 ]] || rc=1; }
  [[ $apply == 1 ]] && say "the cluster existed for $(( ($(date +%s) - started) / 60 )) minutes, results in $keep"
  rm -rf "$work"
  e2e_unlock
  e2e_raw_tidy "$rc"
  exit "$rc"
}
# running cleanup on exit, ctrl-c or termination, which record the signal so the cleanup skips the 15-minute hold
e2e_traps cleanup

# 1, the cluster with its create-time settings
create
credentials
# 2, the 3 nodes pinned and the placeholder Deployment holding them
# checking the mode, an automatic mode makes nodes only for pods, so its pool and placeholder go on once the API is steady and before the gate
if [[ $mode == auto ]]; then
  api_steady
  kapply "$here/manifests/namespaces.yaml"
  pin
  kapply "$here/manifests/placeholder.yaml"
fi
# invoking gate_ready, its defined in lib.sh
gate_ready
versions create
if [[ $mode == standard ]]; then
  kapply "$here/manifests/namespaces.yaml"
  pin
  kapply "$here/manifests/placeholder.yaml"
fi
hold
# 3, the cluster as created
settle A
settled_at=$(date +%s)
versions export-A
export_as A
# 4, the post-create features in the fixed order, a feature already on at create is recorded as such
for feature in netpol csi logging secrets identity gateway prometheus; do
  note "feature $feature"
  "feature_$feature"
done
# 5, the cluster with the features
settle B
versions export-B
export_as B
# 6, measures 2 and 3, the admission set and the runtime tests
record
defaults
admission
runtime
diff_ab
# 7, measure 6, then the cleanup above deletes and sweeps
translate_sibling

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
