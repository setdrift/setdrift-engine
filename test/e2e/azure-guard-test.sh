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
# the fixture cluster, its group and the node resource group read from it, as a fixture run sets them
fixture_name=setdrift-fixture
fixture_rg=setdrift-fixtures-rg
fixture_node_rg=MC_setdrift-fixtures-rg_setdrift-fixture_eastus
fxnode=$fixture_node_rg
fixture_uids="0f1e2d3c4b5a69788796a5b4c3d2e1f0"
# AKS names the parts of a Service's load balancer a and the first 31 of its uid's hex
lbn=a${fixture_uids:0:31}
fx=/subscriptions/$account/resourceGroups/$fixture_node_rg/providers
# the names of the run's volumes, a disk named for one is the run's whatever its tags
fixture_disks="pvc-named"
# the addresses of the run's load balancer Services, 10.224.0.11 held again by a live one, and the context the guard reads the fixture's live Services through
fixture_ips="10.224.0.7 10.224.0.9 10.224.0.11"
e2e_ctx=setdrift-fixture
nsg=$fx/Microsoft.Network/networkSecurityGroups/aks-agentpool-nsg
fxc=/subscriptions/$account/resourceGroups/$fixture_rg/providers/Microsoft.ContainerService/managedClusters/$fixture_name
# the fixture's id as az aks show gives it, and its node group's managedBy, the same id in Azure's other casing, so the guard compares without case
fxid=/subscriptions/$account/resourcegroups/$fixture_rg/providers/Microsoft.ContainerService/managedClusters/$fixture_name
fxby=/subscriptions/$account/resourceGroups/$fixture_rg/providers/microsoft.containerservice/managedClusters/$fixture_name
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
  echo "{\"key\": \"nsg-rule|$(lower "$nsg")|k8s-azure-lb_allow_IPv4_before\", \"props\": {}}"
  # shared rules AKS made before the run, which the run's Services joined, one holding 10.224.0.9 already then
  echo "{\"key\": \"nsg-rule|$(lower "$nsg")|k8s-azure-lb_allow_IPv4_joined\", \"props\": {\"destinations\": [\"10.224.0.20\", \"10.224.0.9\"]}}"
  echo "{\"key\": \"nsg-rule|$(lower "$nsg")|k8s-azure-lb_allow_IPv4_joinedlive\", \"props\": {\"destinations\": [\"10.224.0.20\"]}}"
} >"$fixture_start"
tmp=$(mktemp -d)
# cleanup deletes the delete log, the start inventory and the ground-truth tests' folder however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -f "$log" "$log.deadlines" "$fixture_start"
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
  "aks show")
    # the fixture's id and node resource group, FX_AKS_ID and FX_NODE_RG to answer others, FX_AKS_FAIL to fail the read
    [[ $* == *"--resource-group $fixture_rg --name $fixture_name --query {id: id, nodeResourceGroup: nodeResourceGroup} -o json"* ]] || { echo "unexpected az $*" >&2; return 1; }
    [[ -n ${FX_AKS_FAIL:-} ]] && { echo "ERROR: (AuthorizationFailed) The client cant read the cluster." >&2; return 3; }
    printf '{"id": "%s", "nodeResourceGroup": "%s"}\n' "${FX_AKS_ID-$fxid}" "${FX_NODE_RG-$fxnode}"
    ;;
  "group show")
    # the managedBy of each node resource group the table knows, by name, the fixture's as json, by default the fixture in Azure's other casing
    case $6 in
    "$fxnode" | setdrift-fixture-nodes-rg)
      [[ $* == *"--query {managedBy: managedBy} -o json"* ]] || { echo "unexpected az $*" >&2; return 1; }
      [[ -n ${FX_GROUP_FAIL:-} ]] && { echo "ERROR: (AuthorizationFailed) The client cant read the group." >&2; return 3; }
      jq -cn --arg m "${FX_MANAGED_BY-$fxby}" '{managedBy: (if $m == "" then null else $m end)}' ;;
    "setdrift-e2e-node-$run") echo "${NODE_MANAGED_BY-$mc/$name}" ;;
    *) echo "ERROR: (ResourceGroupNotFound) Resource group could not be found." >&2; return 3 ;;
    esac
    ;;
  "rest --method")
    # a security rule read and changed through ARM, by its name at the end of the url, a GET answers its destinations and etag,
    # a PUT or DELETE is logged only when its If-Match is the etag the GET gave, the rule raced changes in between, as ARM's precondition fails
    local url n etag
    url=$(printf '%s\n' "$@" | sed -n '/^--url$/{n;p;}')
    n=${url%%\?*}
    n=${n##*/}
    etag="W/\"$n-1\""
    # a load balancer read and written whole through ARM, a GET answers its parts and etag, a PUT is logged only with If-Match on that etag,
    # kubernetes-raced changed since it was read, as when cloud-provider-azure wrote it in between
    if [[ $url == */loadBalancers/* ]]; then
      if [[ $3 == get ]]; then
        jq -cn --arg e "$etag" --arg n "$n" --arg u "$lbn" '{name: $n, etag: $e, properties: {provisioningState: "Succeeded",
          frontendIPConfigurations: [{name: "kubernetes"}, {name: $u}], backendAddressPools: [{name: "kubernetes"}],
          loadBalancingRules: [{name: "\($u)-TCP-80"}, {name: "ashop-TCP-80"}], probes: [{name: "\($u)-TCP-80"}, {name: "ashop-TCP-80"}]}}'
        return 0
      fi
      [[ $n == kubernetes-raced ]] && etag="W/\"$n-2\""
      [[ $(jq -r '.["If-Match"] // ""' <<<"$(printf '%s\n' "$@" | sed -n '/^--headers$/{n;p;}')") == "$etag" ]] ||
        { echo "ERROR: (PreconditionFailed) The etag doesnt match the resource." >&2; return 3; }
      echo "$*" >>"$log"
      return 0
    fi
    if [[ $3 == get ]]; then
      case $n in
      k8s-azure-lb_allow_IPv4_only) d='"destinationAddressPrefix": "10.224.0.7", "destinationAddressPrefixes": []' ;;
      k8s-azure-lb_allow_IPv4_shared | k8s-azure-lb_allow_IPv4_raced) d='"destinationAddressPrefixes": ["10.224.0.9", "10.224.0.20"]' ;;
      k8s-azure-lb_allow_IPv4_clean) d='"destinationAddressPrefix": "10.224.0.20"' ;;
      k8s-azure-lb_allow_IPv4_single) d='"destinationAddressPrefix": "10.224.0.9", "destinationAddressPrefixes": ["10.224.0.20"]' ;;
      k8s-azure-lb_allow_IPv4_live) d='"destinationAddressPrefixes": ["10.224.0.7", "10.224.0.11"]' ;;
      k8s-azure-lb_allow_IPv4_before) d='"destinationAddressPrefixes": ["10.224.0.7"]' ;;
      k8s-azure-lb_allow_IPv4_joined) d='"destinationAddressPrefixes": ["10.224.0.20", "10.224.0.9", "10.224.0.7"]' ;;
      k8s-azure-lb_allow_IPv4_joinedlive) d='"destinationAddressPrefixes": ["10.224.0.20", "10.224.0.11"]' ;;
      *) echo "ERROR: (NotFound) The security rule was not found." >&2; return 3 ;;
      esac
      echo "{\"name\": \"$n\", \"etag\": $(jq -cn --arg e "$etag" '$e'), \"properties\": {\"provisioningState\": \"Succeeded\", \"priority\": 500, \"protocol\": \"Tcp\", $d}}"
      return 0
    fi
    [[ $n == k8s-azure-lb_allow_IPv4_raced ]] && etag="W/\"$n-2\""
    [[ $(jq -r '.["If-Match"] // ""' <<<"$(printf '%s\n' "$@" | sed -n '/^--headers$/{n;p;}')") == "$etag" ]] ||
      { echo "ERROR: (PreconditionFailed) The etag doesnt match the resource." >&2; return 3; }
    echo "$*" >>"$log"
    ;;
  "network private-link-service")
    # the Private Link services of the group, one using a frontend in FAKE_PLS
    echo "${FAKE_PLS:-[]}"
    ;;
  "resource delete" | "group delete" | "role assignment") echo "$*" >>"$log"; echo "${E2E_CLI_DEADLINE:-none} $1 $2" >>"$log.deadlines" ;;
  *) echo "unexpected az $*" >&2; return 1 ;;
  esac
}

# kubectl stands in for the fixture's live Services, read through its context only, one of them holding 10.224.0.11 again
# shellcheck disable=SC2329 # the guard calls it, until the ground-truth cases put a fake kubectl on PATH instead
kubectl() {
  [[ "$*" == "--context setdrift-fixture "*"get services -A -o json" ]] || { echo "unexpected kubectl $*" >&2; return 1; }
  [[ -n ${KUBECTL_FAIL:-} ]] && { echo "Unable to connect to the server" >&2; return 1; }
  echo '{"items": [{"metadata": {"namespace": "shop", "name": "front", "uid": "'"${LIVE_UID:-11112222-3333-4444-5555-666677778888}"'"}, "status": {"loadBalancer": {"ingress": [{"ip": "10.224.0.11"}]}}}]}'
}

fails=0
# guard_fn is the guard the cases call, guard_delete first, then guard_gt_delete
guard_fn=guard_delete
# refused takes a description and a guard call, and checks the guard refused it, saying REFUSED, and deleted nothing, so a guard that fails any other way never passes
refused() {
  local what=$1 before err
  shift
  before=$(wc -l <"$log")
  if err=$( ("$guard_fn" "$@") 2>&1 >/dev/null); then
    say "FAILED: $what was allowed"
    fails=$((fails + 1))
  elif ! grep -q "REFUSED: " <<<"$err"; then
    say "FAILED: $what failed without the guard refusing it: $(head -1 <<<"$err")"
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
refused "a load balancer part given as a path under the load balancer" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes/frontendIPConfigurations/x|rule|$lbn-TCP-80"
refused "a load balancer part given as a path climbing back to one" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/x/y/Microsoft.Network/loadBalancers/kubernetes|rule|$lbn-TCP-80"
fixture_node_rg="" refused "anything in the node resource group when it isnt known" fixture-resource "$fx/Microsoft.Compute/disks/pvc-run"
# the node resource group, proven again from the fixture before each delete there, by what manages it and never by its name
fxplatform=/subscriptions/$account/resourceGroups/setdrift-platform-rg/providers/Microsoft.ContainerService/managedClusters/platform
fxcustom=/subscriptions/$account/resourceGroups/setdrift-fixture-nodes-rg/providers
FX_AKS_ID=$fxplatform refused "anything in the node group, when az aks show names another cluster" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
FX_NODE_RG=$fixture_rg fixture_node_rg=$fixture_rg refused "anything, when the fixture's node group is its own group" \
  fixture-resource "/subscriptions/$account/resourceGroups/$fixture_rg/providers/Microsoft.Network/publicIPAddresses/ip-run"
FX_NODE_RG=setdrift-fixture-nodes-rg fixture_node_rg=setdrift-fixture-nodes-rg FX_MANAGED_BY=$fxplatform \
  refused "a resource in a node group of the fixture's name, managed by another cluster" fixture-resource "$fxcustom/Microsoft.Network/publicIPAddresses/ip-run"
FX_NODE_RG=setdrift-fixture-nodes-rg fixture_node_rg=setdrift-fixture-nodes-rg FX_MANAGED_BY="" \
  refused "a resource in a node group of the fixture's name, managed by nothing" fixture-resource "$fxcustom/Microsoft.Network/publicIPAddresses/ip-run"
FX_MANAGED_BY=$fxby/agentPools/nodes refused "anything, when the node group's managedBy only starts with the fixture's id" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
FX_MANAGED_BY=$fxby/ refused "anything, when the node group's managedBy is the fixture's id with a trailing slash" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
FX_GROUP_FAIL=1 refused "anything, when what manages the node group cant be read" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
FX_AKS_FAIL=1 refused "anything, when the fixture cant be read" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
FX_NODE_RG=$e2e_group fixture_node_rg=$e2e_group refused "anything, when the fixture's node group is the e2e group, though it says the fixture manages it" \
  fixture-resource "$g/providers/Microsoft.Network/publicIPAddresses/ip-run"
FX_NODE_RG="" refused "anything, when the fixture names no node group" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
fixture_node_rg=setdrift-fixture-nodes-rg refused "a node group the fixture doesnt name, though the fixture's own one is proven" fixture-resource "$fxcustom/Microsoft.Network/publicIPAddresses/ip-run"
FX_AKS_ID=/subscriptions/$other/resourcegroups/$fixture_rg/providers/Microsoft.ContainerService/managedClusters/$fixture_name FX_MANAGED_BY=/subscriptions/$other/resourcegroups/$fixture_rg/providers/Microsoft.ContainerService/managedClusters/$fixture_name \
  refused "anything, when az aks show answers with the fixture of another subscription" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
FX_MANAGED_BY=$fxplatform refused "this run's load balancer rule, when the node group is managed by another cluster" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes-internal|rule|$lbn-TCP-80"
FX_MANAGED_BY=$fxplatform refused "this run's security rule, when the node group is managed by another cluster" fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_only"
FX_NODE_RG=setdrift-fixture-nodes-rg fixture_node_rg=setdrift-fixture-nodes-rg \
  allowed "this run's load balancer frontend in a node group named by OpenTofu that AKS manages for the fixture" 1 fixture-lb-part "$fxcustom/Microsoft.Network/loadBalancers/kubernetes|frontend-ip|$lbn"
allowed "this run's public IP in the fixture's node resource group" 1 fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run"
allowed "this run's claim disk in the fixture's node resource group" 1 fixture-resource "$fx/Microsoft.Compute/disks/pvc-run"
allowed "this run's load balancer rule" 1 fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes-internal|rule|$lbn-TCP-80"
allowed "this run's load balancer frontend" 1 fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|frontend-ip|$lbn"
# a load balancer is written back whole, so only with If-Match on the etag it was read with, and with only the run's part taken out
if grep -q "rest --method put --url https://management.azure.com/subscriptions/$account/resourceGroups/$fixture_node_rg/providers/Microsoft.Network/loadBalancers/kubernetes-internal?api-version=[0-9-]* --headers {\"If-Match\":\"W/\\\\\"kubernetes-internal-1\\\\\"\"} --body " "$log" &&
  grep 'loadBalancers/kubernetes-internal?' "$log" | sed -n 's/.* --body \(.*\) --output none$/\1/p' |
    jq -e --arg u "$lbn" '.properties.loadBalancingRules == [{name: "ashop-TCP-80"}] and .properties.probes == [{name: "\($u)-TCP-80"}, {name: "ashop-TCP-80"}]
      and .properties.frontendIPConfigurations == [{name: "kubernetes"}, {name: $u}] and .properties.backendAddressPools == [{name: "kubernetes"}] and (has("etag") | not)' >/dev/null; then
  say "ok: the load balancer went back with only the run's rule taken out, If-Match on the etag it was read with"
else
  say "FAILED: the load balancer wasnt written back with If-Match and only the run's rule taken out"
  fails=$((fails + 1))
fi
refused "this run's load balancer rule, when the load balancer changed since it was read, its etag no longer matching" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes-raced|rule|$lbn-TCP-80"
allowed "this run's load balancer rule already gone, changing nothing" 0 fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|rule|$lbn-TCP-81"
LIVE_UID=0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0 refused "a load balancer rule of the run whose Service is live again" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|rule|$lbn-TCP-80"
FAKE_PLS="[{\"loadBalancerFrontendIpConfigurations\": [{\"id\": \"$fx/Microsoft.Network/loadBalancers/kubernetes/frontendIPConfigurations/$lbn\"}]}]" \
  refused "a load balancer frontend of the run a Private Link service uses" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|frontend-ip|$lbn"
refused "a path under this run's public IP" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-run/x"
refused "a path under this run's disk, as a disk" fixture-resource "$fx/Microsoft.Compute/disks/pvc-run/snapshots/x"
allowed "a fixture resource already gone" 0 fixture-resource "$fx/Microsoft.Compute/disks/gone"

# the fixture's node resource group is left as the run found it: only what is new since the start inventory and tied to the run is deleted
# a pre-existing item that looks like a leftover of the run
refused "an address there before the run, though tagged for a Service of the run" fixture-resource "$fx/Microsoft.Network/publicIPAddresses/ip-left"
refused "a load balancer rule there before the run, though named for a uid of the run" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|rule|$lbn-TCP-8080"
refused "a shared security rule there before the run, though it holds an address of the run" fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_before"
# a pre-existing item that changed during the run
refused "a disk there before the run that has changed since, now tagged for a claim of the run" fixture-resource "$fx/Microsoft.Compute/disks/pvc-changed"
# a new item tied to the run
# a new security rule loses only the run's addresses, and goes only when none other is left
allowed "a new security rule whose only destination was the run's" 1 fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_only"
allowed "a new security rule shared with another Service, losing only the run's address" 1 fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_shared"
allowed "a new security rule with none of the run's addresses, changing nothing" 0 fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_clean"
allowed "a new security rule already gone, changing nothing" 0 fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_gone"
if grep -q 'rest --method put .*securityRules/k8s-azure-lb_allow_IPv4_shared?.*"destinationAddressPrefixes":\["10.224.0.20"\]' "$log" && ! grep -q 'method delete .*_shared?' "$log" &&
  grep -q "rest --method delete --url https://management.azure.com/subscriptions/$account/resourceGroups/$fixture_node_rg/providers/Microsoft.Network/networkSecurityGroups/aks-agentpool-nsg/securityRules/k8s-azure-lb_allow_IPv4_only?" "$log"; then
  say "ok: the shared security rule kept 10.224.0.20 and lost the run's 10.224.0.9, the run's own rule went"
else
  say "FAILED: the fixture's security rules werent left with only their other destinations"
  fails=$((fails + 1))
fi
refused "a new security rule with a run address a live Service holds again" fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_live"
# a shared rule there before the run loses only the run's addresses it didnt hold then, and keeps the live-Service refusal
allowed "a shared security rule there before the run, losing only the run's address it gained" 1 fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_joined"
if grep -q 'rest --method put .*securityRules/k8s-azure-lb_allow_IPv4_joined?.*"destinationAddressPrefixes":\["10.224.0.20","10.224.0.9"\]' "$log" && ! grep -q 'method delete .*_joined?' "$log"; then
  say "ok: the shared rule there before kept 10.224.0.9, which it held at the start, and 10.224.0.20, and lost the run's 10.224.0.7"
else
  say "FAILED: the shared rule there before wasnt put back to its start destinations"
  fails=$((fails + 1))
fi
refused "a shared security rule there before the run, gaining an address a live Service holds" fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_joinedlive"
# every change to a security rule or load balancer names the etag it read, so one that changed since is refused, not overwritten
changes=$(grep 'rest --method \(put\|delete\)' "$log" || true)
if grep -q 'loadBalancers/' <<<"$changes" && grep -q 'securityRules/' <<<"$changes" && ! grep -vq -- '--headers {"If-Match":"W/\\"' <<<"$changes" &&
  ! grep -q '^network lb' "$log"; then
  say "ok: every security rule and load balancer change names the etag it read in If-Match"
else
  say "FAILED: a security rule change didnt name the etag it read"
  fails=$((fails + 1))
fi
refused "a new security rule that changed since it was read, its etag no longer matching" fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_raced"
# a rule that names one destination in destinationAddressPrefix and others in destinationAddressPrefixes loses the run's from the first too
allowed "a new security rule with the run's address in its single destination, losing it" 1 fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_single"
if grep 'securityRules/k8s-azure-lb_allow_IPv4_single?' "$log" | sed -n 's/.* --body \(.*\) --output none$/\1/p' |
  jq -e '.properties.destinationAddressPrefixes == ["10.224.0.20"] and (.properties | has("destinationAddressPrefix") | not)' >/dev/null; then
  say "ok: the rule went back with only 10.224.0.20, the run's 10.224.0.9 gone from its single destination too"
else
  say "FAILED: the rule kept the run's address in destinationAddressPrefix"
  fails=$((fails + 1))
fi
KUBECTL_FAIL=1 refused "a new security rule, when the live Services cant be read" fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_only"
fixture_ips="" refused "a new security rule, when the run recorded no address" fixture-nsg-rule "$nsg|k8s-azure-lb_allow_IPv4_only"
refused "a new security rule that isnt k8s-azure-lb_, though named for a uid of the run" fixture-nsg-rule "$nsg|$lbn-TCP-80-Internet"
allowed "a new disk named for a volume the run recorded, with no tags" 1 fixture-resource "$fx/Microsoft.Compute/disks/pvc-named"
allowed "a new load balancer probe of the run" 1 fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes|probe|$lbn-TCP-80"
# a new item not tied to the run
refused "a new disk with no tags and no volume of the run named for it" fixture-resource "$fx/Microsoft.Compute/disks/pvc-untied"
refused "a new security rule named with the uid's full 32 hex" fixture-nsg-rule "$nsg|a${fixture_uids}-TCP-80-Internet"
refused "a security rule of a group outside the node resource group" fixture-nsg-rule "/subscriptions/$account/resourceGroups/setdrift-platform-rg/providers/Microsoft.Network/networkSecurityGroups/nsg|k8s-azure-lb_allow_IPv4_only"
refused "a security rule given as a path under the group" fixture-nsg-rule "$nsg/securityRules/x|k8s-azure-lb_allow_IPv4_only"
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

# a resource or group delete, which can take minutes, gets a deadline of 30 minutes, so a hung one never holds the cleanup
if grep -qx "1800 resource delete" "$log.deadlines" && grep -qx "1800 group delete" "$log.deadlines" && ! grep -qE "^none (resource|group) delete" "$log.deadlines"; then
  say "ok: every resource and group delete has a deadline of 1800s"
else
  say "FAILED: a resource or group delete has no deadline of 1800s"; fails=$((fails + 1))
fi

# the ground-truth sweep's guard, guard_gt_delete, on the fixture setdrift-fixture, every az and kubectl a script on PATH that answers from the tables below
unset -f az kubectl
mkdir -p "$tmp/bin" "$tmp/work" "$tmp/cache"
# az answers the fixture's show, the resources, load balancer, Private Link services and security rules below, and logs each delete or update instead of making it
cat >"$tmp/bin/az" <<'FAKE'
#!/usr/bin/env bash
# flag takes a flag and the arguments, and prints the value that follows the flag
flag() { local f=$1; shift; while (($#)); do [[ $1 == "$f" ]] && { echo "$2"; return; }; shift; done; }
notfound() { echo "ERROR: (ResourceNotFound) The Resource was not found." >&2; exit 3; }
case "$1 $2 $3" in
  "aks show "*)
    # the API server names, fqdn and privateFqdn, in tsv, or the cluster's id and node resource group
    if [[ $* == *fqdn* ]]; then printf '%s\t%s\n' "${FAKE_FQDN-setdrift-fixture-dns-1a2b3c4d.hcp.eastus.azmk8s.io}" None
    else printf '{"id": "%s", "nodeResourceGroup": "%s"}\n' "${FAKE_AKS_ID-$FAKE_CLUSTER_ID}" "${FAKE_NODE_RG-$FAKE_NODE}"; fi ;;
  "group show --subscription")
    # what manages a node resource group, FAKE_MANAGED_BY, by default the fixture in other case, as Azure gives it, or a failed read with FAKE_GROUP_FAIL
    [[ -n ${FAKE_GROUP_FAIL:-} ]] && { echo "ERROR: (AuthorizationFailed) The client cant read the group." >&2; exit 3; }
    [[ $* == *"--query {managedBy: managedBy} -o json"* ]] || { echo "unexpected az $*" >&2; exit 1; }
    m=${FAKE_MANAGED_BY-$FAKE_MANAGER}
    if [[ -n $m ]]; then printf '{"managedBy": "%s"}\n' "$m"; else echo '{"managedBy": null}'; fi ;;
  "resource show "*)
    id=$(flag --ids "$@")
    ip=$FAKE_N/providers/Microsoft.Network/publicIPAddresses pls=$FAKE_N/providers/Microsoft.Network/privateLinkServices
    case $id in
      "$ip/ip-left") echo '{"type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": "sd-gt-abcd1234-lb-x/shop"}}' ;;
      "$FAKE_N/providers/Microsoft.Compute/disks/disk-changed") echo '{"type": "Microsoft.Compute/disks", "tags": {"kubernetes.io-created-for-pvc-namespace": "sd-gt-abcd1234-st-x"}}' ;;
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
  "network private-link-service list") echo "${FAKE_PLS:-[]}" ;;
  "rest --method get" | "rest --method put" | "rest --method delete")
    # the load balancer kubernetes-internal through ARM, read and written whole, a PUT logged only when its If-Match is the etag the GET gave,
    # FAKE_LB_RACED when cloud-provider-azure wrote it in between
    if [[ $(flag --url "$@") == */loadBalancers/* ]]; then
      n=$(flag --url "$@") n=${n%%\?*} n=${n##*/}
      [[ $n == kubernetes-internal ]] || notfound
      if [[ $3 == get ]]; then
        printf '{"name": "%s", "etag": "W/\\"lb-1\\"", "properties": {"frontendIPConfigurations": [{"name": "%s"}, {"name": "%s-snet"}, {"name": "%s"}, {"name": "%s"}],
          "loadBalancingRules": [{"name": "%s-TCP-80"}, {"name": "%s-TCP-80"}, {"name": "%s-TCP-80"}, {"name": "%s0-TCP-80"}],
          "probes": [{"name": "%s-TCP-80"}]}}\n' "$n" "$FAKE_FE" "$FAKE_FE" "$FAKE_LIVE_FE" "$FAKE_OTHER_FE" "$FAKE_FE" "$FAKE_LIVE_FE" "$FAKE_OTHER_FE" "$FAKE_FE" "$FAKE_FE"
        exit 0
      fi
      [[ $3 == put ]] || { echo "unexpected az $*" >&2; exit 1; }
      etag='W/"lb-1"'
      [[ -n ${FAKE_LB_RACED:-} ]] && etag='W/"lb-2"'
      [[ $(jq -r '.["If-Match"] // ""' <<<"$(flag --headers "$@")") == "$etag" ]] || { echo "ERROR: (PreconditionFailed) The etag doesnt match." >&2; exit 3; }
      echo "$*" >>"$FAKE_DELETES"
      exit 0
    fi
    # a security rule through ARM, by its name at the end of the url, a GET answers its destinations and etag, a PUT or DELETE is logged
    # only when its If-Match is that etag, the rule raced changing in between, as ARM's precondition fails
    n=$(flag --url "$@") n=${n%%\?*} n=${n##*/} etag="W/\"$n-1\""
    if [[ $3 == get ]]; then
      case $n in
        k8s-azure-lb_allow_IPv4_shared | k8s-azure-lb_allow_IPv4_raced) d='["10.224.0.7", "10.224.0.20"]' ;;
        k8s-azure-lb_allow_IPv4_only) d='[]' ;;
        k8s-azure-lb_allow_IPv4_two) d='["10.224.0.7", "10.224.0.9"]' ;;
        k8s-azure-lb_allow_IPv4_live) d='["10.224.0.11", "10.224.0.20"]' ;;
        k8s-azure-lb_allow_IPv4_clean) d='["10.224.0.20"]' ;;
        k8s-azure-lb_allow_IPv4_before | k8s-azure-lb_allow_IPv4_joined) d='["10.224.0.7", "10.224.0.20"]' ;;
        k8s-azure-lb_allow_IPv4_beforeonly) d='["10.224.0.7"]' ;;
        k8s-azure-lb_allow_IPv4_pending) d='["10.224.0.13", "10.224.0.20"]' ;;
        k8s-azure-lb_allow_IPv6_pending) d='["fd00::13"]' ;;
        *) notfound ;;
      esac
      p=""
      [[ $n == k8s-azure-lb_allow_IPv4_only ]] && p='"destinationAddressPrefix": "10.224.0.7", '
      echo "{\"name\": \"$n\", \"etag\": $(jq -cn --arg e "$etag" '$e'), \"properties\": {\"provisioningState\": \"Succeeded\", $p\"destinationAddressPrefixes\": $d}}"
      exit 0
    fi
    [[ $n == k8s-azure-lb_allow_IPv4_raced ]] && etag="W/\"$n-2\""
    [[ $(jq -r '.["If-Match"] // ""' <<<"$(flag --headers "$@")") == "$etag" ]] || { echo "ERROR: (PreconditionFailed) The etag doesnt match." >&2; exit 3; }
    echo "$*" >>"$FAKE_DELETES"
    ;;
  "resource delete "*) echo "$*" >>"$FAKE_DELETES" ;;
  *) echo "unexpected az $*" >&2; exit 1 ;;
