#!/usr/bin/env bash
# the names this file reads are set by run.sh, which sources it
# shellcheck disable=SC2154
# holds the AKS Standard and AKS Automatic steps of an article 2 run, sourced by run.sh with mode set to standard or auto
# both run in eastus on Ubuntu nodes with Azure CNI Overlay and Cilium, Standard tier, and a managed NAT gateway
# everything is made in a resource group of the run, as test/e2e/aks.sh does, so deleting the group deletes it all
# Azure bills by the minute and out of pocket, so the cleanup deletes the group however the run ends
#
# AZURE_SUBSCRIPTION is required with --apply, the SetDrift test subscription

sub=${AZURE_SUBSCRIPTION:-<subscription>}
location=eastus
size=Standard_D2as_v7
rg=setdrift-a2-aks-$mode-$stamp
name=setdrift-a2-aks-$mode
context=$name
identity=a2-reader
# the 3 customer nodes of Automatic are a static NodePool the placeholder names, Standard needs no selector
[[ $mode == auto ]] && export A2_NODE_SELECTOR='"karpenter.sh/nodepool": article2'
export A2_GATEWAY_CLASS=approuting-istio

# cloud_check selects the subscription and checks its name contains setdrift, as test/e2e/aks.sh does, before anything is created
cloud_check() {
  [[ -n ${AZURE_SUBSCRIPTION:-} ]] || { say "set AZURE_SUBSCRIPTION to the SetDrift test subscription"; exit 1; }
  az account set --subscription "$sub"
  [[ $(az account show --query name -o tsv | tr '[:upper:]' '[:lower:]') == *setdrift* ]] ||
    { say "the subscription is not the SetDrift test subscription"; exit 1; }
}

# preflight lists the versions AKS offers in the region and checks A2_MINOR is one of them, a read that changes nothing
# whether Automatic takes any offered minor or only its stable N-1 is checked on the dry run, the create fails if it doesnt
preflight() {
  local offered
  offered=$(xo versions az aks get-versions --location "$location" --query 'values[].version' -o tsv)
  if [[ $apply == 1 && $offered != *"$A2_MINOR"* ]]; then
    say "AKS doesn't offer $A2_MINOR in $location: $(echo "$offered" | tr '\n' ' ')"
    exit 1
  fi
}

# create makes the resource group, tagged for the reaper as a backstop, then the cluster with its create-time settings
create() {
  x az group create --name "$rg" --location "$location" --output none \
    --tags setdrift-e2e=true created-at="$(date -u +%Y-%m-%dT%H:%M:%SZ)" ttl-hours=3
  # checking the mode, Standard gets every setting Automatic has by default, Automatic takes its defaults
  if [[ $mode == standard ]]; then
    x az aks create --resource-group "$rg" --name "$name" --location "$location" --tier standard \
      --kubernetes-version "$A2_MINOR" --node-count 3 --node-vm-size "$size" --node-osdisk-size 30 --os-sku Ubuntu \
      --network-plugin azure --network-plugin-mode overlay --network-dataplane cilium --network-policy cilium \
      --outbound-type managedNATGateway --no-ssh-key --output none
  else
    x az aks create --resource-group "$rg" --name "$name" --location "$location" --sku automatic \
      --kubernetes-version "$A2_MINOR" --no-ssh-key --output none
  fi  # checking the settings the plan holds both clusters to, Automatic gets them by default, so the run stops if either differs
  local got want="Standard azure overlay cilium managedNATGateway"
  got=$(xo settings az aks show --resource-group "$rg" --name "$name" \
    --query '[sku.tier, networkProfile.networkPlugin, networkProfile.networkPluginMode, networkProfile.networkDataplane, networkProfile.outboundType]' -o tsv)
  if [[ $apply == 1 && $(echo "$got" | tr '\t\n' '  ' | xargs) != "$want" ]]; then
    say "AKS $mode was created with $got, the plan needs $want"
    exit 1
  fi
}

# credentials writes the kubeconfig of the run under the context name
credentials() {
  x az aks get-credentials --resource-group "$rg" --name "$name" --file "$KUBECONFIG" --context "$context" --output none
}

# pin makes the static NodePool of Automatic, 3 Standard_D2as_v7 nodes on Ubuntu, and caps the default pool at 0 CPUs so nothing else lands
pin() {
  [[ $mode == auto ]] || return 0
  kapply "$here/manifests/aks-nodepool.yaml"
  x kubectl --context "$context" patch nodepool default --type merge -p '{"spec":{"limits":{"cpu":"0"}}}'
}

# hold sets the planned maintenance windows of both upgrade kinds to a weekday 3 days from now, outside the run
hold() {
  local day kind
  day=$(date -u -v+3d +%A 2>/dev/null || date -u -d '+3 days' +%A)
  for kind in aksManagedAutoUpgradeSchedule aksManagedNodeOSUpgradeSchedule; do
    x az aks maintenanceconfiguration add --resource-group "$rg" --cluster-name "$name" --name "$kind" \
      --schedule-type Weekly --day-of-week "$day" --interval-weeks 1 --start-time 00:00 --duration 4 --output none
  done
}

# already_on takes a feature and records that it was on at create, so measure 5 attributes it instead of diffing it
already_on() { note "$1 is on at create on AKS $mode, attributed, not diffed"; }

