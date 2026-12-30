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

# the AKS sweep goes on to the kinds after one whose list fails, so the run's resources a later kind finds are still deleted
# list fails for the queries naming a2-<run>, those of the monitoring kinds and the sweep, and finds a resource of the run for the plain tag query
sweep_goes_on() {
  (
    claim() { :; }
    gone_or_wait() { :; }
    list() { [[ $1 != *"a2-$run"* ]] || return 1; echo "$g/x/y/mine"; }
    export E2E_CLI_DEADLINE=1 E2E_RETRY_FIRST_PAUSE=1
    : >"$log"
    ! cleanup_cloud >/dev/null 2>&1 && grep -q "resource delete .*$g/x/y/mine" "$log"
  )
}
if sweep_goes_on; then say "ok: the AKS sweep goes on past a kind it cant list"; else say "FAILED: the AKS sweep goes on past a kind it cant list"; fails=$((fails + 1)); fi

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
# fails takes a command and succeeds when it fails and says why with a WARNING or FAILED line, so a teardown that breaks any other way never passes
fails() {
  local out
  out=$("$@" 2>&1) && return 1
  grep -qE "==> (WARNING|FAILED): " <<<"$out"
}
# check takes a description and a command
check() {
  local what=$1
  shift
  if "$@" >/dev/null 2>&1; then say "ok: $what"; else say "FAILED: $what"; fails=$((fails + 1)); fi
}
ERR='An error occurred (InternalFailure): try later'
# stack_gone is a quiet test, so its negative case leans on the positive one below, with the same function
check "an EKS stack that cant be read isnt gone" teardown eks standard '! stack_gone shop'
check "an EKS stack that cant be read fails the stack retry" fails teardown eks standard 'stack_retry'
check "an EKS teardown that cant list what is left fails" fails teardown eks standard 'cleanup_cloud'
ERR='An error occurred (ValidationError): Stack with id shop does not exist'
check "a missing EKS stack is gone" teardown eks standard 'stack_gone shop && stack_retry'
ERR='ERROR: (gcloud) UNAVAILABLE: try later'
check "a GKE teardown that cant list what is left fails" fails teardown gke standard 'cleanup_cloud'

# gke_teardown takes the region GKE's not found errors name, and runs the GKE teardown with reads that work, the cluster and router gone and the lists empty
# shellcheck disable=SC2034
gke_teardown() {
  (
    source "$here/../e2e/e2e-lib.sh"
    name=shop mode=standard config=shop context=shop work=$work apply=1
    # shellcheck source=/dev/null
    source "$here/gke.sh"
    name=shop context=shop project=shop region=us-central1 router=shop-router gone_in=$1
    export E2E_CLI_DEADLINE=1 E2E_RETRY_FIRST_PAUSE=1
    x() { :; }
    kubectl() { :; }
    sleep() { :; }
    gcloud() {
      case "$1 $2 $3" in
        "container clusters describe") echo "ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: projects/shop/locations/$gone_in/clusters/$4." >&2; return 1 ;;
        "compute routers describe") printf '%s\n' "ERROR: (gcloud.compute.routers.describe) Could not fetch resource:" " - The resource 'projects/shop/regions/$gone_in/routers/$4' was not found" >&2; return 1 ;;
        *" list") return 0 ;;
        *) return 9 ;;
      esac
    }
    cleanup_cloud
  )
}
check "a GKE teardown that leaves nothing passes" gke_teardown us-central1
check "a GKE cluster and router not found in another region arent gone" fails gke_teardown us-east1