esac
FAKE
# kubectl's current context is FAKE_CONTEXT, setdrift-fixture by default, its server FAKE_SERVER, the fixture's by default,
# and it lists the fixture's live Services through that context only, one with a uid the run also recorded, another pending with an
# address in its azure-load-balancer-ipv4 annotation, and fails when KUBECTL_FAIL is set
cat >"$tmp/bin/kubectl" <<'FAKE'
#!/usr/bin/env bash
case "$*" in
  *"config current-context"*) echo "${FAKE_CONTEXT-setdrift-fixture}"; exit 0 ;;
  *"config view --minify"*) echo "${FAKE_SERVER-https://setdrift-fixture-dns-1a2b3c4d.hcp.eastus.azmk8s.io:443}"; exit 0 ;;
esac
[[ -n ${KUBECTL_FAIL:-} ]] && { echo "Unable to connect to the server" >&2; exit 1; }
[[ "$*" == *"--context setdrift-fixture "*"get services -A -o json"* ]] || { echo "unexpected kubectl $*" >&2; exit 1; }
printf '{"items": [{"metadata": {"namespace": "default", "name": "web", "uid": "%s"}, "status": {"loadBalancer": {"ingress": [{"ip": "10.224.0.11"}]}}},
  {"metadata": {"namespace": "default", "name": "pending", "uid": "7b7e7d8c-4444-4444-8444-00000000000e",
    "annotations": {"service.beta.kubernetes.io/azure-load-balancer-ipv4": "10.224.0.13", "service.beta.kubernetes.io/azure-load-balancer-ipv6": "fd00::13"}},
    "status": {"loadBalancer": {}}}]}\n' "$FAKE_LIVE_UID"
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
# the managedBy of the node group, the fixture's id with Azure's other casing, so the guard has to compare it without case
export FAKE_MANAGER=/subscriptions/$account/resourceGroups/setdrift-fixtures-rg/providers/microsoft.containerservice/managedClusters/setdrift-fixture
# a node group the fixture's OpenTofu named itself, and another cluster that could manage a group of that name
custom=/subscriptions/$account/resourceGroups/setdrift-fixture-nodes-rg
platform=/subscriptions/$account/resourceGroups/setdrift-platform-rg/providers/Microsoft.ContainerService/managedClusters/platform
export FAKE_FE=$fe FAKE_LIVE_FE=$live_fe FAKE_OTHER_FE=$other_fe FAKE_LIVE_UID=$live_uid FAKE_DELETES=$log
# the run recorded its Service, the live one's uid, as a run can only record a uid it made, and the run's addresses
printf 'uid %s\nuid %s\nip 10.224.0.7\nip 10.224.0.9\nip 10.224.0.11\nip 10.224.0.13\nip fd00::13\n' "$uid" "$live_uid" >"$gt_work/record-azure"
# the start inventory of the node resource group, what was there when the run started: items that look like the run's, an address
# and a disk tagged for its namespaces, a rule named for its Service, and a shared security rule holding one of its addresses, which
# the guard must leave as it found them, however they look or changed since
ln=$(lower "$n")
{
  echo "{\"key\": \"resource|$ln/providers/microsoft.network/publicipaddresses/ip-left\", \"props\": {}}"
  echo "{\"key\": \"resource|$ln/providers/microsoft.compute/disks/disk-changed\", \"props\": {\"tags\": {}}}"
  echo "{\"key\": \"rule|$ln/providers/microsoft.network/loadbalancers/kubernetes-internal|$fe-TCP-8080\", \"props\": {}}"
  echo "{\"key\": \"nsg-rule|$ln/providers/microsoft.network/networksecuritygroups/aks-agentpool-nsg|k8s-azure-lb_allow_IPv4_before\", \"props\": {\"destinations\": [\"10.224.0.20\", \"10.224.0.7\"]}}"
  echo "{\"key\": \"nsg-rule|$ln/providers/microsoft.network/networksecuritygroups/aks-agentpool-nsg|k8s-azure-lb_allow_IPv4_joined\", \"props\": {\"destinations\": [\"10.224.0.20\"]}}"
  echo "{\"key\": \"nsg-rule|$ln/providers/microsoft.network/networksecuritygroups/aks-agentpool-nsg|k8s-azure-lb_allow_IPv4_beforeonly\", \"props\": {\"destinations\": []}}"
} >"$gt_work/azure-start.jsonl"
[[ $(guard_gt_lbname "$uid") == "$fe" ]] || { say "FAILED: guard_gt_lbname gave $(guard_gt_lbname "$uid"), want $fe"; fails=$((fails + 1)); }
guard_fn=guard_gt_delete
# the deletes the ground-truth cases log start after this line of the log
gtfrom=$(($(wc -l <"$log") + 1))