# the 7 features in the order run.sh calls them
feature_netpol() { already_on "network policy (Cilium)"; }
feature_csi() { already_on "Azure Disk CSI driver and its default StorageClass"; }
# feature_logging sends container logs to a Log Analytics workspace in the group of the run, so its deleted with it
feature_logging() {
  [[ $mode == auto ]] && { already_on "Container Insights logs"; return 0; }
  x az monitor log-analytics workspace create --resource-group "$rg" --workspace-name a2-logs --location "$location" --output none
  x az aks enable-addons --resource-group "$rg" --name "$name" --addons monitoring --output none \
    --workspace-resource-id "$(xo workspace-id az monitor log-analytics workspace show --resource-group "$rg" --workspace-name a2-logs --query id -o tsv)"
}
feature_secrets() {
  x az aks enable-addons --resource-group "$rg" --name "$name" --addons azure-keyvault-secrets-provider --output none
}
# feature_identity makes a managed identity the ServiceAccount of the run federates to, with Reader on the group, then a Job reads the group with it
feature_identity() {
  local issuer client principal
  [[ $mode == standard ]] && x az aks update --resource-group "$rg" --name "$name" --enable-oidc-issuer --enable-workload-identity --output none
  [[ $mode == auto ]] && already_on "OIDC issuer and workload identity"
  issuer=$(xo issuer az aks show --resource-group "$rg" --name "$name" --query oidcIssuerProfile.issuerUrl -o tsv)
  x az identity create --resource-group "$rg" --name "$identity" --location "$location" --output none
  client=$(xo client-id az identity show --resource-group "$rg" --name "$identity" --query clientId -o tsv)
  principal=$(xo principal-id az identity show --resource-group "$rg" --name "$identity" --query principalId -o tsv)
  x az identity federated-credential create --name a2 --identity-name "$identity" --resource-group "$rg" \
    --issuer "$issuer" --subject system:serviceaccount:a2-identity:reader --audiences api://AzureADTokenExchange --output none
  x az role assignment create --assignee-object-id "$principal" --assignee-principal-type ServicePrincipal --role Reader \
    --scope "$(xo group-id az group show --name "$rg" --query id -o tsv)" --output none
  export A2_SA_ANNOTATIONS="azure.workload.identity/client-id: $client" A2_POD_LABELS=', azure.workload.identity/use: "true"'
  export A2_IDENTITY_IMAGE=mcr.microsoft.com/azure-cli:2.94.1
  export A2_IDENTITY_CHECK="az login --service-principal -u \$AZURE_CLIENT_ID -t \$AZURE_TENANT_ID --federated-token \$(cat \$AZURE_FEDERATED_TOKEN_FILE) --output none && az group show --name $rg --query name -o tsv"
  kapply "$here/manifests/identity.yaml"
  x kubectl --context "$context" -n a2-identity wait --for=condition=complete job/reader --timeout=5m
}
feature_gateway() {
  [[ $mode == standard ]] && x az aks update --resource-group "$rg" --name "$name" --enable-gateway-api --enable-app-routing-istio --output none
  [[ $mode == auto ]] && already_on "Gateway API (application routing)"
  kapply "$here/manifests/gateway.yaml"
  x kubectl --context "$context" -n a2-gateway wait --for=condition=Programmed gateway/web --timeout=10m
}
# feature_prometheus sends metrics to an Azure Monitor workspace in the group of the run, so its deleted with it
feature_prometheus() {
  [[ $mode == auto ]] && { already_on "Azure Monitor managed Prometheus"; return 0; }
  x az monitor account create --resource-group "$rg" --name a2-metrics --location "$location" --output none
  x az aks update --resource-group "$rg" --name "$name" --enable-azure-monitor-metrics --output none \
    --azure-monitor-workspace-resource-id "$(xo monitor-id az monitor account show --resource-group "$rg" --name a2-metrics --query id -o tsv)"
}

# autoscaler_setup prints the autoscaler and node provisioning settings AKS keeps for the cluster, a read
autoscaler_setup() {
  az aks show --resource-group "$rg" --name "$name" \
    --query '{sku: sku, autoScalerProfile: autoScalerProfile, nodeProvisioningProfile: nodeProvisioningProfile, agentPools: agentPoolProfiles[].{name: name, mode: mode, count: count, vmSize: vmSize, osSku: osSku, enableAutoScaling: enableAutoScaling}}' -o json
}

# cleanup_cloud deletes the resource group, and with it the cluster, its node resource group and everything the features made in it
# managed monitoring can make resources outside the group, so the run warns with the command to list any left that name the cluster
cleanup_cloud() {
  x az group delete --name "$rg" --yes --output none
  local node_rg=MC_${rg}_${name}_${location}
  note "sweep: wait up to 10 minutes for $node_rg, then warn about either group or any resource naming $name"
  [[ $apply == 1 ]] || return 0
  for _ in $(seq 60); do
    [[ $(az group exists --name "$node_rg") == false ]] && break
    sleep 10
  done
  if [[ $(az group exists --name "$rg") == false && $(az group exists --name "$node_rg") == false ]]; then
    say "deleted; nothing is left running"
  else
    say "WARNING: $rg or $node_rg still exists, delete it: az group delete --name <it> --yes"
  fi
  [[ -n $(az resource list --query "[?contains(id, '$name')].id" -o tsv 2>/dev/null) ]] &&
    say "WARNING: resources naming $name are left: az resource list --query \"[?contains(id, '$name')].id\" -o tsv"
  return 0
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
