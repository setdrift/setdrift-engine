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
# the fixture cluster, its group and the node resource group read from it, as a fixture run sets them
fixture_name=setdrift-fixture
fixture_rg=setdrift-fixtures-rg
fixture_node_rg=MC_setdrift-fixtures-rg_setdrift-fixture_eastus
fixture_uids="0f1e2d3c4b5a69788796a5b4c3d2e1f0"
# AKS names the parts of a Service's load balancer a and the first 31 of its uid's hex
lbn=a${fixture_uids:0:31}
fx=/subscriptions/$account/resourceGroups/$fixture_node_rg/providers
# the names of the run's volumes, a disk named for one is the run's whatever its tags
fixture_disks="pvc-named"
nsg=$fx/Microsoft.Network/networkSecurityGroups/aks-agentpool-nsg
fxc=/subscriptions/$account/resourceGroups/$fixture_rg/providers/Microsoft.ContainerService/managedClusters/$fixture_name
fxp=sd-e2e-$run-
log=$(mktemp)
# the start inventory of the fixture's node resource group, what was there before the run, in lower case ids as fx_azure_inventory writes them
# it holds items that look like the run's, an address tagged for a Service of the run, a disk of a claim of the run that has changed since,
# a load balancer rule and a security rule named for a uid of the run, which the guard must leave as it found them
fixture_start=$(mktemp)
lfx=$(lower "$fx")
{
  echo "{\"key\": \"resource|$lfx/microsoft.network/publicipaddresses/ip-left\", \"props\": {}}"
  echo "{\"key\": \"resource|$lfx/microsoft.compute/disks/pvc-changed\", \"props\": {\"tags\": {}}}"
  echo "{\"key\": \"rule|$lfx/microsoft.network/loadbalancers/kubernetes|$lbn-TCP-8080\", \"props\": {}}"
  echo "{\"key\": \"nsg-rule|$(lower "$nsg")|$lbn-TCP-8080-Internet\", \"props\": {}}"
} >"$fixture_start"
# cleanup deletes the delete log and the start inventory however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -f "$log" "$fixture_start"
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
    # the fixture's node resource group answers its tags as json, as a fixture run reads them
    if [[ $* == *"--query tags -o json"* ]]; then
      case $id in
      "$fx/Microsoft.Network/publicIPAddresses/ip-run") echo "{\"k8s-azure-service\": \"${fxp}apps/web\"}" ;;
      "$fx/Microsoft.Network/publicIPAddresses/ip-shared") echo "{\"k8s-azure-service\": \"${fxp}apps/web,shop/front\"}" ;;
      "$fx/Microsoft.Network/publicIPAddresses/ip-shop") echo '{"k8s-azure-service": "shop/front"}' ;;
      "$fx/Microsoft.Network/publicIPAddresses/ip-other-run") echo '{"k8s-azure-service": "sd-e2e-0000other-apps/web"}' ;;
      "$fx/Microsoft.Network/publicIPAddresses/egress") echo '{}' ;;
      "$fx/Microsoft.Compute/disks/pvc-run") echo "{\"kubernetes.io-created-for-pvc-namespace\": \"${fxp}apps\"}" ;;
      "$fx/Microsoft.Compute/disks/pvc-shop") echo '{"kubernetes.io-created-for-pvc-namespace": "shop"}' ;;
      "$fx/Microsoft.Compute/virtualMachineScaleSets/nodes") echo "{\"k8s-azure-service\": \"${fxp}apps/web\"}" ;;
      "$fx/Microsoft.Network/publicIPAddresses/ip-left") echo "{\"k8s-azure-service\": \"${fxp}apps/web\"}" ;;
      "$fx/Microsoft.Compute/disks/pvc-changed") echo "{\"kubernetes.io-created-for-pvc-namespace\": \"${fxp}apps\"}" ;;
      "$fx/Microsoft.Compute/disks/pvc-named" | "$fx/Microsoft.Compute/disks/pvc-untied") echo '{}' ;;
      *) echo "ERROR: (ResourceNotFound) The Resource was not found." >&2; return 3 ;;
      esac
      return 0
    fi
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
  "resource delete" | "group delete" | "role assignment" | "network lb" | "network nsg") echo "$*" >>"$log" ;;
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