# the lock, first not held, then held by another process, then by this one
refused "anything, without the fixture's lock" address "$ip/ip-run"
mkdir -p "$(guard_gt_lock)"
echo 1 >"$(guard_gt_lock)/pid"
refused "anything, with the lock held by another process" address "$ip/ip-run"
echo $$ >"$(guard_gt_lock)/pid"

# the node resource group, read from the fixture
FAKE_AKS_ID=/subscriptions/$account/resourceGroups/setdrift-fixtures-rg/providers/Microsoft.ContainerService/managedClusters/platform refused "anything, when az aks show names another cluster" address "$ip/ip-run"
FAKE_NODE_RG=setdrift-fixtures-rg refused "anything, when the fixture's node group is its own group" address "$ip/ip-run"
FAKE_NODE_RG=setdrift-fixture-nodes-rg FAKE_MANAGED_BY=$platform refused "a resource in a node group of the fixture's name, managed by another cluster" address "$custom/providers/Microsoft.Network/publicIPAddresses/ip-run"
FAKE_NODE_RG=setdrift-fixture-nodes-rg FAKE_MANAGED_BY="" refused "a resource in a node group of the fixture's name, managed by nothing" address "$custom/providers/Microsoft.Network/publicIPAddresses/ip-run"
FAKE_MANAGED_BY=$FAKE_CLUSTER_ID/agentPools/nodes refused "anything, when the node group's managedBy only starts with the fixture's id" address "$ip/ip-run"
FAKE_GROUP_FAIL=1 refused "anything, when what manages the node group cant be read" address "$ip/ip-run"
FAKE_NODE_RG=$e2e_group refused "anything, when the fixture's node group is the e2e group, though it says the fixture manages it" address "$ip/ip-run"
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

