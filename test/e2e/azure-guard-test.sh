#!/usr/bin/env bash
# tests guard_delete of azure-guard.sh without Azure: az is replaced by a function that answers from a fixed table and logs each delete instead of making it
# it checks that the guard refuses everything outside this run, and lets through only what this run made
#
#   azure-guard-test.sh   prints ok or FAILED for each case, and exits 1 when any failed
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
# shellcheck source=azure-guard.sh
source "$here/azure-guard.sh"
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"

# the run the guard acts for, in a made-up subscription
account=00000000-0000-0000-0000-000000000001
other=00000000-0000-0000-0000-000000000002
run=20261220120000abcd
name=setdrift-e2e-aks-$run
g=/subscriptions/$account/resourceGroups/$e2e_group
mc=$g/providers/Microsoft.ContainerService/managedClusters
mi=$g/providers/Microsoft.ManagedIdentity/userAssignedIdentities
ra=providers/Microsoft.Authorization/roleAssignments
log=$(mktemp)
# cleanup deletes the delete log however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -f "$log"
  exit "$rc"
}
trap cleanup EXIT

# az stands in for the Azure CLI: resource show and group show answer from the table below, every delete is only logged
az() {
  local id
  case "$1 $2" in
  "resource show")
    # reading the id from --ids, wherever it sits among the flags
    id=$(printf '%s\n' "$@" | sed -n '/^--ids$/{n;p;}')
    # the tags of each resource the table knows, by id
    case $id in
    "$mc/$name" | "$mi/sd-e2e-orders-$run") echo "$run" ;;
    "$mc/setdrift-e2e-aks-20261220110000beef") echo 20261220110000beef ;;
    "$mc/platform") echo "" ;;
    *) echo "ERROR: (ResourceNotFound) The Resource was not found." >&2; return 3 ;;
    esac
    ;;
  "group show")
    # the managedBy of each node resource group the table knows, by name
    case $6 in
    "setdrift-e2e-node-$run") echo "${NODE_MANAGED_BY-$mc/$name}" ;;
    *) echo "ERROR: (ResourceGroupNotFound) Resource group could not be found." >&2; return 3 ;;
    esac
    ;;
  "resource delete" | "group delete" | "role assignment") echo "$*" >>"$log" ;;
  *) echo "unexpected az $*" >&2; return 1 ;;
  esac
}

fails=0
# refused takes a description and a guard_delete call, and checks the guard refused it and deleted nothing
refused() {
  local what=$1 before
  shift
  before=$(wc -l <"$log")
  if (guard_delete "$@") 2>/dev/null; then
    say "FAILED: $what was allowed"
    fails=$((fails + 1))
  elif [[ $(wc -l <"$log") != "$before" ]]; then
    say "FAILED: $what was refused but still deleted"
    fails=$((fails + 1))
  else
    say "ok: refuses $what"
  fi
}
# allowed takes a description, the number of deletes it should make and a guard_delete call, and checks it went through
allowed() {
  local what=$1 want=$2 before
  shift 2
  before=$(wc -l <"$log")
  if (guard_delete "$@") 2>/dev/null && [[ $(($(wc -l <"$log") - before)) == "$want" ]]; then
    say "ok: allows $what"
  else
    say "FAILED: $what"
    fails=$((fails + 1))
  fi
}

refused "a cluster in another group" resource "/subscriptions/$account/resourceGroups/setdrift-platform-rg/providers/Microsoft.ContainerService/managedClusters/platform"
refused "the same group name in another subscription" resource "/subscriptions/$other/resourceGroups/$e2e_group/providers/Microsoft.ContainerService/managedClusters/$name"
refused "a resource in the e2e group with another run's tag" resource "$mc/setdrift-e2e-aks-20261220110000beef"
refused "a resource in the e2e group with no run tag" resource "$mc/platform"
refused "the e2e group itself" resource "$g"
refused "the e2e group itself, as a node group" node-group "$e2e_group"
refused "an id climbing out of the e2e group" resource "$g/providers/../../setdrift-platform-rg/providers/x/y/z"
refused "another run's node group" node-group setdrift-e2e-node-20261220110000beef
refused "an AKS-named node group of the platform" node-group MC_setdrift-platform-rg_platform_eastus
NODE_MANAGED_BY=$mc/setdrift-e2e-aks-20261220110000beef refused "this run's node group name managed by another cluster" node-group "setdrift-e2e-node-$run"
NODE_MANAGED_BY="" refused "this run's node group name managed by nothing" node-group "setdrift-e2e-node-$run"
refused "a role assignment on the e2e group" role-assignment "$g/$ra/11111111-1111-1111-1111-111111111111"
refused "a role assignment on the subscription" role-assignment "/subscriptions/$account/$ra/11111111-1111-1111-1111-111111111111"
refused "a role assignment on another run's cluster" role-assignment "$mc/setdrift-e2e-aks-20261220110000beef/$ra/11111111-1111-1111-1111-111111111111"
refused "something that isn't a role assignment, as one" role-assignment "$mc/platform"
refused "an unknown kind" group "$e2e_group"
run="" refused "anything, with no run id" resource "$mc/platform"

allowed "this run's role assignment on its cluster" 1 role-assignment "$mc/$name/$ra/22222222-2222-2222-2222-222222222222"
allowed "this run's identity" 1 resource "$mi/sd-e2e-orders-$run"
allowed "this run's cluster" 1 resource "$mc/$name"
allowed "this run's node group, managed by its cluster" 1 node-group "setdrift-e2e-node-$run"
allowed "a resource of this run that's already gone, deleting nothing" 0 resource "$mc/setdrift-e2e-aks-gone"

say "deletes the stand-in az logged, none of them made:"
sed 's/^/    az /' "$log" >&2
[[ $fails == 0 ]] || { say "$fails cases failed"; exit 1; }
say "all cases passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