# a fixture run: only what AKS made in the fixture's node resource group for this run alone, never the fixture itself
refused "the fixture cluster" resource "$fxc"
refused "the fixture cluster, as a fixture resource" fixture-resource "$fxc"
refused "the fixture's group" node-group "$fixture_rg"
refused "the fixture's node resource group" node-group "$fixture_node_rg"
refused "the fixture's node resource group, as a resource" resource "/subscriptions/$account/resourceGroups/$fixture_node_rg"
refused "a public IP serving a Service of the fixture" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-shop"
refused "a public IP shared by this run and the fixture" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-shared"
refused "a public IP of another run" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-other-run"
refused "a public IP with no Service tag, like the egress" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/egress"
refused "a disk of the fixture's own claim" fixture-resource "$fx/Microsoft.Compute/disks/pvc-shop"
refused "a node scale set, even tagged for this run" fixture-resource "$fx/Microsoft.Compute/virtualMachineScaleSets/nodes"
refused "a resource of this run's tags in another group" fixture-resource "/subscriptions/$account/resourceGroups/setdrift-platform-rg/providers/Microsoft.Compute/disks/pvc-run"
refused "an id climbing out of the node resource group" fixture-resource "$fx/../../setdrift-platform-rg/providers/Microsoft.Compute/disks/pvc-run"
refused "a load balancer rule of another Service" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|rule|a11112222333344445555666677778888-TCP-80"
refused "a load balancer rule in another group" fixture-lb-part "/subscriptions/$account/resourceGroups/setdrift-platform-rg/providers/Microsoft.Network/loadBalancers/kubernetes|rule|$lbn-TCP-80"
refused "a load balancer part that isnt a rule, frontend or probe" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|backend-pool|$lbn"
refused "a load balancer rule named with the uid's full 32 hex, not the run's" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|rule|a${fixture_uids}-TCP-80"
refused "a load balancer rule whose name only starts with the run's" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|rule|${lbn}0-TCP-80"
fixture_node_rg="" refused "anything in the node resource group when it isnt known" fixture-resource "$fx/Microsoft.Compute/disks/pvc-run"
allowed "this run's public IP in the fixture's node resource group" 1 fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
allowed "this run's claim disk in the fixture's node resource group" 1 fixture-resource "$fx/Microsoft.Compute/disks/pvc-run"
allowed "this run's load balancer rule" 1 fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes-internal|rule|$lbn-TCP-80"
allowed "this run's load balancer frontend" 1 fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|frontend-ip|$lbn"
allowed "a fixture resource already gone" 0 fixture-resource "$fx/Microsoft.Compute/disks/gone"

# the fixture's node resource group is left as the run found it: only what is new since the start inventory and tied to the run is deleted
# a pre-existing item that looks like a leftover of the run
refused "an address there before the run, though tagged for a Service of the run" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-left"
refused "a load balancer rule there before the run, though named for a uid of the run" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|rule|$lbn-TCP-8080"
refused "a security rule there before the run, though named for a uid of the run" fixture-nsg-rule "$nsg|$lbn-TCP-8080-Internet"
# a pre-existing item that changed during the run
refused "a disk there before the run that has changed since, now tagged for a claim of the run" fixture-resource "$fx/Microsoft.Compute/disks/pvc-changed"
# a new item tied to the run
allowed "a new security rule named for a uid of the run" 1 fixture-nsg-rule "$nsg|$lbn-TCP-80-Internet"
allowed "a new disk named for a volume the run recorded, with no tags" 1 fixture-resource "$fx/Microsoft.Compute/disks/pvc-named"
allowed "a new load balancer probe of the run" 1 fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|probe|$lbn-TCP-80"
# a new item not tied to the run
refused "a new disk with no tags and no volume of the run named for it" fixture-resource "$fx/Microsoft.Compute/disks/pvc-untied"
refused "a new security rule AKS shares between Services" fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_0123abcd"
refused "a new security rule named with the uid's full 32 hex" fixture-nsg-rule "$nsg|a${fixture_uids}-TCP-80-Internet"
refused "a security rule of a group outside the node resource group" fixture-nsg-rule "/subscriptions/$account/resourceGroups/setdrift-platform-rg/providers/Microsoft.Network/networkSecurityGroups/nsg|$lbn-TCP-80-Internet"
refused "a security rule given as a path under the group" fixture-nsg-rule "$nsg/securityRules/x|$lbn-TCP-80-Internet"
# without a start inventory, or one that cant be read, nothing there is new
fixture_start="" refused "this run's address with no start inventory" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
fixture_start=/nonexistent/start.jsonl refused "this run's load balancer rule with the start inventory missing" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|rule|$lbn-TCP-80"
bad=$(mktemp)
echo "not json" >"$bad"
fixture_start=$bad refused "this run's address with a start inventory that cant be read" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
rm -f "$bad"

# az aks on the fixture: reads only
aks_op() {
  local what=$1 want=$2
  shift 2
  if (guard_aks_op "$@") 2>/dev/null; then got=allowed; else got=refused; fi
  if [[ $got == "$want" ]]; then say "ok: $want $what"; else say "FAILED: $what was $got"; fails=$((fails + 1)); fi
}
for verb in stop start delete scale update upgrade nodepool-delete; do
  aks_op "az aks $verb on the fixture" refused "$verb" "$fixture_name" "$fixture_rg"
done
aks_op "az aks stop on the fixture, named in other case" refused stop SetDrift-Fixture SETDRIFT-FIXTURES-RG
aks_op "az aks show on the fixture" allowed show "$fixture_name" "$fixture_rg"
aks_op "az aks get-credentials on the fixture" allowed get-credentials "$fixture_name" "$fixture_rg"
aks_op "az aks stop on a test cluster" allowed stop setdrift-test-std setdrift-testclusters-rg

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