# the kubeconfig the guard reads the live Services with must be the fixture's
FAKE_CONTEXT=kind-setdrift refused "a part, when the kubeconfig's context isnt the fixture's" lb-rule "$lb|rule|$fe-TCP-80"
FAKE_CONTEXT="" refused "a part, when the kubeconfig has no current context" lb-rule "$lb|rule|$fe-TCP-80"
FAKE_SERVER=https://platform-dns-9z8y.hcp.eastus.azmk8s.io:443 refused "a part, when the context named for the fixture points at another server" lb-rule "$lb|rule|$fe-TCP-80"
FAKE_SERVER=https://setdrift-fixture-dns-1a2b3c4d.hcp.eastus.azmk8s.io.evil.example:443 refused "a part, when the server only starts like the fixture's" nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_only"
FAKE_FQDN="" refused "a security rule, when az names no API server for the fixture" nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_only"
# the userinfo's @ is apart, so the secret scan doesnt read the server as an email address
at=@
FAKE_SERVER="https://setdrift-fixture-dns-1a2b3c4d.hcp.eastus.azmk8s.io:443${at}platform-dns-9z8y.hcp.eastus.azmk8s.io:443" refused "a part, when the server hides another host behind the fixture's name as userinfo" lb-rule "$lb|rule|$fe-TCP-80"
FAKE_SERVER=https://none:443 FAKE_FQDN="" refused "a part, when the server is none and az gives the fixture only a privateFqdn of None" lb-rule "$lb|rule|$fe-TCP-80"
FAKE_SERVER=https://setdrift-fixture-dns-1a2b3c4d.hcp.eastus.azmk8s.io:443/k8s/clusters/other refused "a part, when the server has a path after the fixture's host" lb-rule "$lb|rule|$fe-TCP-80"
# a pending Service asks for its address in an annotation, so a rule holding it is that Service's too
refused "a security rule with a run address a pending Service asks for in its ipv4 annotation" nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_pending"
refused "a security rule with a run address a pending Service asks for in its ipv6 annotation" nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv6_pending"

