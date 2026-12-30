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
# the addresses of the run's load balancer Services, 10.224.0.11 held again by a live one, and the context the guard reads the fixture's live Services through
fixture_ips="10.224.0.7 10.224.0.9 10.224.0.11"
e2e_ctx=setdrift-fixture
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
  echo "{\"key\": \"nsg-rule|$(lower "$nsg")|k8s-azure-lb_allow_IPv4_before\", \"props\": {}}"
  # shared rules AKS made before the run, which the run's Services joined, one holding 10.224.0.9 already then
  echo "{\"key\": \"nsg-rule|$(lower "$nsg")|k8s-azure-lb_allow_IPv4_joined\", \"props\": {\"destinations\": [\"10.224.0.20\", \"10.224.0.9\"]}}"
  echo "{\"key\": \"nsg-rule|$(lower "$nsg")|k8s-azure-lb_allow_IPv4_joinedlive\", \"props\": {\"destinations\": [\"10.224.0.20\"]}}"
} >"$fixture_start"
# cleanup deletes the delete log and the start inventory however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -f "$log" "$log.deadlines" "$fixture_start"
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
refused "a load balancer part given as a path under the load balancer" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/kubernetes/frontendIPConfigurations/x|rule|$lbn-TCP-80"
refused "a load balancer part given as a path climbing back to one" fixture-lb-part "$fx/Microsoft.Network/loadBalancers/x/y/Microsoft.Network/loadBalancers/kubernetes|rule|$lbn-TCP-80"
fixture_node_rg="" refused "anything in the node resource group when it isnt known" fixture-resource "$fx/Microsoft.Compute/disks/pvc-run"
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

say "deletes the stand-in az logged, none of them made:"
sed 's/^/    az /' "$log" >&2
[[ $fails == 0 ]] || { say "$fails cases failed"; exit 1; }
say "all cases passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
