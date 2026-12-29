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
#
# it also holds guard_gt_delete, the only way the ground-truth sweep, test/e2e/groundtruth/lib/sweep.sh, deletes on Azure
# that run works on the standing cluster setdrift-fixture, so guard_gt_delete reaches only into the node resource group the cluster names,
# never the cluster, its own group or any other group, see the comment above guard_gt_delete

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

# guard_gt_delete takes a kind the ground-truth sweep picks and its id, and deletes it on setdrift-fixture only when all of these hold
#   the run holds the lock testcluster-azure-fixture, so no other run or fixture script works on the cluster meanwhile
#   the id is in the node resource group the cluster itself names, read again for each delete, compared whole and without case
#   an address, Private Link service, disk or snapshot still carries tags, read again just before the delete,
#     whose every Service or claim is in a namespace sd-gt-<run>- of this run
#   a rule, probe or frontend of a load balancer is named a<uid31> or a<uid31>-... for a uid this run recorded, and no live Service has that uid,
#     the load balancer itself is never deleted, other Services use it
#   a k8s-azure-lb_ security rule loses only this run's addresses, and goes only when no other destination is left
# a Private Link service with a connection, or a frontend a Private Link service still uses, is refused for the owner
# it returns 0 when the target is gone or was deleted, and 1 with a reason when refused, and logs each delete and refusal in the run's folder
#
# the caller sets gt_run and gt_work, the run's id and folder, whose record-azure holds the uid and ip lines of the run's Services,
# gt_az_sub, gt_az_rg and gt_az_cluster, the fixture, and gt_az_kubeconfig, its kubeconfig

# guard_gt_log takes a word and the rest of a line, and adds it to the run's guard log
guard_gt_log() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" >>"$gt_work/azure-guard.log"; }

# guard_gt_refuse takes a reason and prints and logs it as a refusal, the caller returns 1 after it
guard_gt_refuse() {
  refuse "$*"
  [[ -n ${gt_work:-} && -d $gt_work ]] && guard_gt_log REFUSED "$*"
  return 0
}

# guard_gt_lock prints the folder of the lock testcluster-azure-fixture, as e2e_lock in e2e-lib.sh makes it
guard_gt_lock() { echo "${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/locks/testcluster-azure-fixture"; }

# guard_gt_locked checks this process holds the lock testcluster-azure-fixture
guard_gt_locked() {
  local dir
  dir=$(guard_gt_lock)
  [[ $(cat "$dir/pid" 2>/dev/null || true) == "$$" ]] || {
    guard_gt_refuse "run $gt_run doesnt hold the lock testcluster-azure-fixture at $dir"
    return 1
  }
}

# guard_gt_gone takes az's error file and says whether it names a resource that isnt there
guard_gt_gone() { grep -qiE 'notfound|not found|could not be found' "$1"; }

# guard_gt_fixture prints the subscription id and the node resource group of the fixture, read from the cluster itself
# it refuses a cluster that isnt the one named, and a node resource group that isnt an MC_ group or is a group the e2e keeps
guard_gt_fixture() {
  local out id rg sub want
  out=$(az aks show --subscription "$gt_az_sub" -g "$gt_az_rg" -n "$gt_az_cluster" --query '{id: id, nodeResourceGroup: nodeResourceGroup}' -o json 2>/dev/null) || {
    guard_gt_refuse "could not read $gt_az_cluster in $gt_az_rg to learn its node resource group"
    return 1
  }
  id=$(jq -r '.id // ""' <<<"$out") rg=$(jq -r '.nodeResourceGroup // ""' <<<"$out")
  sub=$(sed -n 's|^/subscriptions/\([0-9a-fA-F-]*\)/.*|\1|p' <<<"$id")
  want="/subscriptions/$sub/resourcegroups/$gt_az_rg/providers/microsoft.containerservice/managedclusters/$gt_az_cluster"
  # checking the answer is the cluster asked for, so a node group of another cluster is never taken
  if [[ -z $sub || $(lower "$id") != $(lower "$want") ]]; then
    guard_gt_refuse "az aks show answered with ${id:-no id}, not $gt_az_cluster in $gt_az_rg"
    return 1
  fi
  local mc='^[Mm][Cc]_[A-Za-z0-9_.()-]+$'
  if [[ ! $rg =~ $mc || $(lower "$rg") == $(lower "$gt_az_rg") || $(lower "$rg") == $(lower "$e2e_group") ]]; then
    guard_gt_refuse "the node resource group of $gt_az_cluster is ${rg:-<none>}, not an MC_ group of its own"
    return 1
  fi
  echo "$sub $rg"
}