# the start inventory: what was there when the run started is never deleted or changed, only what is new and the run's
# a pre-existing item that looks like a leftover of the run
refused "an address there at the start, though tagged for the run's Service" address "$ip/ip-left"
refused "a rule there at the start, though named for the run's Service" lb-rule "$lb|rule|$fe-TCP-8080"
allowed "a shared security rule there at the start, holding the run's address it held then too, changing nothing" 0 nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_before"
allowed "a shared security rule there at the start, losing only the run's address it gained" 1 nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_joined"
refused "a security rule there at the start whose only destination now is the run's, never deleted" nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_beforeonly"
refused "a security rule that changed since it was read, its etag no longer matching" nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_raced"
# a pre-existing item that changed since the start
refused "a disk there at the start that has changed since, now tagged for the run's claim" disk "$n/providers/Microsoft.Compute/disks/disk-changed"
# without the start inventory, or with one that cant be read, nothing is new
mv "$gt_work/azure-start.jsonl" "$gt_work/azure-start.kept"
refused "the run's address, with no start inventory" address "$ip/ip-run"
echo "not json" >"$gt_work/azure-start.jsonl"
refused "the run's rule, with a start inventory that cant be read" lb-rule "$lb|rule|$fe-TCP-80"
mv "$gt_work/azure-start.kept" "$gt_work/azure-start.jsonl"

