#!/usr/bin/env bash
# holds guard_delete, the only way the Azure e2e deletes anything, sourced by aks.sh and tested by azure-guard-test.sh
# the SetDrift platform runs in the same subscription, so a delete must never reach past what this run made
# guard_delete refuses every target but these
#   a resource in setdrift-e2e-testing-rg tagged setdrift-e2e-run with the id of this run
#   a role assignment scoped to such a resource
#   the node resource group setdrift-e2e-node-<run> whose managedBy is the cluster of this run
# the group setdrift-e2e-testing-rg itself is never a target, it stays between runs
#
# the caller sets account to the subscription id, run to the id of the run and name to the name of its cluster
# it also defines say, which cloud-run.sh does

# the one group the Azure e2e works in
e2e_group=setdrift-e2e-testing-rg

# lower takes a string and prints it in lower case, since Azure compares ids without case
lower() { printf %s "$1" | tr '[:upper:]' '[:lower:]'; }

# refuse takes a reason and prints it as a refusal, the caller returns 1 after it
refuse() { printf '==> REFUSED: %s\n' "$*" >&2; }

# guard_owned takes a resource id and checks its in the e2e group and tagged with the id of this run
# it prints present when it is, gone when no such resource exists, and returns 1 with a reason for anything else
guard_owned() {
  local id=$1 prefix tag err
  prefix=$(lower "/subscriptions/$account/resourceGroups/$e2e_group/providers/")
  # checking the id names something under the providers of the e2e group, so the group itself and every other group fail here
  if [[ $id == *..* || $id == *[[:space:]]* || $(lower "$id") != "$prefix"?* ]]; then
    refuse "$id is not a resource in $e2e_group of subscription $account"
    return 1
  fi
  err=$(mktemp)
  # reading the run tag of the resource, a resource that isnt there is gone, any other failure is refused
  if ! tag=$(az resource show --subscription "$account" --ids "$id" --query 'tags."setdrift-e2e-run"' -o tsv 2>"$err"); then
    if grep -qiE 'notfound|not found|could not be found' "$err"; then
      rm -f "$err"
      echo gone
      return 0
    fi
    rm -f "$err"
    refuse "could not read the tags of $id"
    return 1
  fi
  rm -f "$err"
  # checking the tag is this run's, so a resource of another run or one without the tag is refused
  if [[ $tag != "$run" ]]; then
    refuse "$id is tagged setdrift-e2e-run=${tag:-<none>}, not this run's $run"
    return 1
  fi
  echo present
}

# guard_delete takes a kind, resource, role-assignment or node-group, and the resource id, assignment id or group name
# it deletes the target only when the rules at the top of this file allow it, returns 0 when its gone, and 1 with a reason when refused
guard_delete() {
  local kind=$1 target=$2 state lt lscope scope managed cluster err
  # checking the run is known, since an empty run id would match resources with no tag
  if [[ -z ${run:-} || -z ${account:-} || -z ${name:-} ]]; then
    refuse "no run id, subscription or cluster name set"
    return 1
  fi
  case $kind in
  resource)
    state=$(guard_owned "$target") || return 1
    [[ $state == gone ]] && { say "already gone: $target"; return 0; }
    say "deleting $target"
    az resource delete --subscription "$account" --ids "$target" --output none
    ;;
  role-assignment)
    # an assignment id is the id of its scope followed by /providers/Microsoft.Authorization/roleAssignments/<name>
    lt=$(lower "$target")
    if [[ $lt != */providers/microsoft.authorization/roleassignments/* ]]; then
      refuse "$target is not a role assignment"
      return 1
    fi
    lscope=${lt%/providers/microsoft.authorization/roleassignments/*}
    scope=${target:0:${#lscope}}
    # checking the scope is a resource of this run, an assignment on the e2e group, another group or the subscription is refused
    state=$(guard_owned "$scope") || return 1
    if [[ $state == gone ]]; then
      refuse "the scope of $target is gone, so it cant be checked as this run's"
      return 1
    fi
    say "deleting role assignment $target"
    az role assignment delete --subscription "$account" --ids "$target" --output none
    ;;
  node-group)
    # checking the group is the one named for this run, which also rules out the e2e group and every other group
    if [[ $target != "setdrift-e2e-node-$run" ]]; then
      refuse "$target is not this run's node resource group setdrift-e2e-node-$run"
      return 1
    fi
    err=$(mktemp)
    # reading what manages the group, a group that isnt there is gone, any other failure is refused
    if ! managed=$(az group show --subscription "$account" --name "$target" --query managedBy -o tsv 2>"$err"); then
      if grep -qiE 'notfound|not found|could not be found' "$err"; then
        rm -f "$err"
        say "already gone: $target"
        return 0
      fi
      rm -f "$err"
      refuse "could not read $target"
      return 1
    fi
    rm -f "$err"
    cluster="/subscriptions/$account/resourceGroups/$e2e_group/providers/Microsoft.ContainerService/managedClusters/$name"
    # checking the group is managed by the cluster of this run, so a group another cluster manages is refused
    if [[ $(lower "$managed") != $(lower "$cluster") ]]; then
      refuse "$target is managed by ${managed:-nothing}, not this run's cluster $name"
      return 1
    fi
    say "deleting node resource group $target"
    az group delete --subscription "$account" --name "$target" --yes --output none
    ;;
  *)
    refuse "unknown kind $kind"
    return 1
    ;;
  esac
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