# guard_gt_in_group takes an id, the subscription id and the node resource group, and checks the id is a resource of that one group
# the whole group segment is compared, so a group whose name starts the same is refused
guard_gt_in_group() {
  local id=$1 sub=$2 rg=$3
  if [[ $id == *..* || $id == *[[:space:]]* || $(lower "$id") != "$(lower "/subscriptions/$sub/resourceGroups/$rg/providers/")"?* ]]; then
    guard_gt_refuse "$id is not a resource in $rg, the node resource group of $gt_az_cluster"
    return 1
  fi
}

# guard_gt_services prints the fixture's Services as JSON, every namespace, so a live Service is never missed
guard_gt_services() {
  kubectl --kubeconfig "$gt_az_kubeconfig" --request-timeout=60s get services -A -o json 2>/dev/null || {
    guard_gt_refuse "could not list the Services on $gt_az_cluster to check none still uses what the run left"
    return 1
  }
}

# guard_gt_record takes uid or ip and prints those lines of the run's record
guard_gt_record() {
  [[ -f $gt_work/record-azure ]] || return 0
  awk -v k="$1" '$1 == k && NF == 2 {print $2}' "$gt_work/record-azure" | sort -u
}

# guard_gt_lbname takes a Service uid and prints the name AKS gives its frontend and the start of its rules' and probes' names,
# a and the uid without dashes cut to 32 characters, k8s.io/cloud-provider@v0.37.4 cloud.go:89-98 DefaultLoadBalancerName,
# which kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/azure_loadbalancer.go:534-536 GetLoadBalancerName returns
guard_gt_lbname() { local n=a${1//-/}; echo "${n:0:32}"; }

# guard_gt_owns takes a part's name and an LB name, and checks the part is named lbname or lbname-...
# frontends azure_loadbalancer.go:5201-5229, rules azure_standard.go:286-303, probes take the rule's name, azure_loadbalancer_healthprobe.go:199
guard_gt_owns() { [[ $1 == "$2" || $1 == "$2"-* ]]; }

# guard_gt_resource takes a kind, an id, the subscription id and the node resource group, and deletes an address, Private Link service, disk or snapshot of the run
guard_gt_resource() {
  local kind=$1 id=$2 sub=$3 rg=$4 want err out owners o p
  case $kind in
    address) want=microsoft.network/publicipaddresses ;;
    private-link-service) want=microsoft.network/privatelinkservices ;;
    disk) want=microsoft.compute/disks ;;
    snapshot) want=microsoft.compute/snapshots ;;
  esac
  guard_gt_in_group "$id" "$sub" "$rg" || return 1
  err=$(mktemp)
  # reading the resource again just before the delete, a resource that isnt there is gone, any other failure is refused
  if ! out=$(az resource show --subscription "$sub" --ids "$id" -o json 2>"$err"); then
    if guard_gt_gone "$err"; then
      rm -f "$err"
      guard_gt_log GONE "$kind $id"
      say "already gone: $id"
      return 0
    fi
    rm -f "$err"
    guard_gt_refuse "could not read $id"
    return 1
  fi
  rm -f "$err"
  if [[ $(lower "$(jq -r '.type // ""' <<<"$out")") != "$want" ]]; then
    guard_gt_refuse "$id is a $(jq -r '.type // "resource of no type"' <<<"$out"), not the $kind the sweep picked"
    return 1
  fi
  # every Service the tags name, namespace/name comma separated, and every claim's namespace must be of this run
  owners=$(jq -r '(.tags // {}) as $t
      | (($t["k8s-azure-service"] // ""), ($t["k8s-azure-owner-service"] // "") | split(",")[] | gsub("^\\s+|\\s+$"; "") | select(. != "") | "svc " + .),
        (($t["kubernetes.io-created-for-pvc-namespace"] // ""), ($t["kubernetes.io-created-for-volumesnapshot-namespace"] // "") | select(. != "") | "ns " + .)' <<<"$out")
  if [[ -z $owners ]]; then
    guard_gt_refuse "$id carries no k8s-azure-service, k8s-azure-owner-service or claim namespace tag, so it cant be shown to be run $gt_run's"
    return 1
  fi
  p="sd-gt-$gt_run-"
  while read -r o; do
    case $o in
      "svc "*/*) o=${o#svc } ;;
      "ns "*) o=${o#ns }/ ;;
      *) guard_gt_refuse "$id names ${o#* }, which isnt namespace/name"; return 1 ;;
    esac
    if [[ ${o%%/*} != "$p"?* ]]; then
      guard_gt_refuse "$id is also tagged for ${o%/}, outside run $gt_run's namespaces $p..."
      return 1
    fi
  done <<<"$owners"
  # a Private Link service someone connected to is the owner's to remove, a delete would cut that endpoint off
  if [[ $kind == private-link-service ]] && [[ $(jq '(.properties.privateEndpointConnections // []) | length' <<<"$out") != 0 ]]; then
    guard_gt_refuse "the Private Link service $id has a private endpoint connection, the owner removes it"
    return 1
  fi
  say "deleting $kind $id"
  az resource delete --subscription "$sub" --ids "$id" --output none || { guard_gt_refuse "deleting $id failed"; return 1; }
  guard_gt_log DELETED "$kind $id"
}

# guard_gt_lb_part takes a kind, lb-rule, lb-probe or lb-frontend, the id the sweep gives it, <load balancer id>|<rule, probe or frontend-ip>|<name>,
# the subscription id and the node resource group, and deletes that one part, never the load balancer
guard_gt_lb_part() {
  local kind=$1 target=$2 sub=$3 rg=$4 lb part name want field lbname uid live mine="" svc err out pls fe
  lb=${target%%|*} part=${target#*|} name=${target##*|}
  part=${part%|*}
  case $kind in
    lb-rule) want=rule field=loadBalancingRules ;;
    lb-probe) want=probe field=probes ;;
    lb-frontend) want=frontend-ip field=frontendIPConfigurations ;;
  esac
  if [[ $target != "$lb|$part|$name" || $part != "$want" || -z $name || $name == *[!A-Za-z0-9_.-]* ]]; then
    guard_gt_refuse "$target isnt a load balancer $want the sweep picks"
    return 1
  fi
  guard_gt_in_group "$lb" "$sub" "$rg" || return 1
  lbname=${lb##*/}
  if [[ $(lower "$lb") != "$(lower "/subscriptions/$sub/resourceGroups/$rg/providers/Microsoft.Network/loadBalancers/$lbname")" || -z $lbname ]]; then
    guard_gt_refuse "$lb isnt a load balancer of $rg"
    return 1
  fi
  # the part must be named for a Service this run recorded
  for uid in $(guard_gt_record uid); do
    [[ $uid =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] || continue
    guard_gt_owns "$name" "$(guard_gt_lbname "$uid")" && mine=$uid
  done
  if [[ -z $mine ]]; then
    guard_gt_refuse "$want $name of $lbname isnt named a<uid31> for a Service run $gt_run recorded"
    return 1
  fi
  # a live Service named the same still uses the part, whatever namespace its in
  svc=$(guard_gt_services) || return 1
  for live in $(jq -r '.items[].metadata.uid // empty' <<<"$svc"); do
    if guard_gt_owns "$name" "$(guard_gt_lbname "$live")"; then
      guard_gt_refuse "$want $name of $lbname belongs to the live Service $(jq -r --arg u "$live" '.items[] | select(.metadata.uid == $u) | .metadata.namespace + "/" + .metadata.name' <<<"$svc")"
      return 1
    fi
  done
  err=$(mktemp)
  # reading the load balancer again, a part that isnt there is gone
  if ! out=$(az network lb show --subscription "$sub" -g "$rg" -n "$lbname" -o json 2>"$err"); then
    if guard_gt_gone "$err"; then
      rm -f "$err"
      guard_gt_log GONE "$kind $target"
      say "already gone: $target"
      return 0
    fi
    rm -f "$err"
    guard_gt_refuse "could not read the load balancer $lbname"
    return 1
  fi
  rm -f "$err"
  if [[ -z $(jq -r --arg f "$field" --arg n "$name" '(.[$f] // [])[] | select(.name == $n) | .name' <<<"$out") ]]; then
    guard_gt_log GONE "$kind $target"
    say "already gone: $target"
    return 0
  fi
  # a frontend a Private Link service still uses is the owner's to free, the service would lose its load balancer
  if [[ $kind == lb-frontend ]]; then
    pls=$(az network private-link-service list --subscription "$sub" -g "$rg" -o json 2>/dev/null) || {
      guard_gt_refuse "could not list the Private Link services of $rg to check none uses $name"
      return 1
    }
    fe=$(lower "$lb/frontendIPConfigurations/$name")
    if jq -e --arg fe "$fe" 'any(.[]; any((.loadBalancerFrontendIpConfigurations // [])[]; (.id // "" | ascii_downcase) == $fe))' <<<"$pls" >/dev/null; then
      guard_gt_refuse "the frontend $name of $lbname is still used by a Private Link service, the owner removes that first"
      return 1
    fi
  fi
  say "deleting $want $name of $lbname"
  az network lb "$want" delete --subscription "$sub" -g "$rg" --lb-name "$lbname" -n "$name" --output none ||
    { guard_gt_refuse "deleting $want $name of $lbname failed"; return 1; }
  guard_gt_log DELETED "$kind $target"
}

# guard_gt_nsg_rule takes the id the sweep gives a security rule, <security group id>|rule|<name>, the subscription id and the node resource group,
# and takes this run's addresses out of the rule's destinations, deleting the rule only when no other destination is left
# cloud-provider-azure names the rule by a hash of protocol, sources and ports, so it can serve other Services too,
# kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/securitygroup/securityrule.go:44-71
guard_gt_nsg_rule() {
  local target=$1 sub=$2 rg=$3 nsg name nsgname err out run_ips svc dests ip left=() drop=() live
  nsg=${target%%|*} name=${target##*|}
  if [[ $target != "$nsg|rule|$name" || $name != k8s-azure-lb_* || $name == *[!A-Za-z0-9_.-]* ]]; then
    guard_gt_refuse "$target isnt a k8s-azure-lb_ security rule"
    return 1
  fi
  guard_gt_in_group "$nsg" "$sub" "$rg" || return 1
  nsgname=${nsg##*/}
  if [[ $(lower "$nsg") != "$(lower "/subscriptions/$sub/resourceGroups/$rg/providers/Microsoft.Network/networkSecurityGroups/$nsgname")" || -z $nsgname ]]; then
    guard_gt_refuse "$nsg isnt a network security group of $rg"
    return 1
  fi
  run_ips=$(guard_gt_record ip)
  if [[ -z $run_ips ]]; then
    guard_gt_refuse "run $gt_run recorded no address, so no destination of $name can be shown to be its"
    return 1
  fi
  err=$(mktemp)
  # reading the rule again just before the change
  if ! out=$(az network nsg rule show --subscription "$sub" -g "$rg" --nsg-name "$nsgname" -n "$name" -o json 2>"$err"); then
    if guard_gt_gone "$err"; then
      rm -f "$err"
      guard_gt_log GONE "nsg-rule $target"
      say "already gone: $target"
      return 0
    fi
    rm -f "$err"
    guard_gt_refuse "could not read the security rule $name of $nsgname"
    return 1
  fi
  rm -f "$err"
  dests=$(jq -r '[.destinationAddressPrefix // empty] + (.destinationAddressPrefixes // []) | .[] | select(. != "")' <<<"$out" | sort -u)
  for ip in $dests; do
    if grep -qxF "$ip" <<<"$run_ips"; then drop+=("$ip"); else left+=("$ip"); fi
  done
  if ((${#drop[@]} == 0)); then
    guard_gt_log GONE "nsg-rule $target, none of run $gt_run's addresses is left in it"
    say "already clean: $target"
    return 0
  fi
  # an address a live Service holds again, as Azure can hand a freed address to another Service, stays in the rule
  svc=$(guard_gt_services) || return 1
  live=$(jq -r '.items[] | ((.status.loadBalancer.ingress // [])[] | .ip // empty), (.spec.loadBalancerIP // empty)' <<<"$svc")
  for ip in "${drop[@]}"; do
    if grep -qxF "$ip" <<<"$live"; then
      guard_gt_refuse "$ip in $name of $nsgname is an address of a live Service again, the owner checks it"
      return 1
    fi
  done
  if ((${#left[@]} == 0)); then
    say "deleting security rule $name of $nsgname, its only destinations were run $gt_run's ${drop[*]}"
    az network nsg rule delete --subscription "$sub" -g "$rg" --nsg-name "$nsgname" -n "$name" --output none ||
      { guard_gt_refuse "deleting $name of $nsgname failed"; return 1; }
    guard_gt_log DELETED "nsg-rule $target"
    return 0
  fi
  say "taking run $gt_run's ${drop[*]} out of security rule $name of $nsgname, keeping ${left[*]}"
  az network nsg rule update --subscription "$sub" -g "$rg" --nsg-name "$nsgname" -n "$name" --destination-address-prefixes "${left[@]}" --output none ||
    { guard_gt_refuse "updating $name of $nsgname failed"; return 1; }
  guard_gt_log UPDATED "nsg-rule $target, removed ${drop[*]}, kept ${left[*]}"
}

# guard_gt_delete takes a kind and an id as gt sweep-select prints them, and deletes the target only when the rules above guard_gt_log allow it
guard_gt_delete() {
  local kind=$1 target=$2 fixture sub rg
  # checking the run and the fixture are known, an empty run id would match every run's namespaces
  if [[ ! ${gt_run:-} =~ ^[a-z0-9]{4,12}$ || -z ${gt_work:-} || ! -d ${gt_work:-} || -z ${gt_az_sub:-} || -z ${gt_az_rg:-} || -z ${gt_az_cluster:-} || -z ${gt_az_kubeconfig:-} ]]; then
    guard_gt_refuse "no run id, run folder, fixture or fixture kubeconfig set"
    return 1
  fi
  guard_gt_locked || return 1
  fixture=$(guard_gt_fixture) || return 1
  sub=${fixture% *} rg=${fixture#* }
  case $kind in
    address | private-link-service | disk | snapshot) guard_gt_resource "$kind" "$target" "$sub" "$rg" ;;
    lb-rule | lb-probe | lb-frontend) guard_gt_lb_part "$kind" "$target" "$sub" "$rg" ;;
    nsg-rule) guard_gt_nsg_rule "$target" "$sub" "$rg" ;;
    *) guard_gt_refuse "$kind $target isnt a kind the ground-truth sweep deletes on Azure"; return 1 ;;
  esac
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
