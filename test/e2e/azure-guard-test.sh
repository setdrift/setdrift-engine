#!/usr/bin/env bash
# tests guard_delete of azure-guard.sh without Azure: az is replaced by a function that answers from a fixed table and logs each delete instead of making it
# it checks that the guard refuses everything outside this run, and lets through only what this run made
# then it tests guard_gt_delete, the ground-truth sweep's guard on setdrift-fixture, with a fake az and kubectl on PATH, so no call reaches a cloud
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
tmp=$(mktemp -d)
# cleanup deletes the delete log and the ground-truth tests' folder however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -f "$log"
  rm -rf "$tmp"
  exit "$rc"
}
trap cleanup EXIT

# az stands in for the Azure CLI: resource show and group show answer from the table below, every delete is only logged
# shellcheck disable=SC2329 # guard_delete calls it, until the ground-truth cases put a fake az on PATH instead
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
# guard_fn is the guard the cases call, guard_delete first, then guard_gt_delete
guard_fn=guard_delete
# refused takes a description and a guard call, and checks the guard refused it and deleted nothing
refused() {
  local what=$1 before
  shift
  before=$(wc -l <"$log")
  if ("$guard_fn" "$@") 2>/dev/null; then
    say "FAILED: $what was allowed"
    fails=$((fails + 1))
  elif [[ $(wc -l <"$log") != "$before" ]]; then
    say "FAILED: $what was refused but still deleted"
    fails=$((fails + 1))
  else
    say "ok: refuses $what"
  fi
}
# allowed takes a description, the number of deletes it should make and a guard call, and checks it went through
allowed() {
  local what=$1 want=$2 before
  shift 2
  before=$(wc -l <"$log")
  if ("$guard_fn" "$@") 2>/dev/null && [[ $(($(wc -l <"$log") - before)) == "$want" ]]; then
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

# the ground-truth sweep's guard, guard_gt_delete, on the fixture setdrift-fixture, every az and kubectl a script on PATH that answers from the tables below
unset -f az
mkdir -p "$tmp/bin" "$tmp/work" "$tmp/cache"
# az answers the fixture's show, the resources, load balancer, Private Link services and security rules below, and logs each delete or update instead of making it
cat >"$tmp/bin/az" <<'FAKE'
#!/usr/bin/env bash
# flag takes a flag and the arguments, and prints the value that follows the flag
flag() { local f=$1; shift; while (($#)); do [[ $1 == "$f" ]] && { echo "$2"; return; }; shift; done; }
notfound() { echo "ERROR: (ResourceNotFound) The Resource was not found." >&2; exit 3; }
case "$1 $2 $3" in
  "aks show "*) printf '{"id": "%s", "nodeResourceGroup": "%s"}\n' "${FAKE_AKS_ID-$FAKE_CLUSTER_ID}" "${FAKE_NODE_RG-$FAKE_NODE}" ;;
  "resource show "*)
    id=$(flag --ids "$@")
    ip=$FAKE_N/providers/Microsoft.Network/publicIPAddresses pls=$FAKE_N/providers/Microsoft.Network/privateLinkServices
    case $id in
      "$ip/ip-run") echo '{"type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": "sd-gt-abcd1234-lb-x/shop"}}' ;;
      "$ip/ip-two") echo '{"type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": "sd-gt-abcd1234-lb-x/shop, sd-gt-abcd1234-lb-y/web"}}' ;;
      "$ip/ip-shared") echo '{"type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": "sd-gt-abcd1234-lb-x/shop,default/web"}}' ;;
      "$ip/ip-other-run") echo '{"type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": "sd-gt-abcd12345-lb-x/shop"}}' ;;
      "$ip/ip-bare") echo '{"type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": "sd-gt-abcd1234-"}}' ;;
      "$ip/ip-untagged") echo '{"type": "Microsoft.Network/publicIPAddresses", "tags": {}}' ;;
      "$ip/ip-a-disk") echo '{"type": "Microsoft.Compute/disks", "tags": {"kubernetes.io-created-for-pvc-namespace": "sd-gt-abcd1234-st-x"}}' ;;
      "$pls/pls-run") echo '{"type": "Microsoft.Network/privateLinkServices", "tags": {"k8s-azure-owner-service": "sd-gt-abcd1234-lb-x/shop"}, "properties": {"privateEndpointConnections": []}}' ;;
      "$pls/pls-connected") echo '{"type": "Microsoft.Network/privateLinkServices", "tags": {"k8s-azure-owner-service": "sd-gt-abcd1234-lb-x/shop"}, "properties": {"privateEndpointConnections": [{"name": "acme-shop-pe"}]}}' ;;
      "$FAKE_N/providers/Microsoft.Compute/disks/disk-run") echo '{"type": "Microsoft.Compute/disks", "tags": {"kubernetes.io-created-for-pvc-namespace": "sd-gt-abcd1234-st-x"}}' ;;
      "$FAKE_N/providers/Microsoft.Compute/snapshots/snap-run") echo '{"type": "Microsoft.Compute/snapshots", "tags": {"kubernetes.io-created-for-volumesnapshot-namespace": "sd-gt-abcd1234-st-x"}}' ;;
      "$FAKE_N/providers/Microsoft.Network/loadBalancers/kubernetes-internal") echo '{"type": "Microsoft.Network/loadBalancers", "tags": {"k8s-azure-service": "sd-gt-abcd1234-lb-x/shop"}}' ;;
      *) notfound ;;
    esac
    ;;
  "network lb show")
    [[ $(flag -n "$@") == kubernetes-internal ]] || notfound
    printf '{"frontendIPConfigurations": [{"name": "%s"}, {"name": "%s-snet"}, {"name": "%s"}, {"name": "%s"}],
      "loadBalancingRules": [{"name": "%s-TCP-80"}, {"name": "%s-TCP-80"}, {"name": "%s-TCP-80"}, {"name": "%s0-TCP-80"}],
      "probes": [{"name": "%s-TCP-80"}]}\n' "$FAKE_FE" "$FAKE_FE" "$FAKE_LIVE_FE" "$FAKE_OTHER_FE" "$FAKE_FE" "$FAKE_LIVE_FE" "$FAKE_OTHER_FE" "$FAKE_FE" "$FAKE_FE"
    ;;
  "network private-link-service list") echo "${FAKE_PLS:-[]}" ;;
  "network nsg rule")
    if [[ $4 == show ]]; then
      case $(flag -n "$@") in
        k8s-azure-lb_allow_IPv4_shared) echo '{"destinationAddressPrefixes": ["10.224.0.7", "10.224.0.20"]}' ;;
        k8s-azure-lb_allow_IPv4_only) echo '{"destinationAddressPrefix": "10.224.0.7", "destinationAddressPrefixes": []}' ;;
        k8s-azure-lb_allow_IPv4_two) echo '{"destinationAddressPrefixes": ["10.224.0.7", "10.224.0.9"]}' ;;
        k8s-azure-lb_allow_IPv4_live) echo '{"destinationAddressPrefixes": ["10.224.0.11", "10.224.0.20"]}' ;;
        k8s-azure-lb_allow_IPv4_clean) echo '{"destinationAddressPrefix": "10.224.0.20"}' ;;
        *) notfound ;;
      esac
    else
      echo "$*" >>"$FAKE_DELETES"
    fi
    ;;
  "resource delete "* | "network lb "*) echo "$*" >>"$FAKE_DELETES" ;;
  *) echo "unexpected az $*" >&2; exit 1 ;;