# a new item tied to the run
allowed "the run's address" 1 address "$ip/ip-run"
allowed "an address of two Services, both the run's" 1 address "$ip/ip-two"
FAKE_NODE_RG=setdrift-fixture-nodes-rg FAKE_N=$custom allowed "the run's address in a node group named by OpenTofu that AKS manages for the fixture" 1 address "$custom/providers/Microsoft.Network/publicIPAddresses/ip-run"
allowed "the run's Private Link service, with no connection" 1 private-link-service "$n/providers/Microsoft.Network/privateLinkServices/pls-run"
allowed "the run's disk" 1 disk "$n/providers/Microsoft.Compute/disks/disk-run"
allowed "the run's snapshot" 1 snapshot "$n/providers/Microsoft.Compute/snapshots/snap-run"
allowed "a resource of the run that's already gone, deleting nothing" 0 address "$ip/ip-gone"
allowed "the run's rule" 1 lb-rule "$lb|rule|$fe-TCP-80"
allowed "the run's probe" 1 lb-probe "$lb|probe|$fe-TCP-80"
allowed "the run's frontend, no Private Link service using it" 1 lb-frontend "$lb|frontend-ip|$fe"
allowed "the run's frontend in a subnet" 1 lb-frontend "$lb|frontend-ip|$fe-snet"
allowed "a rule of the run that's already gone, deleting nothing" 0 lb-rule "$lb|rule|$fe-TCP-81"
FAKE_LB_RACED=1 refused "the run's rule, when the load balancer changed since it was read, its etag no longer matching" lb-rule "$lb|rule|$fe-TCP-80"
# a load balancer goes back whole, so only with If-Match on the etag read, with only the run's part taken out, never through az network lb
lbputs=$(tail -n "+$gtfrom" "$log" | grep 'rest --method put .*/loadBalancers/' || true)
if [[ $(grep -c . <<<"$lbputs") == 4 ]] && ! grep -vq -- '--headers {"If-Match":"W/\\"lb-1\\""}' <<<"$lbputs" &&
  grep '/loadBalancers/kubernetes-internal?.*' <<<"$lbputs" | head -1 | sed -n 's/.* --body \(.*\) --output none$/\1/p' |
    jq -e --arg f "$fe" --arg l "$live_fe" --arg o "$other_fe" '(.properties.loadBalancingRules | map(.name)) == ["\($l)-TCP-80", "\($o)-TCP-80", "\($f)0-TCP-80"]
      and (.properties.frontendIPConfigurations | length) == 4 and (.properties.probes | length) == 1 and (has("etag") | not)' >/dev/null &&
  ! grep -q '^network lb' "$log"; then
  say "ok: every load balancer change names the etag it read in If-Match, and took only the run's part out"