# the EKS teardown with reads that work, where what CloudFormation, AMP, CloudWatch and IAM still hold is set per case
# STACK is the cluster stack's state, or missing, LEFT a stack and its state the stack list finds, WS the recorded workspace's state, or missing,
# WSLIST and LOGS what the workspace and log group lists find, MODE auto or standard, IAM whether its node role or controller policy is there or missing,
# and RETRY fail for a stack_retry that fails
# eksctl, kubectl and the deletes all pass, and a missing thing answers with the error the cloud gives
# shellcheck disable=SC2034
eks_teardown() {
  (
    source "$here/../e2e/e2e-lib.sh"
    name=shop mode=$MODE config=shop context=shop work=$work apply=1
    # shellcheck source=/dev/null
    source "$here/eks.sh"
    name=shop context=shop region=us-east-1 account=000000000000 node_role=shop-node scraper="" workspace=ws-shop
    export E2E_CLI_DEADLINE=1 E2E_RETRY_FIRST_PAUSE=1
    x() { :; }
    xo() { shift; "$@"; }
    aws() { :; }
    env() {
      case "$*" in
        *describe-stacks*) [[ $STACK == missing ]] && { echo "An error occurred (ValidationError): Stack with id eksctl-shop-cluster does not exist" >&2; return 254; }; echo "$STACK" ;;
        *"eks describe-cluster"*) echo "An error occurred (ResourceNotFoundException): No cluster found for name: shop." >&2; return 254 ;;
        # the list gives LEFT only when the call asks for its state, by a status filter or by a query that drops DELETE_COMPLETE alone
        *list-stacks*)
          st=${LEFT##*$'\t'}
          if [[ $* == *--stack-status-filter* ]]; then [[ " $* " != *" $st "* ]] || echo "$LEFT"
          else [[ $st == DELETE_COMPLETE ]] || echo "$LEFT"; fi ;;
        *describe-workspace*) [[ $WS == missing ]] && { echo "An error occurred (ResourceNotFoundException): Workspace not found" >&2; return 254; }; echo "$WS" ;;
        *list-workspaces*) echo "$WSLIST" ;;
        *describe-log-groups*) echo "$LOGS" ;;
        *get-role* | *get-policy*) [[ $IAM == missing ]] && { echo "An error occurred (NoSuchEntity): The role or policy cannot be found." >&2; return 254; }; echo shop ;;
        *) echo "" ;;
      esac
    }
    [[ ${RETRY:-} == fail ]] && stack_retry() { return 1; }
    e2e_wait_until() { shift 2; "$@"; }
    sleep() { :; }
    cleanup_cloud
  )
}
# clean takes NAME=value settings for eks_teardown over a teardown that leaves nothing, and succeeds when cleanup_cloud does
clean() {
  (
    MODE=auto STACK=missing LEFT="" WS=missing WSLIST="" LOGS="" IAM=missing RETRY=""
    local a
    for a in "$@"; do eval "${a%%=*}=\${a#*=}"; done
    eks_teardown
  )
}
# leaks takes the settings of a teardown that leaves something, and succeeds when cleanup_cloud fails
leaks() { fails clean "$@"; }
check "an EKS teardown that leaves nothing passes" clean
check "an EKS cluster stack still DELETE_IN_PROGRESS fails the teardown" leaks STACK=DELETE_IN_PROGRESS
check "an EKS stack the list finds DELETE_IN_PROGRESS fails the teardown" leaks LEFT=$'eksctl-shop-cluster\tDELETE_IN_PROGRESS'
check "an EKS stack the list finds DELETE_COMPLETE passes" clean LEFT=$'eksctl-shop-cluster\tDELETE_COMPLETE'
check "an EKS stack retry that fails fails the teardown, even with an empty sweep" leaks RETRY=fail
check "an EKS cluster stack eksctl left CREATE_COMPLETE fails the teardown" leaks STACK=CREATE_COMPLETE
check "an EKS workspace still DELETING fails the teardown" leaks WS=DELETING
check "an EKS workspace the list finds fails the teardown" leaks WSLIST=ws-other
check "an EKS log group left fails the teardown" leaks LOGS=/aws/containerinsights/shop/performance
check "an EKS node role left fails the teardown" leaks IAM=there
check "an EKS standard teardown that leaves nothing passes" clean MODE=standard
check "an EKS controller policy left fails the teardown" leaks MODE=standard IAM=there

((fails == 0)) || { say "$fails cases failed"; exit 1; }
say "all cases passed"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