esac
FAKE
# kubectl lists the fixture's live Services, one of them with a uid the run also recorded, and fails when KUBECTL_FAIL is set
cat >"$tmp/bin/kubectl" <<'FAKE'
#!/usr/bin/env bash
[[ -n ${KUBECTL_FAIL:-} ]] && { echo "Unable to connect to the server" >&2; exit 1; }
[[ "$*" == *"get services -A -o json"* ]] || { echo "unexpected kubectl $*" >&2; exit 1; }
printf '{"items": [{"metadata": {"namespace": "default", "name": "web", "uid": "%s"}, "status": {"loadBalancer": {"ingress": [{"ip": "10.224.0.11"}]}}}]}\n' "$FAKE_LIVE_UID"
FAKE
chmod +x "$tmp/bin/az" "$tmp/bin/kubectl"
PATH=$tmp/bin:$PATH
export XDG_CACHE_HOME=$tmp/cache

# the fixture and run the guard acts for, in the made-up subscription
gt_run=abcd1234 gt_work=$tmp/work gt_az_sub=fixture-sub gt_az_rg=setdrift-fixtures-rg gt_az_cluster=setdrift-fixture gt_az_kubeconfig=$tmp/kubeconfig
node=MC_setdrift-fixtures-rg_setdrift-fixture_eastus
n=/subscriptions/$account/resourceGroups/$node
lb=$n/providers/Microsoft.Network/loadBalancers/kubernetes-internal
nsg=$n/providers/Microsoft.Network/networkSecurityGroups/aks-agentpool-nsg
ip=$n/providers/Microsoft.Network/publicIPAddresses
uid=5f6e7d8c-1111-4111-8111-00000000000b live_uid=6a6e7d8c-2222-4222-8222-00000000000c
# the names AKS gives the Services' frontends, a and the first 31 hex digits of the uid
fe=a5f6e7d8c11114111811100000000000 live_fe=a6a6e7d8c22224222822200000000000 other_fe=a7a6e7d8c33334333833300000000000
export FAKE_N=$n FAKE_NODE=$node FAKE_CLUSTER_ID=/subscriptions/$account/resourcegroups/setdrift-fixtures-rg/providers/Microsoft.ContainerService/managedClusters/setdrift-fixture
export FAKE_FE=$fe FAKE_LIVE_FE=$live_fe FAKE_OTHER_FE=$other_fe FAKE_LIVE_UID=$live_uid FAKE_DELETES=$log
# the run recorded its Service, the live one's uid, as a run can only record a uid it made, and the run's addresses
printf 'uid %s\nuid %s\nip 10.224.0.7\nip 10.224.0.9\nip 10.224.0.11\n' "$uid" "$live_uid" >"$gt_work/record-azure"
[[ $(guard_gt_lbname "$uid") == "$fe" ]] || { say "FAILED: guard_gt_lbname gave $(guard_gt_lbname "$uid"), want $fe"; fails=$((fails + 1)); }
guard_fn=guard_gt_delete