else
  say "FAILED: a load balancer change didnt name the etag it read, or took more than the run's part"
  fails=$((fails + 1))
fi
allowed "a security rule whose only destination was the run's" 1 nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_only"
allowed "a security rule whose destinations were all the run's" 1 nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_two"
allowed "a security rule shared with another Service, losing only the run's address" 1 nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_shared"
allowed "a security rule with none of the run's addresses left, changing nothing" 0 nsg-rule "$nsg|rule|k8s-azure-lb_allow_IPv4_clean"

# checking what the deletes were, never a load balancer, and the shared rule kept its other destination
if grep -qE 'network lb delete|resource delete .*/loadBalancers/[^ /]* ' "$log"; then
  say "FAILED: a load balancer was deleted"
  fails=$((fails + 1))
fi
if ! grep -q 'rest --method put .*securityRules/k8s-azure-lb_allow_IPv4_shared?.*"destinationAddressPrefixes":\["10.224.0.20"\]' "$log" || grep -q 'method delete .*_shared?' "$log" ||
  ! grep -q 'rest --method put .*securityRules/k8s-azure-lb_allow_IPv4_joined?.* --headers {"If-Match":"W/\\"k8s-azure-lb_allow_IPv4_joined-1\\""}.*"destinationAddressPrefixes":\["10.224.0.20"\]' "$log"; then
  say "FAILED: the shared security rule wasnt left with only its other destination"
  fails=$((fails + 1))
