#!/usr/bin/env bash
# checks the delete guard of the article's AKS cleanup with a stand-in az, so nothing reaches Azure
# drop deletes a resource only when its in setdrift-e2e-testing-rg and tagged with this run, drop_assignment a role assignment only when its scope is such a resource
# the cases mirror test/e2e/azure-guard-test.sh, which checks the engine e2e's guard_delete the same way
#
#   test/article2/guard-test.sh
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# the names run.sh sets before it sources aks.sh, an applied standard run
stamp=20261221T120000Z mode=standard apply=1 work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# say, note, redact, x and xo stand in for lib.sh's, so only the guard of aks.sh runs
say() { printf '==> %s\n' "$*" >&2; }
note() { :; }
redact() { cat; }
x() { "$@"; }
xo() { shift; "$@"; }
# shellcheck source=aks.sh
source "$here/aks.sh"
account=00000000-0000-0000-0000-000000000001 cloud_ready=1 location=eastus
g=/subscriptions/$account/resourceGroups/$rg/providers
log=$work/log
# az stands in for the Azure CLI, resource show answers with the run tag from the table below, every delete is only logged
az() {
  local id
  case "$1 $2" in
  "resource show")
    # reading the id from --ids, wherever it sits among the flags
    id=$(printf '%s\n' "$@" | sed -n '/^--ids$/{n;p;}')
    # any id ending /x/y/mine answers with this run's tag, whatever its group or subscription, so only the guard's own checks can refuse it
    case $id in
    "$g/Microsoft.ContainerService/managedClusters/$name" | */x/y/mine) echo "$run" ;;
    */x/y/other) echo 999999aaaaaa ;;
    */x/y/untagged) echo "" ;;
    *) echo "ERROR: (ResourceNotFound) The Resource was not found." >&2; return 3 ;;
    esac
    ;;
  "resource delete" | "role assignment") echo "$*" >>"$log" ;;
  *) echo "unexpected az $*" >&2; return 1 ;;
  esac
}

fails=0
# expect takes refuse, allow or skip and a guarded call
# refuse must fail and delete nothing, allow must succeed and delete exactly one thing, skip must succeed and delete nothing, as for a resource already gone
expect() {
  local want=$1 n rc
  shift
  : >"$log"
  "$@" >/dev/null 2>&1
  rc=$?
  n=$(wc -l <"$log" | tr -d ' ')
  if [[ $want == refuse && ($rc == 0 || $n != 0) ]] || [[ $want == allow && ($rc != 0 || $n != 1) ]] || [[ $want == skip && ($rc != 0 || $n != 0) ]]; then
    say "FAILED: $want $*, returned $rc with $n deletes"
    fails=$((fails + 1))
  else
    say "ok: $want ${*:1:2}"
  fi
}
ra=providers/Microsoft.Authorization/roleAssignments/1
expect refuse drop "/subscriptions/$account/resourceGroups/setdrift-platform-rg/providers/x/y/mine"
expect refuse drop "/subscriptions/$account/resourceGroups/$rg"
expect refuse drop "/subscriptions/$account/resourceGroups/$rg/providers/"
expect refuse drop "$g/x/y/other"
expect refuse drop "$g/x/y/untagged"
expect refuse drop "$g/../../setdrift-platform-rg/providers/x/y/mine"
expect refuse drop "/subscriptions/11111111-1111-1111-1111-111111111111/resourceGroups/$rg/providers/x/y/mine"
expect refuse drop_assignment "/subscriptions/$account/resourceGroups/$rg/$ra"
expect refuse drop_assignment "/subscriptions/$account/$ra"
expect refuse drop_assignment "$g/x/y/other/$ra"
expect refuse drop_assignment "$g/x/y/gone/$ra"
expect refuse drop_assignment "/subscriptions/$account/resourceGroups/setdrift-platform-rg/providers/x/y/mine/$ra"
expect refuse drop ""
expect allow drop "$g/x/y/mine"
expect allow drop_assignment "$g/Microsoft.ContainerService/managedClusters/$name/$ra"
# a resource already gone succeeds and deletes nothing
expect skip drop "$g/x/y/gone"


# a failed read never reads as gone or as nothing left, in the EKS and GKE teardowns, with stand-in clouds
# teardown takes a cloud's file, a mode and code, and runs the code with the file's functions, every cloud call failing with ERR
# the names set here are read by the file it sources
# shellcheck disable=SC2034
teardown() {
  (
    source "$here/../e2e/e2e-lib.sh"
    name=shop mode=$2 config=shop context=shop work=$work apply=1
    # shellcheck source=/dev/null
    source "$here/$1.sh"
    name=shop context=shop project=shop region=us-central1
    export E2E_CLI_DEADLINE=1 E2E_RETRY_FIRST_PAUSE=1
    # eksctl, kubectl and the deletes all pass, only the reads fail
    x() { :; }
    xo() { shift; "$@"; }
    env() { echo "$ERR" >&2; return 1; }
    aws() { echo "$ERR" >&2; return 1; }
    gcloud() { echo "$ERR" >&2; return 1; }
    e2e_wait_until() { shift 2; "$@"; }
    sleep() { :; }
    eval "$3"
  )
}
# check takes a description and a command
check() {
  local what=$1
  shift
  if "$@" >/dev/null 2>&1; then say "ok: $what"; else say "FAILED: $what"; fails=$((fails + 1)); fi
}
ERR='An error occurred (InternalFailure): try later'
check "an EKS stack that cant be read isnt gone" teardown eks standard '! stack_gone shop'
check "an EKS stack that cant be read fails the stack retry" teardown eks standard '! stack_retry'
check "an EKS teardown that cant list what is left fails" teardown eks standard '! cleanup_cloud'
ERR='An error occurred (ValidationError): Stack with id shop does not exist'
check "a missing EKS stack is gone" teardown eks standard 'stack_gone shop && stack_retry'
ERR='ERROR: (gcloud) UNAVAILABLE: try later'
check "a GKE teardown that cant list what is left fails" teardown gke standard '! cleanup_cloud'

((fails == 0)) || { say "$fails cases failed"; exit 1; }
say "all cases passed"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