# the lock, first not held, then held by another process, then by this one
refused "anything, without the fixture's lock" address "$ip/ip-run"
mkdir -p "$(guard_gt_lock)"
echo 1 >"$(guard_gt_lock)/pid"
refused "anything, with the lock held by another process" address "$ip/ip-run"
echo $$ >"$(guard_gt_lock)/pid"

# the node resource group, read from the fixture
FAKE_AKS_ID=/subscriptions/$account/resourceGroups/setdrift-fixtures-rg/providers/Microsoft.ContainerService/managedClusters/platform refused "anything, when az aks show names another cluster" address "$ip/ip-run"
FAKE_NODE_RG=setdrift-fixtures-rg refused "anything, when the fixture's node group is its own group" address "$ip/ip-run"
FAKE_NODE_RG=setdrift-platform-rg refused "anything, when the fixture's node group isnt an MC_ group" address "$ip/ip-run"
FAKE_NODE_RG="" refused "anything, when the fixture names no node group" address "$ip/ip-run"
refused "a resource in a group whose name starts like the node group" address "/subscriptions/$account/resourceGroups/${node}2/providers/Microsoft.Network/publicIPAddresses/ip-run"
refused "a resource in the fixture's own group" address "/subscriptions/$account/resourceGroups/setdrift-fixtures-rg/providers/Microsoft.Network/publicIPAddresses/ip-run"
refused "the fixture itself" address "$FAKE_CLUSTER_ID"
refused "a resource in the e2e group" address "/subscriptions/$account/resourceGroups/$e2e_group/providers/Microsoft.Network/publicIPAddresses/ip-run"
refused "the node group's name in another subscription" address "/subscriptions/$other/resourceGroups/$node/providers/Microsoft.Network/publicIPAddresses/ip-run"
refused "the node group itself" address "$n"
refused "an id climbing out of the node group" address "$n/providers/../../setdrift-platform-rg/providers/Microsoft.Network/publicIPAddresses/ip-run"
refused "an unknown kind" load-balancer "$lb"

# ownership, read again at delete time
refused "an address shared with a Service outside the run" address "$ip/ip-shared"
refused "an address of another run whose id starts the same" address "$ip/ip-other-run"
refused "an address tagged with the run's bare prefix" address "$ip/ip-bare"
refused "an address with no Service tag" address "$ip/ip-untagged"
refused "a disk listed as an address" address "$ip/ip-a-disk"
refused "the load balancer itself, as a resource" address "$lb"
refused "a Private Link service with a connection" private-link-service "$n/providers/Microsoft.Network/privateLinkServices/pls-connected"
gt_run="" refused "anything, with no run id" address "$ip/ip-run"
gt_az_kubeconfig="" refused "anything, with no fixture kubeconfig" address "$ip/ip-run"