else
  say "ok: the shared security rules kept 10.224.0.20 and lost the run's 10.224.0.7, through If-Match on the etag read"
fi
# checking the run's folder logged every delete and every refusal that knew the folder
if [[ $(grep -c ' DELETED ' "$gt_work/azure-guard.log") != 12 || $(grep -c ' UPDATED ' "$gt_work/azure-guard.log") != 2 || $(grep -c ' REFUSED ' "$gt_work/azure-guard.log") != 58 ]]; then
  say "FAILED: the run's guard log has $(grep -c ' DELETED ' "$gt_work/azure-guard.log") deletes, $(grep -c ' UPDATED ' "$gt_work/azure-guard.log") updates and $(grep -c ' REFUSED ' "$gt_work/azure-guard.log") refusals"
  fails=$((fails + 1))
else
  say "ok: the run's guard log holds every delete, update and refusal"
fi

# the inventory compares every tag of a resource but the aks-managed- keys AKS stamps itself, as it did on the fixture's node NSG
# inv takes a tags object and prints the inventory of one NSG with those tags
inv() { azure_inventory "[{\"id\": \"$fx/Microsoft.Network/networkSecurityGroups/aks-agentpool-nsg\", \"name\": \"aks-agentpool-nsg\", \"type\": \"Microsoft.Network/networkSecurityGroups\", \"tags\": $1}]" '[]' '[]'; }
inv_start=$(mktemp)
inv '{"k8s-azure-service": "shop/front"}' >"$inv_start"
# same takes a tags object and succeeds when the inventory with those tags matches the start, failing when the diff cant be made
same() { local d; d=$(azure_inventory_diff "$inv_start" "$(inv "$1")") || return 2; [[ -z $d ]]; }
# differs is the opposite of same, and fails too when the diff cant be made
differs() { local d; d=$(azure_inventory_diff "$inv_start" "$(inv "$1")") || return 2; [[ $d == "changed resource|"* ]]; }
tag_case() {
  if "$2" "$3"; then say "ok: $1"; else say "FAILED: $1"; fails=$((fails + 1)); fi
}
tag_case "the start inventory matches itself" same '{"k8s-azure-service": "shop/front"}'
tag_case "the tags AKS stamps on the fixture's NSG arent a change" same \
  '{"k8s-azure-service": "shop/front", "aks-managed-cluster-name": "setdrift-fixture", "aks-managed-cluster-rg": "setdrift-fixtures-rg"}'
tag_case "a Service's k8s-azure- tag that changed is a change" differs '{"k8s-azure-service": "sd-e2e-0101abcd-apps/web"}'
tag_case "a k8s-azure- tag that went is a change" differs '{}'
tag_case "a new tag that isnt AKS's own is a change, even one that looks like it" differs '{"k8s-azure-service": "shop/front", "aks-managedx": "1"}'
tag_case "a kubernetes.io- tag added is a change" differs '{"k8s-azure-service": "shop/front", "kubernetes.io-created-for-pvc-namespace": "sd-e2e-0101abcd-apps"}'
rm -f "$inv_start"

say "deletes the stand-in az logged, none of them made:"
sed 's/^/    az /' "$log" >&2
# a subscription az cant find isnt a resource gone, so the delete guard refuses, saying so, and a resource Azure says isnt there is gone
if (
  az() { echo "ERROR: (SubscriptionNotFound) The subscription could not be found." >&2; return 1; }
  err=$(guard_owned "$mi/shop" 2>&1 >/dev/null) && exit 1
  grep -q "could not read the tags of" <<<"$err"
); then say "ok: a failed read isnt a resource gone"; else say "FAILED: a failed read isnt a resource gone"; fails=$((fails + 1)); fi
if (
  az() { echo "ERROR: (ResourceNotFound) The Resource was not found." >&2; return 3; }
  [[ $(guard_owned "$mi/shop" 2>/dev/null) == gone ]]
); then say "ok: a resource Azure says isnt there is gone"; else say "FAILED: a resource Azure says isnt there is gone"; fails=$((fails + 1)); fi

[[ $fails == 0 ]] || { say "$fails cases failed"; exit 1; }
say "all cases passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