# load balancer parts
refused "a rule of a live Service, though the run recorded its uid" lb-rule "$lb|rule|$live_fe-TCP-80"
refused "a rule of a Service the run didnt record" lb-rule "$lb|rule|$other_fe-TCP-80"
refused "a rule whose name only starts with the run's frontend" lb-rule "$lb|rule|${fe}0-TCP-80"
refused "a probe given as a rule" lb-rule "$lb|probe|$fe-TCP-80"
refused "a part of a load balancer in another group" lb-rule "/subscriptions/$account/resourceGroups/setdrift-fixtures-rg/providers/Microsoft.Network/loadBalancers/kubernetes-internal|rule|$fe-TCP-80"
refused "the load balancer, as a part" lb-frontend "$lb"
FAKE_PLS='[{"loadBalancerFrontendIpConfigurations": [{"id": "'"$lb/frontendIPConfigurations/$fe"'"}]}]' refused "a frontend a Private Link service uses" lb-frontend "$lb|frontend-ip|$fe"
KUBECTL_FAIL=1 refused "a part, when the live Services cant be read" lb-rule "$lb|rule|$fe-TCP-80"

# security rules
refused "a security rule that isnt k8s-azure-lb_" nsg-rule "$nsg|rule|owner-rule"
refused "a security rule with a run address a live Service holds again" nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_live"
refused "a security rule of a group in another group" nsg-rule "/subscriptions/$account/resourceGroups/setdrift-fixtures-rg/providers/Microsoft.Network/networkSecurityGroups/aks-agentpool-nsg|rule|k8s-azure-lb_allow_IPv4_only"
mv "$gt_work/record-azure" "$gt_work/record-azure.kept"
refused "a security rule, when the run recorded no address" nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_only"
refused "a part, when the run recorded no uid" lb-rule "$lb|rule|$fe-TCP-80"
mv "$gt_work/record-azure.kept" "$gt_work/record-azure"

allowed "the run's address" 1 address "$ip/ip-run"
allowed "an address of two Services, both the run's" 1 address "$ip/ip-two"
allowed "the run's Private Link service, with no connection" 1 private-link-service "$n/providers/Microsoft.Network/privateLinkServices/pls-run"
allowed "the run's disk" 1 disk "$n/providers/Microsoft.Compute/disks/disk-run"
allowed "the run's snapshot" 1 snapshot "$n/providers/Microsoft.Compute/snapshots/snap-run"
allowed "a resource of the run that's already gone, deleting nothing" 0 address "$ip/ip-gone"
allowed "the run's rule" 1 lb-rule "$lb|rule|$fe-TCP-80"
allowed "the run's probe" 1 lb-probe "$lb|probe|$fe-TCP-80"
allowed "the run's frontend, no Private Link service using it" 1 lb-frontend "$lb|frontend-ip|$fe"
allowed "the run's frontend in a subnet" 1 lb-frontend "$lb|frontend-ip|$fe-snet"
allowed "a rule of the run that's already gone, deleting nothing" 0 lb-rule "$lb|rule|$fe-TCP-81"
allowed "a security rule whose only destination was the run's" 1 nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_only"
allowed "a security rule whose destinations were all the run's" 1 nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_two"
allowed "a security rule shared with another Service, losing only the run's address" 1 nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_shared"
allowed "a security rule with none of the run's addresses left, changing nothing" 0 nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_clean"

# checking what the deletes were, never a load balancer, and the shared rule kept its other destination
if grep -qE 'network lb delete|resource delete .*/loadBalancers/[^ /]* ' "$log"; then
  say "FAILED: a load balancer was deleted"
  fails=$((fails + 1))
fi
if ! grep -q 'nsg rule update .*-n k8s-azure-lb_allow_IPv4_shared --destination-address-prefixes 10.224.0.20 ' "$log" || grep -q 'nsg rule delete .*_shared' "$log"; then
  say "FAILED: the shared security rule wasnt left with only its other destination"
  fails=$((fails + 1))
else
  say "ok: the shared security rule kept 10.224.0.20 and lost the run's 10.224.0.7"
fi
# checking the run's folder logged every delete and every refusal that knew the folder
if [[ $(grep -c ' DELETED ' "$gt_work/azure-guard.log") != 11 || $(grep -c ' UPDATED ' "$gt_work/azure-guard.log") != 1 || $(grep -c ' REFUSED ' "$gt_work/azure-guard.log") != 36 ]]; then
  say "FAILED: the run's guard log has $(grep -c ' DELETED ' "$gt_work/azure-guard.log") deletes, $(grep -c ' UPDATED ' "$gt_work/azure-guard.log") updates and $(grep -c ' REFUSED ' "$gt_work/azure-guard.log") refusals"
  fails=$((fails + 1))
else
  say "ok: the run's guard log holds every delete, update and refusal"
fi

say "deletes the stand-in az logged, none of them made:"
sed 's/^/    az /' "$log" >&2
[[ $fails == 0 ]] || { say "$fails cases failed"; exit 1; }
say "all cases passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
